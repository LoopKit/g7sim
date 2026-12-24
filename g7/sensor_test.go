package g7

import (
	"encoding/hex"
	"io/ioutil"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newTestSensor(t *testing.T) (*Sensor, time.Time) {
	dir, err := ioutil.TempDir("", "g7sim")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// Activated 2 h ago on a whole minute, so window 24 starts at the
	// activation plus two hours.
	activation := time.Now().Truncate(time.Minute).Add(-2 * time.Hour)
	state := NewState(123456789, "1234", "g7", "zz", activation, 10)
	s := NewSensor(state, filepath.Join(dir, "state.json"), MeasuredTiming())
	return s, activation
}

func at(start time.Time, seconds float64) time.Time {
	return start.Add(time.Duration(seconds * float64(time.Second)))
}

func expectModes(t *testing.T, s *Sensor, start time.Time, want map[float64]AdvertMode) {
	t.Helper()
	for sec, mode := range want {
		if got := s.Tick(at(start, sec)); got != mode {
			t.Errorf("at +%.1fs: %s, want %s", sec, got, mode)
		}
	}
}

func TestSerialChecksumMatchesApp(t *testing.T) {
	if got := SerialChecksum(123456789); got != 0x31C3 {
		t.Fatalf("checksum %04x, want 31c3", got)
	}
}

func TestEmptyBurst(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	// The phone is in use and does not connect: 25 s, the last 18 without the name.
	s.state.Slots[DisplayPhone] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-5 * time.Minute)}
	expectModes(t, s, reading, map[float64]AdvertMode{
		1: AdvertOff, 2.6: AdvertFull, 9: AdvertFull, 10: AdvertBare, 27: AdvertBare, 28: AdvertOff, 62.6: AdvertOff,
	})
}

// As a real G7 did with its phone and watch both gone, 13 December 2026: a short burst, then
// minute calls that carry the name and an empty types-in-use byte.
func TestNobodyInUse(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(5 * time.Hour)
	for _, gone := range []time.Duration{15 * time.Minute, 3 * time.Hour} {
		s.state.Slots[DisplayPhone] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-gone)}
		expectModes(t, s, reading, map[float64]AdvertMode{
			2.6: AdvertFull, 9: AdvertFull, 10: AdvertOff, 62.6: AdvertFull, 66: AdvertOff, 242.6: AdvertFull,
		})
		if got := s.typesInUse(at(reading, 3)); got != 0 {
			t.Errorf("types in use %02x with the phone gone %s", got, gone)
		}
	}
}

// A watch that stops collecting while the phone goes on, as on a real G7 on 13 and 24 December
// 2026: in use with longer bursts for two readings, then minute calls for an hour, then neither.
func TestDisplayThatStopsCollecting(t *testing.T) {
	s, act := newTestSensor(t)
	first := act.Add(2 * time.Hour)
	for _, d := range []byte{DisplayPhone, DisplayWatch} {
		s.state.Slots[d] = &Slot{Key: make([]byte, 16), LastSeen: first}
	}
	for n := 1; n <= 18; n++ {
		reading := first.Add(time.Duration(n) * 5 * time.Minute)
		s.Tick(at(reading, 3))
		s.LinkOpened("PP", at(reading, 3), AdvertFull)
		s.Served("PP", DisplayPhone, at(reading, 4))
		s.LinkClosed(at(reading, 6))

		types, tail, call := byte(0x02), AdvertOff, AdvertOff
		switch {
		case n <= 2:
			types, tail = 0x06, AdvertBare
		case n < 15:
			call = AdvertBare
		}
		if got := s.typesInUse(at(reading, 3)); got != types {
			t.Errorf("reading %d: types in use %02x, want %02x", n, got, types)
		}
		expectModes(t, s, reading, map[float64]AdvertMode{9: AdvertFull})
		expectModes(t, s, reading, map[float64]AdvertMode{20: tail})
		expectModes(t, s, reading, map[float64]AdvertMode{62.6: call})
		expectModes(t, s, reading, map[float64]AdvertMode{242.6: call})
	}
}

