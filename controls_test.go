package main

import (
	"bufio"
	"io/ioutil"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/loopkit/g7sim/g7"
)

// A stopped sensor drops the app's link and admits no other until it is started again.
func TestSimRadioDropsTheLinkWhenTheSensorStops(t *testing.T) {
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

	id := peripheralID(3123456789)
	c.send(map[string]interface{}{"type": "connect", "id": id})
	c.expect("didConnect")
	sensor.SetStopped(true)
	c.expect("didDisconnect")

	c.send(map[string]interface{}{"type": "connect", "id": id})
	time.Sleep(1500 * time.Millisecond)
	r.mu.Lock()
	up := r.link != nil
	r.mu.Unlock()
	if up {
		t.Fatal("a stopped sensor admitted a link")
	}
	sensor.SetStopped(false)
	c.expect("didConnect")
}
