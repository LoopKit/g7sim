package g7

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeEncryptingLink also plays the controller: a test's phone starts encryption through it.
type fakeEncryptingLink struct {
	*fakeSecurityLink
	display      BTAddress
	key          func() []byte
	onEncryption func(bool)
	on           bool
}

var testSensorAddress = BTAddress{Random: true, Addr: [6]byte{0xE9, 1, 2, 3, 4, 5}}

func (l *fakeEncryptingLink) DisplayAddress() BTAddress { return l.display }
func (l *fakeEncryptingLink) SensorAddress() BTAddress  { return testSensorAddress }
func (l *fakeEncryptingLink) OnKeyRequest(f func() []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.key = f
}
func (l *fakeEncryptingLink) OnEncryption(f func(bool)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onEncryption = f
}
func (l *fakeEncryptingLink) Encrypted() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.on
}

// encrypt is the phone starting encryption with its key: it comes on if the sensor has the same.
func (l *fakeEncryptingLink) encrypt(key []byte) bool {
	l.mu.Lock()
	f, changed := l.key, l.onEncryption
	l.mu.Unlock()
	ok := f != nil && key != nil && bytes.Equal(f(), key)
	l.mu.Lock()
	l.on = ok
	l.mu.Unlock()
	if changed != nil {
		changed(ok)
	}
	return ok
}

func (l *fakeEncryptingLink) next(t *testing.T, opcode byte) []byte {
	t.Helper()
	select {
	case pdu := <-l.sent:
		if pdu[0] != opcode {
			t.Fatalf("sensor sent % x, want opcode %02x", pdu, opcode)
		}
		return pdu[1:]
	case <-time.After(2 * time.Second):
		t.Fatalf("sensor did not send opcode %02x", opcode)
	}
	return nil
}

// phone is a device's Bluetooth system: the initiator's half of the pairing.
type phone struct {
	irk      []byte
	identity BTAddress
	ltk      []byte
}

func newPhone() *phone {
	return &phone{irk: randomBytes(16), identity: BTAddress{Addr: [6]byte{0x10, 0x20, 0x30, 0x40, 0x50, 0x60}}}
}

// address is a fresh resolvable private address, as a phone uses from one link to the next.
func (p *phone) address() BTAddress {
	a := BTAddress{Random: true}
	copy(a.Addr[:3], randomBytes(3))
	a.Addr[0] = a.Addr[0]&0x3F | 0x40
	copy(a.Addr[3:], smpAh(p.irk, a.Addr[:3]))
	return a
}

func (p *phone) link() *fakeEncryptingLink {
	return &fakeEncryptingLink{fakeSecurityLink: newFakeSecurityLink(), display: p.address()}
}

// exchange runs the pairing from the Security Request to the sensor's key check. With spoil set
// the phone's own check is wrong.
func (p *phone) exchange(t *testing.T, l *fakeEncryptingLink, spoil bool) {
	t.Helper()
	l.expectSent(t, recordedSecurityRequest)
	l.system(t, recordedPairingRequest)
	l.expectSent(t, recordedPairingResponse)

	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mine := wirePublicKey(private)
	l.system(t, append([]byte{0x0C}, mine...))
	theirs := l.next(t, 0x0C)
	confirm := l.next(t, 0x03)
	na := randomBytes(16)
	l.system(t, append([]byte{0x04}, reversed(na)...))
	nb := reversed(l.next(t, 0x04))
	if !bytes.Equal(reversed(confirm), smpF4(reversed(theirs[:32]), reversed(mine[:32]), nb, 0)) {
		t.Fatal("the sensor's confirm value does not match its random")
	}
	shared, err := dhKey(private, theirs)
	if err != nil {
		t.Fatal(err)
	}
	a, b, zero := l.display.bytes(), testSensorAddress.bytes(), make([]byte, 16)
	macKey, ltk := smpF5(shared, na, nb, a, b)
	check := smpF6(macKey, na, nb, zero, []byte{0x09, 0x00, 0x00}, a, b)
	if spoil {
		check[0] ^= 1
	}
	l.system(t, append([]byte{0x0D}, reversed(check)...))
	if spoil {
		return
	}
	if !bytes.Equal(reversed(l.next(t, 0x0D)), smpF6(macKey, nb, na, zero, []byte{0x09, 0x00, 0x03}, b, a)) {
		t.Fatal("the sensor's key check is wrong")
	}
	p.ltk = ltk
}

