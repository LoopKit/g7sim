package linux

import (
	"bytes"
	"encoding/binary"
	"log"

	"github.com/paypal/gatt/linux/cmd"
	"github.com/paypal/gatt/linux/evt"
)

// Encryption of a link by its central. The controller does the encrypting: it
// asks for the long-term key when the central starts, and reports the result.
// The key comes from the package's user; with no handler set there is none.

// SetKeyHandler has f called for the long-term key, most significant byte
// first. nil from f tells the central there is no key.
func (c *conn) SetKeyHandler(f func() []byte) {
	c.smu.Lock()
	c.keyHandler = f
	c.smu.Unlock()
}

// SetEncryptionHandler has f called when encryption comes on, or fails to.
func (c *conn) SetEncryptionHandler(f func(on bool)) {
	c.smu.Lock()
	c.encHandler = f
	c.smu.Unlock()
}

// Encrypted reports whether the link's key was given to the controller and
// encryption has not failed since.
func (c *conn) Encrypted() bool {
	c.smu.Lock()
	defer c.smu.Unlock()
	return c.encrypted
}

// PeerAddress is the central's address on this link, most significant byte first.
func (c *conn) PeerAddress() (addr [6]byte, random bool) { return c.peer, c.peerRandom }

func (h *HCI) conn(handle uint16) *conn {
	h.connsmu.Lock()
	defer h.connsmu.Unlock()
	return h.conns[handle]
}

func (h *HCI) handleLTKRequest(b []byte) error {
	ep := &evt.LELTKRequestEP{}
	if err := ep.Unmarshal(b); err != nil {
		return err
	}
	var key []byte
	c := h.conn(ep.ConnectionHandle)
	// Keys made by LE Secure Connections are asked for with both of these zero.
	if c != nil && ep.RandomNumber == 0 && ep.EncryptionDiversifier == 0 {
		c.smu.Lock()
		f := c.keyHandler
		c.smu.Unlock()
		if f != nil {
			key = f()
		}
	}
	if len(key) != 16 {
		log.Printf("hci: no key for link 0x%04x", ep.ConnectionHandle)
		_, err := h.c.Send(cmd.LELTKNegReply{ConnectionHandle: ep.ConnectionHandle})
		return err
	}
	r := cmd.LELTKReply{ConnectionHandle: ep.ConnectionHandle}
	for i, v := range key {
		r.LongTermKey[15-i] = v
	}
	c.smu.Lock()
	c.encrypted = true
	c.smu.Unlock()
	_, err := h.c.Send(r)
	return err
}

func (h *HCI) handleEncryptionChange(b []byte) error {
	var ep struct {
		Status  uint8
		Handle  uint16
		Enabled uint8
	}
	if err := binary.Read(bytes.NewReader(b), binary.LittleEndian, &ep); err != nil {
		return err
	}
	c := h.conn(ep.Handle)
	if c == nil {
		return nil
	}
	on := ep.Status == 0 && ep.Enabled != 0
	log.Printf("hci: link 0x%04x encrypted: %v (status 0x%02x)", ep.Handle, on, ep.Status)
	c.smu.Lock()
	c.encrypted = on
	f := c.encHandler
	c.smu.Unlock()
	if f != nil {
		f(on)
	}
	return nil
}
