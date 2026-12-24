package g7

import (
	"bytes"
	"sync"
	"testing"
	"time"
)

// bareHandler is a handler with no protocol goroutine, so a test can drive one step.
func bareHandler(s *Sensor, link Link, displayType byte) *handler {
	return &handler{
		sensor: s, link: link, mode: AdvertFull,
		in: make(chan inMsg, 64), done: make(chan struct{}), finished: make(chan struct{}),
		displayType: displayType,
	}
}

func expectNotify(t *testing.T, link *fakeLink, char Char, want []byte) {
	t.Helper()
	got := link.recv(t)
	if got.char != char || !bytes.Equal(got.data, want) {
		t.Fatalf("got %x on %s, want %x on %s", got.data, got.char, want, char)
	}
}

func expectSilence(t *testing.T, link *fakeLink, d time.Duration) {
	t.Helper()
	select {
	case c := <-link.out:
		t.Fatalf("unexpected %x on %s", c.data, c.char)
	case <-time.After(d):
	}
}

// finalizeWith runs the finalize step against the given bond mode with a new, unbonded watch key.
func finalizeWith(t *testing.T, mode BondMode) (*Sensor, *fakeLink, *handler, chan bool) {
	return finalizeHolding(t, mode, 0x1E)
}

func finalizeHolding(t *testing.T, mode BondMode, keepAlive byte) (*Sensor, *fakeLink, *handler, chan bool) {
	s, _ := newTestSensor(t)
	s.SetBondMode(mode)
	s.state.Slots[DisplayWatch] = &Slot{Key: make([]byte, 16), LastSeen: time.Now(), Unbonded: true}
	link := newFakeLink()
	h := bareHandler(s, link, DisplayWatch)
	result := make(chan bool, 1)
	go func() { result <- h.finalize() }()
	h.in <- inMsg{char: CharAuth, data: []byte{opFinalize, keepAlive}}
	expectNotify(t, link, CharAuth, []byte{opFinalize, 0x00})
	h.in <- inMsg{char: CharAuth, data: []byte{opBondRequest}}
	expectNotify(t, link, CharAuth, []byte{opBondRequest, 0x00})
	return s, link, h, result
}

func shortGrace(t *testing.T) {
	saved := keepAliveGrace
	keepAliveGrace = 100 * time.Millisecond
	t.Cleanup(func() { keepAliveGrace = saved })
}

func bonded(s *Sensor, t byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot := s.state.Slots[t]
	return slot != nil && !slot.Unbonded
}

func TestBondOffConfirmsAtOnce(t *testing.T) {
	s, link, _, result := finalizeWith(t, BondInstant)
	expectNotify(t, link, CharAuth, []byte{opBondConfirmed, 0x01})
	if !<-result || !bonded(s, DisplayWatch) {
		t.Fatal("not bonded")
	}
}