func (p *phone) sendIdentity(t *testing.T, l *fakeEncryptingLink) {
	t.Helper()
	l.next(t, 0x08)
	own := l.next(t, 0x09)
	if own[0] != 1 || !bytes.Equal(reversed(own[1:]), testSensorAddress.Addr[:]) {
		t.Fatalf("sensor's identity address % x", own)
	}
	l.system(t, append([]byte{0x08}, reversed(p.irk)...))
	id := p.identity.bytes()
	l.system(t, append([]byte{0x09, id[0]}, reversed(id[1:])...))
}

func pairSensor(t *testing.T) *Sensor {
	t.Helper()
	s, _ := newTestSensor(t)
	s.SetBondMode(BondPair)
	return s
}

// askToBond runs finalize for a new key up to the Security Request.
func askToBond(t *testing.T, s *Sensor, l *fakeEncryptingLink, display byte) chan bool {
	t.Helper()
	s.mu.Lock()
	s.state.Slots[display] = &Slot{Key: make([]byte, 16), LastSeen: time.Now(), Unbonded: true}
	s.mu.Unlock()
	h := bareHandler(s, l, display)
	answerKeyRequests(s, l)
	result := make(chan bool, 1)
	go func() { result <- h.finalize() }()
	h.in <- inMsg{char: CharAuth, data: []byte{opFinalize, 0x1E}}
	expectNotify(t, l.fakeLink, CharAuth, []byte{opFinalize, 0x00})
	h.in <- inMsg{char: CharAuth, data: []byte{opBondRequest}}
	expectNotify(t, l.fakeLink, CharAuth, []byte{opBondRequest, 0x00})
	return result
}

func pairPhone(t *testing.T, s *Sensor, p *phone, display byte) *fakeEncryptingLink {
	t.Helper()
	l := p.link()
	result := askToBond(t, s, l, display)
	p.exchange(t, l, false)
	if !l.encrypt(p.ltk) {
		t.Fatal("the two sides made different keys")
	}
	p.sendIdentity(t, l)
	expectNotify(t, l.fakeLink, CharAuth, []byte{opBondConfirmed, 0x01})
	if !<-result {
		t.Fatal("not bonded")
	}
	return l
}

func reconnect(s *Sensor, p *phone) *fakeEncryptingLink {
	l := p.link()
	answerKeyRequests(s, l)
	return l
}

func TestPairingBondsAndLaterLinksEncrypt(t *testing.T) {
	s := pairSensor(t)
	p := newPhone()
	first := pairPhone(t, s, p, DisplayPhone)
	again := reconnect(s, p)
	if again.display == first.display {
		t.Fatal("the phone's address did not change")
	}
	if !again.encrypt(p.ltk) {
		t.Fatal("a bonded phone could not encrypt from a new address")
	}
	if stranger := newPhone(); reconnect(s, stranger).encrypt(p.ltk) {
		t.Fatal("a phone the sensor never bonded got the key")
	}
}

func TestPhoneAndWatchBondSeparately(t *testing.T) {
	s := pairSensor(t)
	p, w := newPhone(), newPhone()
	w.identity.Addr[5]++
	pairPhone(t, s, p, DisplayPhone)
	pairPhone(t, s, w, DisplayWatch)
	s.ForgetBond(DisplayWatch)
	if !reconnect(s, p).encrypt(p.ltk) {
		t.Fatal("forgetting the watch's bond dropped the phone's")
	}
	if reconnect(s, w).encrypt(w.ltk) {
		t.Fatal("the watch's bond was not forgotten")
	}
}

func TestForgottenPhoneCanPairAgain(t *testing.T) {
	s := pairSensor(t)
	p := newPhone()
	pairPhone(t, s, p, DisplayPhone)
	old := p.ltk
	s.ForgetSlots()
	if reconnect(s, p).encrypt(old) {
		t.Fatal("the bond outlived /forget")
	}
	pairPhone(t, s, p, DisplayPhone)
	if reconnect(s, p).encrypt(old) || !reconnect(s, p).encrypt(p.ltk) {
		t.Fatal("the new bond did not replace the old one")
	}
}