// Connecting and authenticating do not put a display in use; collecting a reading does.
func TestInUseFollowsTheReading(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	now := at(reading, 3)
	s.Tick(now)
	s.LinkOpened("WW", now, AdvertFull)
	s.Authenticated("WW", DisplayWatch, make([]byte, 16), now)
	s.MarkBonded(DisplayWatch)
	s.Authenticated("WW", DisplayWatch, nil, now)
	if got := s.typesInUse(now); got != 0 {
		t.Fatalf("types in use %02x before the watch collected", got)
	}
	s.Served("WW", DisplayWatch, now)
	if got := s.typesInUse(now); got != 0x04 {
		t.Fatalf("types in use %02x once the watch collected, want 04", got)
	}
	s.Authenticated("WW", DisplayWatch, make([]byte, 16), now)
	if got := s.typesInUse(now); got != 0x04 {
		t.Fatalf("types in use %02x after a new key, want 04", got)
	}
}

func TestUnpairedSensorStaysDiscoverable(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	// No phone slot yet: full advertising throughout, including between bursts.
	expectModes(t, s, reading, map[float64]AdvertMode{
		1: AdvertFull, 40: AdvertFull, 120: AdvertFull, 280: AdvertFull,
	})
}

func TestPhoneCollectsShortBurst(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	s.state.Slots[DisplayPhone] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-5 * time.Minute)}

	s.Tick(at(reading, 3))
	if s.LinkOpened("AA", at(reading, 3), AdvertFull) != LinkAccepted {
		t.Fatal("phone refused")
	}
	s.Served("AA", DisplayPhone, at(reading, 4))
	s.LinkClosed(at(reading, 6))
	expectModes(t, s, reading, map[float64]AdvertMode{5: AdvertFull, 9: AdvertFull, 10: AdvertOff, 61: AdvertOff})
}

func TestServedClientIsDroppedForTheRestOfTheWindow(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	s.Tick(at(reading, 3))
	s.LinkOpened("AA", at(reading, 3), AdvertFull)
	s.Served("AA", DisplayPhone, at(reading, 4))
	s.LinkClosed(at(reading, 5))
	if got := s.LinkOpened("AA", at(reading, 8), AdvertFull); got != LinkFailedToEstablish {
		t.Fatalf("a served client reconnecting in the same window: %s", got)
	}
	if s.AdmitDisplay("BB", DisplayPhone, at(reading, 8), AdvertFull) {
		t.Fatal("a second phone got in after the phone collected")
	}
	s.Tick(at(reading, 301))
	if s.LinkOpened("AA", at(reading, 303), AdvertFull) != LinkAccepted {
		t.Fatal("served client refused in the next window")
	}
}

func TestMinuteCallsAdmitTheDisplayThatMissed(t *testing.T) {
	for _, c := range []struct {
		collected, missed byte
	}{{DisplayPhone, DisplayWatch}, {DisplayWatch, DisplayPhone}} {
		s, act := newTestSensor(t)
		reading := act.Add(2 * time.Hour)
		s.state.Slots[c.collected] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-5 * time.Minute)}
		s.state.Slots[c.missed] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-15 * time.Minute)}

		s.Tick(at(reading, 3))
		s.LinkOpened("AA", at(reading, 3), AdvertFull)
		s.AdmitDisplay("AA", c.collected, at(reading, 3), AdvertFull)
		s.Served("AA", c.collected, at(reading, 4))
		s.LinkClosed(at(reading, 5))

		expectModes(t, s, reading, map[float64]AdvertMode{62.6: AdvertBare, 66: AdvertOff, 182.6: AdvertBare, 246: AdvertOff})
		if got := s.LinkOpened("AA", at(reading, 63), AdvertBare); got != LinkUnanswered {
			t.Errorf("type %d reconnecting at a minute call: %s", c.collected, got)
		}
		if s.AdmitDisplay("AA", c.collected, at(reading, 63), AdvertBare) {
			t.Errorf("type %d admitted at a minute call after collecting", c.collected)
		}
		if got := s.LinkOpened("BB", at(reading, 63), AdvertBare); got != LinkAccepted {
			t.Errorf("type %d connecting at a minute call: %s", c.missed, got)
		}
		if !s.AdmitDisplay("BB", c.missed, at(reading, 63), AdvertBare) {
			t.Errorf("type %d refused at a minute call", c.missed)
		}
	}
}

