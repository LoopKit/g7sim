package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/loopkit/g7sim/g7"
)

// displayBonds is the displays' half of the bonds, where the radio plays their Bluetooth system.
// On a Pi a real phone or watch holds it, out of reach.
type displayBonds interface {
	HasBond(displayType byte) bool
	ForgetBond(displayType byte) bool
}

// serveAPI exposes the sensor's state and lets a tester steer it:
//
//	GET  /status                 sensor, slots, current window, latest reading
//	POST /glucose  {"kind":"fixed","value":65}
//	               {"kind":"sine","value":120,"amplitude":50,"periodMinutes":240}
//	               {"kind":"walk","value":140}
//	               add "algorithmState":18 to simulate a sensor issue
//	POST /forget                 drop every display's key
//	POST /mute     {"displayType":3,"muted":true}
//	               refuse one display type (2 phone, 3 watch) every reading until
//	               unmuted or restarted
//	POST /stop     {"stopped":true}  off the air: no advertising, every link dropped, as if
//	                                 out of range of everything; false, or a restart, puts it back
//	POST /bond     {"mode":"ask"}   the display's Bluetooth bond: off, refuse, ask,
//	                                request (a real Security Request) or pair (real
//	                                pairing and encryption); both Bluetooth adapter only
//	               {"displayAcceptsBond":3}  tap Pair on that display's prompt (0: any showing)
//	               {"displayForgetsBond":2}  its person taps Forget This Device; over
//	                                ImpossiBLE only, a real phone or watch does it itself
//	               {"sensorLosesBond":2}     the sensor loses its half of that display's bond
//	POST /dexcom-app {"on":true}  a simulated Dexcom app shares each link, from the next
//	                              connection; a restart goes back to the -dexcom-app flag
//	POST /force-quit             (-transport impossible) the app's end is a force-quit:
//	                             drop what it left lodged instead of relaunching it
//	POST /new      {"model":"stelo","days":15,"code":"1234","serial":0,
//	                "ageMinutes":120,"lifetimeHours":360,"warmupMinutes":62}
//	               replace this sensor with a new one and restart; omitted
//	               fields pick defaults
func serveAPI(addr string, sensor *g7.Sensor, displays displayBonds, replace func(*g7.State)) {
	status := func() map[string]interface{} {
		m := sensor.Status()
		if displays != nil {
			for t, slot := range m["slots"].(map[string]interface{}) {
				n, _ := strconv.Atoi(t)
				slot.(map[string]interface{})["displayBonded"] = displays.HasBond(byte(n))
			}
		}
		return m
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(indexHTML))
	})
	http.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, status())
	})
	http.HandleFunc("/glucose", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST a glucose mode", http.StatusMethodNotAllowed)
			return
		}
		var m g7.GlucoseMode
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.Kind == "" {
			http.Error(w, "bad glucose mode", http.StatusBadRequest)
			return
		}
		sensor.SetGlucoseMode(m)
		log.Printf("glucose mode now %s", m)
		writeJSON(w, status())
	})
	http.HandleFunc("/forget", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST to forget", http.StatusMethodNotAllowed)
			return
		}
		sensor.ForgetSlots()
		if displays != nil { // a replaced sensor is one no display knows
			for _, d := range []byte{g7.DisplayMedical, g7.DisplayPhone, g7.DisplayWatch} {
				displays.ForgetBond(d)
			}
		}
		log.Printf("forgot every display's key")
		writeJSON(w, status())
	})
	http.HandleFunc("/mute", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST a display type to mute", http.StatusMethodNotAllowed)
			return
		}
		var m struct {
			DisplayType byte `json:"displayType"`
			Muted       bool `json:"muted"`
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.DisplayType == 0 {
			http.Error(w, "bad mute request", http.StatusBadRequest)
			return
		}
		sensor.SetMuted(m.DisplayType, m.Muted)
		log.Printf("display type %d muted: %v", m.DisplayType, m.Muted)
		writeJSON(w, status())
	})
	http.HandleFunc("/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST {\"stopped\":true} or {\"stopped\":false}", http.StatusMethodNotAllowed)
			return
		}
		var m struct {
			Stopped *bool `json:"stopped"`
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.Stopped == nil {
			http.Error(w, "bad stop request", http.StatusBadRequest)
			return
		}
		sensor.SetStopped(*m.Stopped)
		if *m.Stopped {
			log.Printf("sensor stopped: off the air, links dropped")
		} else {
			log.Printf("sensor started again")
		}
		writeJSON(w, status())
	})
	http.HandleFunc("/bond", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST a mode, displayAcceptsBond, displayForgetsBond or sensorLosesBond", http.StatusMethodNotAllowed)
			return
		}
		var m struct {
			Mode   string `json:"mode"`
			Accept *byte  `json:"displayAcceptsBond"`
			Forget *byte  `json:"displayForgetsBond"`
			Lose   *byte  `json:"sensorLosesBond"`

			// The names before December 2026.
			OldAccept *byte `json:"accept"`
			OldForget *byte `json:"forget"`
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			http.Error(w, "bad bond request", http.StatusBadRequest)
			return
		}
		if m.Accept == nil {
			m.Accept = m.OldAccept
		}
		if m.Forget == nil {
			m.Forget = m.OldForget
		}
		if m.Mode != "" {
			mode, err := g7.ParseBondMode(m.Mode)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sensor.SetBondMode(mode)
			log.Printf("Bluetooth bond now %s", mode)
		}
		if m.Accept != nil {
			accepted := sensor.AcceptBond(*m.Accept)
			if len(accepted) == 0 {
				http.Error(w, "no Pair prompt is showing", http.StatusConflict)
				return
			}
			log.Printf("Pair tapped for display types %v", accepted)
		}
		if m.Forget != nil {
			if displays == nil {
				http.Error(w, "a real phone or watch keeps its own bond: forget the sensor in its Bluetooth settings (sensorLosesBond drops the sensor's half)", http.StatusConflict)
				return
			}
			if !displays.ForgetBond(*m.Forget) {
				http.Error(w, "that display type has no bond", http.StatusNotFound)
				return
			}
			log.Printf("display type %d forgot the sensor", *m.Forget)
		}
		if m.Lose != nil {
			if !sensor.LoseBond(*m.Lose) {
				http.Error(w, "that display type has no bond", http.StatusNotFound)
				return
			}
			log.Printf("the sensor lost display type %d's bond", *m.Lose)
		}
		writeJSON(w, status())
	})
	http.HandleFunc("/dexcom-app", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST {\"on\":true} or {\"on\":false}", http.StatusMethodNotAllowed)
			return
		}
		var m struct {
			On *bool `json:"on"`
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.On == nil {
			http.Error(w, "bad Dexcom-app request", http.StatusBadRequest)
			return
		}
		g7.DexcomApp.Store(*m.On)
		log.Printf("Dexcom-app mode: %v", *m.On)
		writeJSON(w, status())
	})
	http.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST a new sensor", http.StatusMethodNotAllowed)
			return
		}
		var c sensorConfig
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			http.Error(w, "bad sensor config: "+err.Error(), http.StatusBadRequest)
			return
		}
		next, err := newState(c)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		log.Printf("replacing %s with a new %s sensor, code %s", sensor.Name(), next.Model, next.Code)
		writeJSON(w, map[string]interface{}{"name": g7.Models[next.Model] + next.Suffix, "code": next.Code, "serial": next.Serial})
		// Let the response go out before the restart drops the listener.
		go func() {
			time.Sleep(300 * time.Millisecond)
			replace(next)
		}()
	})
	log.Printf("API on %s", addr)
	log.Fatal(http.ListenAndServe(addr, nil))
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}