func TestWrongKeyCheckFailsThePairing(t *testing.T) {
	s := pairSensor(t)
	p := newPhone()
	l := p.link()
	result := askToBond(t, s, l, DisplayPhone)
	p.exchange(t, l, true)
	l.expectSent(t, []byte{0x05, smpReasonKeyCheck})
	expectHangUp(t, result, 2*time.Second)
	if len(s.state.Bonds) != 0 || s.Bonded() {
		t.Fatal("a failed pairing left a bond")
	}
}

// The link drops, or encryption fails, after the checks: no bond without an encrypted link.
func TestEncryptionThatFailsLeavesNoBond(t *testing.T) {
	s := pairSensor(t)
	p := newPhone()
	l := p.link()
	result := askToBond(t, s, l, DisplayPhone)
	p.exchange(t, l, false)
	l.encrypt(randomBytes(16))
	expectHangUp(t, result, 2*time.Second)
	if len(s.state.Bonds) != 0 {
		t.Fatal("a failed pairing left a bond")
	}
}

func TestLegacyPairingIsRefused(t *testing.T) {
	s := pairSensor(t)
	l := newPhone().link()
	result := askToBond(t, s, l, DisplayPhone)
	l.expectSent(t, recordedSecurityRequest)
	l.system(t, []byte{0x01, 0x00, 0x00, 0x01, 0x10, 0x03, 0x03})
	l.expectSent(t, []byte{0x05, smpReasonAuthRequirements})
	expectHangUp(t, result, 2*time.Second)
}

// A second app on a phone that has bonded: the system has encrypted the link already.
func TestSecondAppSharesThePhonesBond(t *testing.T) {
	s := pairSensor(t)
	p := newPhone()
	pairPhone(t, s, p, DisplayPhone)
	l := reconnect(s, p)
	if !l.encrypt(p.ltk) {
		t.Fatal("no encryption")
	}
	result := askToBond(t, s, l, DisplayMedical)
	expectNotify(t, l.fakeLink, CharAuth, []byte{opBondConfirmed, 0x01})
	if !<-result {
		t.Fatal("not bonded")
	}
	l.expectNothingSent(t)
}

// The verdict at a reconnect follows the link's encryption.
func TestReconnectVerdictFollowsEncryption(t *testing.T) {
	for _, encrypted := range []bool{true, false} {
		s := pairSensor(t)
		p := newPhone()
		pairPhone(t, s, p, DisplayPhone)
		l := reconnect(s, p)
		if encrypted {
			l.encrypt(p.ltk)
		}
		h := bareHandler(s, l, DisplayPhone)
		key := s.SlotKey(DisplayPhone)
		got := make(chan bool, 1)
		go func() {
			bonded, _ := h.challenge(append(append([]byte{opAuthChallengeTx}, make([]byte, 8)...), DisplayPhone), false)
			got <- bonded
		}()
		reply := l.fakeLink.recv(t)
		h.in <- inMsg{char: CharAuth, data: append([]byte{opAuthAnswer}, EncryptChallenge(reply.data[9:17], key)...)}
		if bonded := <-got; bonded != encrypted {
			t.Fatalf("encrypted %v: reported bonded %v", encrypted, bonded)
		}
	}
}

func TestBondsSurviveARestart(t *testing.T) {
	s := pairSensor(t)
	s.path = filepath.Join(t.TempDir(), "state.json")
	p := newPhone()
	pairPhone(t, s, p, DisplayPhone)
	if _, err := os.Stat(s.path); err != nil {
		t.Fatal(err)
	}
	state, err := LoadState(s.path)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewSensor(state, "", s.Timing)
	restarted.SetBondMode(BondPair)
	if !reconnect(restarted, p).encrypt(p.ltk) {
		t.Fatal("the bond did not survive a restart")
	}
	if !bytes.Equal(restarted.state.IRK, s.state.IRK) || len(s.state.IRK) != 16 {
		t.Fatal("the sensor's identity key changed")
	}
}
