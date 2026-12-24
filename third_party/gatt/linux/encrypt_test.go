package linux

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/paypal/gatt/linux/cmd"
	"github.com/paypal/gatt/linux/evt"
)

// controller answers each command the stack writes, as a controller does.
type controller struct {
	fakeDevice
	c *cmd.Cmd
}

func (d *controller) Write(b []byte) (int, error) {
	d.fakeDevice.Write(b)
	go d.c.HandleComplete([]byte{1, b[1], b[2], 0})
	return len(b), nil
}

func newEncryptionLink(t *testing.T) (*testLink, *controller) {
	l := newTestLink(t, false)
	d := &controller{}
	d.c = cmd.NewCmd(d)
	l.hci.c = d.c
	return l, d
}

func ltkRequest(random byte) []byte {
	return []byte{byte(evt.LELTKRequest), testHandle, 0, random, 0, 0, 0, 0, 0, 0, 0, 0, 0}
}

func TestKeyRequestIsAnsweredWithTheKeyReversed(t *testing.T) {
	l, d := newEncryptionLink(t)
	key := make([]byte, 16)
	want := []byte{0x01, 0x1A, 0x20, 18, testHandle, 0}
	for i := range key {
		key[i] = byte(i)
		want = append(want, byte(15-i))
	}
	l.c.SetKeyHandler(func() []byte { return key })
	if err := l.hci.handleLEMeta(ltkRequest(0)); err != nil {
		t.Fatal(err)
	}
	if got := d.written(); len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Fatalf("wrote % x, want % x", got, want)
	}
	if !l.c.Encrypted() {
		t.Fatal("not marked encrypted once the key was given")
	}
}

func TestKeyRequestWithNoKeyIsRefused(t *testing.T) {
	for name, setup := range map[string]func(c *conn) byte{
		"no handler":  func(c *conn) byte { return 0 },
		"no bond":     func(c *conn) byte { c.SetKeyHandler(func() []byte { return nil }); return 0 },
		"legacy bond": func(c *conn) byte { c.SetKeyHandler(func() []byte { return make([]byte, 16) }); return 7 },
	} {
		l, d := newEncryptionLink(t)
		if err := l.hci.handleLEMeta(ltkRequest(setup(l.c))); err != nil {
			t.Fatal(err)
		}
		if got := d.written(); len(got) != 1 || !bytes.Equal(got[0], []byte{0x01, 0x1B, 0x20, 2, testHandle, 0}) {
			t.Fatalf("%s: wrote % x", name, got)
		}
		if l.c.Encrypted() {
			t.Fatalf("%s: marked encrypted", name)
		}
	}
}

func TestEncryptionChangeReachesTheHandler(t *testing.T) {
	l, _ := newEncryptionLink(t)
	var got []bool
	l.c.SetEncryptionHandler(func(on bool) { got = append(got, on) })
	l.hci.handleEncryptionChange([]byte{0, testHandle, 0, 1})
	if !l.c.Encrypted() {
		t.Fatal("not encrypted")
	}
	l.hci.handleEncryptionChange([]byte{0x06, testHandle, 0, 0}) // PIN or key missing
	if l.c.Encrypted() || len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("handler saw %v", got)
	}
}

// Key replies go out while the advertiser is being switched on and off.
func TestCommandsFromSeveralGoroutines(t *testing.T) {
	l, _ := newEncryptionLink(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				l.hci.handleLEMeta(ltkRequest(0))
				l.hci.SetScanEnable(false, false)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a command never completed")
	}
}

func TestPeerAddressIsMostSignificantByteFirst(t *testing.T) {
	l, _ := newEncryptionLink(t)
	l.hci.advmu = &sync.Mutex{}
	l.hci.AcceptMasterHandler = func(*PlatData) {}
	const handle = testHandle + 1
	event := []byte{byte(evt.LEConnectionComplete), 0, handle, 0, 1, 1, 0x91, 0xF8, 0x43, 0x66, 0x63, 0x69, 24, 0, 0, 0, 72, 0, 0}
	l.hci.handleConnection(event)
	addr, random := l.hci.conn(handle).PeerAddress()
	if want := [6]byte{0x69, 0x63, 0x66, 0x43, 0xF8, 0x91}; addr != want || !random {
		t.Fatalf("peer address % x (random %v), want % x", addr, random, want)
	}
}