// A display that collected and comes back in the longer burst fails to establish, bare or not.
func TestServedClientInTheLongBurst(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	for _, d := range []byte{DisplayPhone, DisplayWatch} {
		s.state.Slots[d] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-5 * time.Minute)}
	}
	s.Tick(at(reading, 3))
	s.LinkOpened("AA", at(reading, 3), AdvertFull)
	s.Served("AA", DisplayPhone, at(reading, 4))
	s.LinkClosed(at(reading, 5))
	expectModes(t, s, reading, map[float64]AdvertMode{20: AdvertBare})
	if got := s.LinkOpened("AA", at(reading, 20), AdvertBare); got != LinkFailedToEstablish {
		t.Fatalf("served phone in the long burst: %s", got)
	}
}

func TestLateWindowsAreShort(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	s.state.Slots[DisplayPhone] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-1 * time.Minute), Misses: 2}
	s.state.Slots[DisplayWatch] = &Slot{Key: make([]byte, 16), LastSeen: reading}

	s.Tick(at(reading, 3))
	s.LinkOpened("WW", at(reading, 3), AdvertFull)
	s.Served("WW", DisplayWatch, at(reading, 4))
	s.LinkClosed(at(reading, 5))
	expectModes(t, s, reading, map[float64]AdvertMode{9: AdvertFull, 11: AdvertOff})
}

func TestMissesCountAcrossWindows(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	s.state.Slots[DisplayPhone] = &Slot{Key: make([]byte, 16), LastSeen: reading}
	s.Tick(at(reading, 3))
	s.Tick(at(reading, 303))
	s.Tick(at(reading, 603))
	if m := s.state.Slots[DisplayPhone].Misses; m != 2 {
		t.Fatalf("misses %d, want 2", m)
	}
}

func TestTypesInUse(t *testing.T) {
	s, _ := newTestSensor(t)
	s.state.Slots[DisplayPhone] = &Slot{LastSeen: time.Now()}
	s.state.Slots[DisplayWatch] = &Slot{LastSeen: time.Now()}
	s.state.Slots[DisplayMedical] = &Slot{LastSeen: time.Now().Add(-20 * time.Minute)}
	if got := s.TypesInUse(); got != 0x06 {
		t.Fatalf("types in use %02x, want 06", got)
	}
}

func TestRejectionsLockTheSensor(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	s.Tick(at(reading, 3))
	for i := 0; i < 4; i++ {
		s.reject(verdictMismatch, at(reading, 3))
	}
	if got := s.Tick(at(reading, 4)); got != AdvertOff {
		t.Fatalf("advertising %s while locked out", got)
	}
}

func TestReadingsAndBackfill(t *testing.T) {
	s, _ := newTestSensor(t)
	r, now := s.Latest()
	if r == nil || r.Glucose == nil || r.State != algoOK {
		t.Fatalf("latest %v", r)
	}
	if now-r.Time >= 300 {
		t.Fatalf("latest reading %ds old", now-r.Time)
	}
	got := s.Backfill(r.Time-3600, r.Time)
	if len(got) != 13 {
		t.Fatalf("an hour of backfill has %d readings, want 13", len(got))
	}
	if msg := GlucoseMessage(r, now); len(msg) != 19 || msg[0] != 0x4e {
		t.Fatalf("glucose message %x", msg)
	}
	if rec := BackfillRecord(r); len(rec) != 9 {
		t.Fatalf("backfill record %x", rec)
	}
}

func TestWarmup(t *testing.T) {
	state := NewState(1, "1234", "g7", "zz", time.Now().Add(-10*time.Minute), 10)
	s := NewSensor(state, filepath.Join(os.TempDir(), "g7sim-warmup.json"), MeasuredTiming())
	r, _ := s.Latest()
	if r.State != algoWarmup || r.Glucose != nil {
		t.Fatalf("reading in warmup: %v", r)
	}
}

func TestModelNamesAndSessionLength(t *testing.T) {
	cases := []struct {
		model, name string
		days        int
	}{
		{"g7", "DXCMzz", 10},
		{"oneplus", "DX02zz", 10},
		{"stelo", "DX01zz", 15},
		{"", "DXCMzz", 10}, // state files from before -model
	}
	for _, c := range cases {
		state := NewState(1, "1234", c.model, "zz", time.Now(), c.days)
		s := NewSensor(state, filepath.Join(t.TempDir(), "state.json"), MeasuredTiming())
		if got := s.Name(); got != c.name {
			t.Errorf("model %q: name %s, want %s", c.model, got, c.name)
		}
		if got := state.Lifetime(); got != time.Duration(c.days)*24*time.Hour {
			t.Errorf("model %q: lifetime %v, want %d days", c.model, got, c.days)
		}
	}
}

