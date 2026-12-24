package main

import (
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/loopkit/g7sim/g7"
)

type fakeDisplays map[byte]bool

func (f fakeDisplays) HasBond(d byte) bool    { return f[d] }
func (f fakeDisplays) ForgetBond(d byte) bool { had := f[d]; f[d] = false; return had }

// Each /bond request reaches its own side, the old names still work, and a Pi refuses to forget
// for a real phone.
func TestBondRequestsReachTheirSide(t *testing.T) {
	old := http.DefaultServeMux
	defer func() { http.DefaultServeMux = old }()

	start := func(displays displayBonds) (*g7.Sensor, func(string) int) {
		http.DefaultServeMux = http.NewServeMux()
		age := 120.0
		state, err := newState(sensorConfig{Code: "1234", Serial: 3123456789, AgeMinutes: &age})
		if err != nil {
			t.Fatal(err)
		}
		sensor := g7.NewSensor(state, filepath.Join(t.TempDir(), "state.json"), g7.MeasuredTiming())
		sensor.Authenticated("P", g7.DisplayPhone, make([]byte, 16), time.Now())
		sensor.MarkBonded(g7.DisplayPhone)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		go serveAPI(addr, sensor, displays, nil)
		return sensor, func(body string) int {
			for i := 0; ; i++ {
				resp, err := http.Post("http://"+addr+"/bond", "application/json", strings.NewReader(body))
				if err == nil {
					resp.Body.Close()
					return resp.StatusCode
				}
				if i == 50 {
					t.Fatal(err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}

	for _, forget := range []string{`{"displayForgetsBond":2}`, `{"forget":2}`} {
		displays := fakeDisplays{g7.DisplayPhone: true}
		sensor, post := start(displays)
		if code := post(forget); code != 200 || displays[g7.DisplayPhone] || !sensor.HasBond(g7.DisplayPhone) {
			t.Errorf("%s: %d, display %v, sensor %v", forget, code, displays[g7.DisplayPhone], sensor.HasBond(g7.DisplayPhone))
		}
		if code := post(forget); code != 404 {
			t.Errorf("%s again: %d, want 404", forget, code)
		}
	}
	displays := fakeDisplays{g7.DisplayPhone: true}
	sensor, post := start(displays)
	if code := post(`{"sensorLosesBond":2}`); code != 200 || !displays[g7.DisplayPhone] || sensor.HasBond(g7.DisplayPhone) {
		t.Errorf("sensorLosesBond: %d, display %v, sensor %v", code, displays[g7.DisplayPhone], sensor.HasBond(g7.DisplayPhone))
	}
	for _, accept := range []string{`{"displayAcceptsBond":2}`, `{"accept":2}`} {
		if code := post(accept); code != 409 {
			t.Errorf("%s with no prompt: %d, want 409", accept, code)
		}
	}

	sensor, post = start(nil)
	if code := post(`{"displayForgetsBond":2}`); code != 409 || !sensor.HasBond(g7.DisplayPhone) {
		t.Errorf("forgetting for a real phone: %d, sensor %v", code, sensor.HasBond(g7.DisplayPhone))
	}
}