func TestBondRefusedHangsUpWithoutConfirming(t *testing.T) {
	s, link, _, result := finalizeWith(t, BondRefuse)
	select {
	case ok := <-result:
		if ok {
			t.Fatal("refused bond reported as bonded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the sensor did not hang up")
	}
	expectSilence(t, link, 50*time.Millisecond)
	if bonded(s, DisplayWatch) {
		t.Fatal("slot marked bonded")
	}
	if s.SlotKey(DisplayWatch) == nil {
		t.Fatal("the key was dropped; a real G7 keeps it")
	}
}

func TestBondAskWaitsForPair(t *testing.T) {
	s, link, _, result := finalizeWith(t, BondAsk)
	expectSilence(t, link, 100*time.Millisecond)
	if got := s.Status()["bondPending"].([]map[string]interface{}); len(got) != 1 || got[0]["displayType"] != int(DisplayWatch) {
		t.Fatalf("pending %v, want the watch's prompt", got)
	}
	if got := s.AcceptBond(0); len(got) != 1 || got[0] != int(DisplayWatch) {
		t.Fatalf("accepted %v", got)
	}
	expectNotify(t, link, CharAuth, []byte{opBondConfirmed, 0x01})
	if !<-result || !bonded(s, DisplayWatch) {
		t.Fatal("not bonded after Pair")
	}
	if got := s.Status()["bondPending"].([]map[string]interface{}); len(got) != 0 {
		t.Fatalf("prompt still pending: %v", got)
	}
}

func TestBondAskUnansweredHangsUp(t *testing.T) {
	shortGrace(t)
	s, link, _, result := finalizeHolding(t, BondAsk, 0x01) // a 1 s keep-alive
	select {
	case ok := <-result:
		if ok {
			t.Fatal("unanswered prompt reported as bonded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the sensor did not hang up")
	}
	expectSilence(t, link, 50*time.Millisecond)
	if bonded(s, DisplayWatch) || len(s.AcceptBond(0)) != 0 {
		t.Fatal("bonded, or the prompt outlived the link")
	}
}

// A new key gets 05 01 02; a lost bond turns a bonded key back into 05 01 02.
func TestVerdictsFollowTheBond(t *testing.T) {
	s, _ := newTestSensor(t)
	now := time.Now()
	key := make([]byte, 16)
	if v := s.Authenticated("A", DisplayPhone, key, now); v != verdictNotBonded {
		t.Fatalf("new key: %v, want 05 01 02", v)
	}
	if v := s.Authenticated("A", DisplayPhone, nil, now); v != verdictNotBonded {
		t.Fatalf("stored key before the bond: %v, want 05 01 02", v)
	}
	s.MarkBonded(DisplayPhone)
	if v := s.Authenticated("A", DisplayPhone, nil, now); v != verdictBonded {
		t.Fatalf("after the bond: %v, want 05 01 01", v)
	}
	if !s.LoseBond(DisplayPhone) {
		t.Fatal("lose failed")
	}
	if v := s.Authenticated("A", DisplayPhone, nil, now); v != verdictNotBonded {
		t.Fatalf("after losing the bond: %v, want 05 01 02", v)
	}
}

// A reconnect with a key that has no bond: 05 01 02, then the certificate phase, the key
// challenge and the bond request again, as G7SensorKit runs them; then glucose.
func TestReconnectWithoutBondBondsAgainThenServes(t *testing.T) {
	s, _ := newTestSensor(t)
	key := []byte("0123456789abcdef")
	s.state.Slots[DisplayWatch] = &Slot{Key: key, LastSeen: time.Now(), Unbonded: true}
	s.Tick(time.Now())
	link := newFakeLink()
	h := newHandler(s, link, AdvertFull)
	defer link.Close()

	clientChallenge := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	h.Write(CharAuth, append(append([]byte{opAuthChallengeTx}, clientChallenge...), DisplayWatch))
	reply := link.recv(t)
	h.Write(CharAuth, append([]byte{opAuthAnswer}, EncryptChallenge(reply.data[9:17], key)...))
	expectNotify(t, link, CharAuth, []byte{opAuthStatus, 0x01, 0x02})

	// The certificate phase, cut to its terminator.
	h.Write(CharAuth, []byte{opCertificate, 0x00, 0, 0, 0, 0})
	expectNotify(t, link, CharAuth, []byte{opCertificate, 0x00, 0x00, 0x00, 0x00})

	// The key challenge: the sensor's challenge, then its 64-byte signature in chunks.
	h.Write(CharAuth, append([]byte{opKeyChallenge}, make([]byte, 16)...))
	if c := link.recv(t); c.char != CharAuth || c.data[0] != opKeyChallenge {
		t.Fatalf("key challenge ack %x", c.data)
	}
	for n := 0; n < 64; {
		c := link.recv(t)
		if c.char != CharCertificate {
			t.Fatalf("signature chunk on %s", c.char)
		}
		n += len(c.data)
	}
	h.Write(CharCertificate, make([]byte, 64))

	h.Write(CharAuth, []byte{opFinalize, 0x1E})
	expectNotify(t, link, CharAuth, []byte{opFinalize, 0x00})
	h.Write(CharAuth, []byte{opBondRequest})
	expectNotify(t, link, CharAuth, []byte{opBondRequest, 0x00})
	expectNotify(t, link, CharAuth, []byte{opBondConfirmed, 0x01})

	h.Subscribed(CharControl)
	h.Write(CharControl, []byte{opGlucose})
	if c := link.recv(t); c.char != CharControl || c.data[0] != opGlucose {
		t.Fatalf("glucose reply %x on %s", c.data, c.char)
	}
	if !bonded(s, DisplayWatch) {
		t.Fatal("not bonded")
	}
}

// Dexcom's watch app: a long keep-alive, an idle link while the person is asked, then a second
// keep-alive and the bond request once the app is in front.
func TestKeepAliveHoldsTheLinkUntilALaterBondRequest(t *testing.T) {
	s, _ := newTestSensor(t)
	s.SetBondMode(BondAsk)
	s.state.Slots[DisplayWatch] = &Slot{Key: make([]byte, 16), LastSeen: time.Now(), Unbonded: true}
	link := newFakeLink()
	h := bareHandler(s, link, DisplayWatch)
	result := make(chan bool, 1)
	go func() { result <- h.finalize() }()

	h.in <- inMsg{char: CharAuth, data: []byte{opFinalize, 0xFA}}
	expectNotify(t, link, CharAuth, []byte{opFinalize, 0x00})
	if left := time.Until(h.holdUntil); left < 249*time.Second || left > 252*time.Second {
		t.Fatalf("06 FA holds the link %v, want about 250 s", left)
	}
	expectSilence(t, link, 1500*time.Millisecond) // idle, and the link stays up
	select {
	case <-result:
		t.Fatal("the sensor hung up during the keep-alive")
	default:
	}

	h.in <- inMsg{char: CharAuth, data: []byte{opFinalize, 0x1E}}
	expectNotify(t, link, CharAuth, []byte{opFinalize, 0x00})
	if left := time.Until(h.holdUntil); left > 32*time.Second {
		t.Fatalf("06 1E holds the link %v, want about 30 s", left)
	}
	h.in <- inMsg{char: CharAuth, data: []byte{opBondRequest}}
	expectNotify(t, link, CharAuth, []byte{opBondRequest, 0x00})
	for len(pendingBonds(s)) == 0 { // the prompt goes up just after 07 00
		time.Sleep(5 * time.Millisecond)
	}
	if got := s.AcceptBond(DisplayWatch); len(got) != 1 {
		t.Fatalf("accepted %v", got)
	}
	expectNotify(t, link, CharAuth, []byte{opBondConfirmed, 0x01})
	if !<-result || !bonded(s, DisplayWatch) {
		t.Fatal("not bonded")
	}
}

// The keep-alive runs out with no bond request: the sensor hangs up.
func TestKeepAliveRunsOutWithoutABondRequest(t *testing.T) {
	shortGrace(t)
	s, _ := newTestSensor(t)
	link := newFakeLink()
	h := bareHandler(s, link, DisplayWatch)
	result := make(chan bool, 1)
	go func() { result <- h.finalize() }()
	h.in <- inMsg{char: CharAuth, data: []byte{opFinalize, 0x01}}
	expectNotify(t, link, CharAuth, []byte{opFinalize, 0x00})
	select {
	case ok := <-result:
		if ok {
			t.Fatal("reported as bonded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the sensor did not hang up")
	}
}

func TestParseBondMode(t *testing.T) {
	for _, n := range []string{"off", "refuse", "ask", "request"} {
		m, err := ParseBondMode(n)
		if err != nil || m.String() != n {
			t.Fatalf("%s: %v %v", n, m, err)
		}
	}
	if _, err := ParseBondMode("smp"); err == nil {
		t.Fatal("accepted an unknown mode")
	}
}

// The sensor counts as bonded, for the control subscription, once some display has bonded; a
// key that has not bonded yet, or whose bond the sensor lost, does not count.
func TestSensorBondFollowsTheDisplays(t *testing.T) {
	s, _ := newTestSensor(t)
	now := time.Now()
	s.Authenticated("W", DisplayWatch, make([]byte, 16), now)
	if s.Bonded() {
		t.Fatal("bonded with only an unbonded watch key")
	}
	s.MarkBonded(DisplayWatch)
	if !s.Bonded() || !s.Status()["bond"].(map[string]interface{})["bonded"].(bool) {
		t.Fatal("not bonded once the watch bonded")
	}
	s.LoseBond(DisplayWatch)
	if s.Bonded() {
		t.Fatal("still bonded after losing the watch's bond")
	}
}

// The Dexcom app's session is bonded, and a phone's apps share its bond: a key of ours that
// never bonded must not leave the app's client refused.
func TestDexcomAppSessionBondsItsDisplay(t *testing.T) {
	s, _ := newTestSensor(t)
	s.state.Slots[DisplayPhone] = &Slot{Key: make([]byte, 16), Unbonded: true}
	s.AppSession(DisplayPhone, time.Now())
	if !s.Bonded() {
		t.Fatal("the sensor refuses the Dexcom app's client as unbonded")
	}
}

// A link whose radio plays the display's system, with the display's half of the bond.
type systemLink struct {
	*fakeLink
	mu    sync.Mutex
	bonds map[byte]bool
}

func (l *systemLink) HasBond(d byte) bool { l.mu.Lock(); defer l.mu.Unlock(); return l.bonds[d] }
func (l *systemLink) SetBond(d byte, b bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bonds[d] = b
}

// A display that forgot the sensor gets 05 01 02 though the sensor still holds its half; the new
// bond gives the display its half back.
func TestADisplayThatForgotTheSensorBondsAgain(t *testing.T) {
	key := []byte("0123456789abcdef")
	for _, held := range []bool{true, false} {
		s, _ := newTestSensor(t)
		s.state.Slots[DisplayPhone] = &Slot{Key: key, LastSeen: time.Now()}
		s.Tick(time.Now())
		link := &systemLink{fakeLink: newFakeLink(), bonds: map[byte]bool{DisplayPhone: held}}
		h := newHandler(s, link, AdvertFull)
		h.Write(CharAuth, append([]byte{opAuthChallengeTx, 1, 2, 3, 4, 5, 6, 7, 8}, DisplayPhone))
		reply := link.recv(t)
		h.Write(CharAuth, append([]byte{opAuthAnswer}, EncryptChallenge(reply.data[9:17], key)...))
		want := byte(0x02)
		if held {
			want = 0x01
		}
		expectNotify(t, link.fakeLink, CharAuth, []byte{opAuthStatus, 0x01, want})
		if !s.HasBond(DisplayPhone) {
			t.Error("the sensor's half went with the display's")
		}
		link.Close()
	}

	s, _ := newTestSensor(t)
	s.state.Slots[DisplayPhone] = &Slot{Key: key, Unbonded: true}
	link := &systemLink{fakeLink: newFakeLink(), bonds: map[byte]bool{}}
	defer link.Close()
	if h := (&handler{sensor: s, link: link, displayType: DisplayPhone, done: make(chan struct{})}); !h.bond() {
		t.Fatal("no bond")
	}
	if !s.HasBond(DisplayPhone) || !link.HasBond(DisplayPhone) {
		t.Fatal("a new bond did not reach both sides")
	}
}
