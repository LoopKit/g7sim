package main

import (
	"bufio"
	"bytes"
	"io/ioutil"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/loopkit/g7sim/g7"
)

// In Dexcom-app mode the simulated app connects once for each reading: an app listening for
// connection events hears it, with the sensor's name, once.
func TestSimRadioTellsListeningAppsTheDexcomAppConnected(t *testing.T) {
	g7.DexcomApp.Store(true)
	defer g7.DexcomApp.Store(false)
	dir, err := ioutil.TempDir("/tmp", "g7sim")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	age := 120 + 3.0/60
	state, err := newState(sensorConfig{Code: "1234", Serial: 3123456789, AgeMinutes: &age})
	if err != nil {
		t.Fatal(err)
	}
	sensor := g7.NewSensor(state, filepath.Join(dir, "state.json"), g7.MeasuredTiming())
	socket := filepath.Join(dir, "sock")
	r, err := NewSimRadio(sensor, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	go r.Run()

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := &simTestClient{t: t, conn: conn, in: bufio.NewScanner(conn)}
	c.send(map[string]interface{}{"type": "hello", "bundleId": "com.example.loop", "clientVersion": "3.1.0"})
	c.send(map[string]interface{}{"type": "registerForConnectionEvents"})
	e := c.expect("connectionEvent")
	if e["id"] != peripheralID(3123456789) || e["name"] != sensor.Name() {
		t.Fatalf("connection event %v", e)
	}
	c.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	for c.in.Scan() {
		if bytes.Contains(c.in.Bytes(), []byte("connectionEvent")) {
			t.Fatal("a second connection event in one reading")
		}
	}
}