// The 52 replies must match those captured from real 10- and 15-day sensors.
func TestExtendedVersionMatchesCaptures(t *testing.T) {
	for days, want := range map[int]string{
		10: "5200c0d70d00540600020404ff0c00",
		15: "5200406f1400880e00010a04ff1100",
	} {
		got := hex.EncodeToString(ExtendedVersionMessage(NewState(1, "1234", "g7", "zz", time.Now(), days)))
		if got != want {
			t.Errorf("%d-day: %s, want %s", days, got, want)
		}
	}
}

func TestAdvertIntervalSlowerUntilPaired(t *testing.T) {
	s, now := newTestSensor(t)
	if got := s.AdvertInterval(); got != s.Timing.UnpairedInterval {
		t.Fatalf("unpaired interval %v", got)
	}
	s.Authenticated("AA", DisplayPhone, []byte{1, 2, 3}, now)
	if got := s.AdvertInterval(); got != s.Timing.AdvertisingInterval {
		t.Fatalf("paired interval %v", got)
	}
}

func TestBondedOncePaired(t *testing.T) {
	s, now := newTestSensor(t)
	if s.Bonded() {
		t.Fatal("a new sensor is bonded")
	}
	s.Authenticated("AA", 2, []byte{1, 2, 3}, now)
	if s.Bonded() {
		t.Fatal("bonded on a new key, before the display's system paired")
	}
	s.MarkBonded(2)
	if !s.Bonded() {
		t.Fatal("not bonded after pairing")
	}
	s.ForgetSlots()
	if s.Bonded() {
		t.Fatal("still bonded after forgetting")
	}
}

func TestMutedDisplayIsRefusedWhileTheOthersCollect(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	s.Tick(at(reading, 3))
	s.SetMuted(DisplayWatch, true)
	if s.AdmitDisplay("WW", DisplayWatch, at(reading, 4), AdvertFull) {
		t.Fatal("a muted watch got in")
	}
	if !s.AdmitDisplay("PP", DisplayPhone, at(reading, 4), AdvertFull) {
		t.Fatal("the phone was refused while only the watch was muted")
	}
	s.SetMuted(DisplayWatch, false)
	if !s.AdmitDisplay("WW", DisplayWatch, at(reading, 5), AdvertFull) {
		t.Fatal("an unmuted watch was refused")
	}
}

// A refused connection still wakes a display, so a muted one must hear nothing: once the phone
// has its reading the sensor goes quiet, with no extended burst and no minute calls for the watch.
func TestMutedWatchFindsNothingOnceThePhoneHasItsReading(t *testing.T) {
	s, act := newTestSensor(t)
	reading := act.Add(2 * time.Hour)
	s.state.Slots[DisplayPhone] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-5 * time.Minute)}
	s.state.Slots[DisplayWatch] = &Slot{Key: make([]byte, 16), LastSeen: reading.Add(-5 * time.Minute)}
	s.SetMuted(DisplayWatch, true)

	s.Tick(at(reading, 3))
	if s.LinkOpened("PP", at(reading, 3), AdvertFull) != LinkAccepted {
		t.Fatal("phone refused")
	}
	s.Served("PP", DisplayPhone, at(reading, 4))
	expectModes(t, s, reading, map[float64]AdvertMode{4.5: AdvertOff, 9: AdvertOff, 30: AdvertOff, 61: AdvertOff})
}

func TestStoppedSensorIsOffTheAir(t *testing.T) {
	s, start := newTestSensor(t)
	now := at(start, 1)
	if s.Tick(now) == AdvertOff {
		t.Fatal("an unpaired sensor should be advertising")
	}
	s.SetStopped(true)
	if m := s.Tick(now); m != AdvertOff {
		t.Fatalf("stopped sensor advertises %s", m)
	}
	if s.LinkOpened("AA", now, AdvertFull) == LinkAccepted {
		t.Fatal("stopped sensor admitted a link")
	}
	s.SetStopped(false)
	if s.Tick(now) == AdvertOff || s.LinkOpened("AA", now, AdvertFull) != LinkAccepted {
		t.Fatal("started again, the sensor should advertise and admit a link")
	}
}
