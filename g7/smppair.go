package g7

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"log"
	"time"
)

// Real pairing, at the "pair" bond level: LE Secure Connections, just works, with the sensor as
// the responder. After the Pairing Response (smp.go), from an Apple Watch's packet log with a
// real G7:
//
//	watch   0C public key      on the tap on Pair
//	sensor  0C public key, 03 confirm
//	watch   04 random
//	sensor  04 random
//	watch   0D key check
//	sensor  0D key check
//	        the watch encrypts the link: the controller asks the sensor for the key
//	sensor  08 identity key, 09 identity address
//	watch   08 identity key, 09 identity address
//
// At later connections the watch encrypts the link within 50 ms, before the app says anything.

// Bond is one device's Bluetooth bond. It belongs to the device's system, not to an app: every
// app on a phone shares it.
type Bond struct {
	LTK         []byte    `json:"ltk"`           // most significant byte first
	IRK         []byte    `json:"irk,omitempty"` // resolves the device's changing addresses
	Address     BTAddress `json:"address"`
	DisplayType byte      `json:"displayType"` // of the app that asked for the bond
	Made        time.Time `json:"made"`
}

func (b *Bond) matches(a BTAddress) bool { return b.Address == a || a.resolves(b.IRK) }

// identityKey is the sensor's own identity resolving key, made once. Caller holds s.mu.
func (s *Sensor) identityKey() []byte {
	if len(s.state.IRK) != 16 {
		s.state.IRK = randomBytes(16)
	}
	return s.state.IRK
}

func (s *Sensor) addBond(b *Bond) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := []*Bond{b}
	for _, old := range s.state.Bonds {
		if old.Address != b.Address {
			kept = append(kept, old)
		}
	}
	s.state.Bonds = kept
	s.save()
}

// bondKey is the long-term key for the device at an address, nil when it has no bond.
func (s *Sensor) bondKey(a BTAddress) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.state.Bonds {
		if b.matches(a) {
			return b.LTK
		}
	}
	return nil
}

// dropBonds removes the bonds a display type made. Caller holds s.mu.
func (s *Sensor) dropBonds(displayType byte) {
	var kept []*Bond
	for _, b := range s.state.Bonds {
		if b.DisplayType != displayType {
			kept = append(kept, b)
		}
	}
	s.state.Bonds = kept
}

// secureConnection is the state of a real pairing. Guarded by pairing.mu.
type secureConnection struct {
	link        EncryptingLink
	sensor      *Sensor
	displayType byte

	request, response pairingFeatures
	private           *ecdh.PrivateKey
	peerKey           []byte // X, most significant byte first
	dhKey             []byte
	na, nb            []byte
	ltk               []byte
	expect            byte // the display's next message
	peerIRK           []byte
}

// step takes the display's next message. It returns the reason to fail the pairing with, or 0.
func (p *pairing) step(pdu []byte) byte {
	sc := p.sc
	if pdu[0] != sc.expect {
		return smpReasonUnspecified
	}
	want := map[byte]int{smpPairingPublicKey: 65, smpPairingRandom: 17, smpKeyCheck: 17, smpIdentityKey: 17, smpIdentityAddress: 8}
	if len(pdu) != want[pdu[0]] {
		return smpReasonInvalid
	}
	body := pdu[1:]
	zero := make([]byte, 16)
	display, sensor := sc.link.DisplayAddress(), sc.link.SensorAddress()

	switch pdu[0] {
	case smpPairingPublicKey:
		private, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return smpReasonUnspecified
		}
		if sc.dhKey, err = dhKey(private, body); err != nil {
			return smpReasonInvalid
		}
		sc.private, sc.peerKey, sc.nb = private, reversed(body[:32]), randomBytes(16)
		sc.expect = smpPairingRandom
		p.emit(pairingEvent{step: pairingAccepted})
		mine := wirePublicKey(private)
		p.send(append([]byte{smpPairingPublicKey}, mine...))
		p.send(append([]byte{smpPairingConfirm}, reversed(smpF4(reversed(mine[:32]), sc.peerKey, sc.nb, 0))...))

	case smpPairingRandom:
		sc.na = reversed(body)
		sc.expect = smpKeyCheck
		p.send(append([]byte{smpPairingRandom}, reversed(sc.nb)...))

	case smpKeyCheck:
		macKey, ltk := smpF5(sc.dhKey, sc.na, sc.nb, display.bytes(), sensor.bytes())
		theirs := smpF6(macKey, sc.na, sc.nb, zero, sc.request.ioCap(), display.bytes(), sensor.bytes())
		if !bytes.Equal(theirs, reversed(body)) {
			return smpReasonKeyCheck
		}
		// The display encrypts the link as soon as it has the sensor's check, so the key is
		// ready before the check goes out.
		sc.ltk, sc.expect = ltk, 0
		mine := smpF6(macKey, sc.nb, sc.na, zero, sc.response.ioCap(), sensor.bytes(), display.bytes())
		p.send(append([]byte{smpKeyCheck}, reversed(mine)...))

	case smpIdentityKey:
		sc.peerIRK = reversed(body)
		sc.expect = smpIdentityAddress

	case smpIdentityAddress:
		var a BTAddress
		a.Random = body[0] != 0
		copy(a.Addr[:], reversed(body[1:]))
		p.bonded(a)
	}
	return 0
}

// encrypted follows the link's encryption: once it is on, the identity keys are exchanged, the
// sensor's first.
func (p *pairing) encrypted(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	sc := p.sc
	if p.over || sc.ltk == nil || sc.expect != 0 {
		return
	}
	if !on {
		p.over = true
		p.emit(pairingEvent{step: pairingRefused, reason: smpReasonUnspecified})
		return
	}
	if sc.response.ResponderKeys&smpKeyIdentity != 0 {
		sc.sensor.mu.Lock()
		irk := append([]byte(nil), sc.sensor.identityKey()...)
		sc.sensor.mu.Unlock()
		own := sc.link.SensorAddress().bytes()
		p.send(append([]byte{smpIdentityKey}, reversed(irk)...))
		p.send(append([]byte{smpIdentityAddress, own[0]}, reversed(own[1:])...))
	}
	if sc.response.InitiatorKeys&smpKeyIdentity != 0 {
		sc.expect = smpIdentityKey
		return
	}
	p.bonded(sc.link.DisplayAddress())
}

func (p *pairing) bonded(identity BTAddress) {
	sc := p.sc
	p.over = true
	sc.sensor.addBond(&Bond{LTK: sc.ltk, IRK: sc.peerIRK, Address: identity, DisplayType: sc.displayType, Made: time.Now()})
	p.emit(pairingEvent{step: pairingBonded})
}

// key is the pairing's own long-term key, once its checks have passed.
func (p *pairing) key() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sc.ltk
}

// answerKeyRequests has the controller's requests for a long-term key answered from the bonds,
// at the pair level.
func answerKeyRequests(s *Sensor, link EncryptingLink) {
	link.OnKeyRequest(func() []byte {
		if s.BondMode() != BondPair {
			return nil
		}
		key := s.bondKey(link.DisplayAddress())
		if key == nil {
			log.Printf("%s: the display's system asked to encrypt, but the sensor has no bond with it", link.Addr())
		} else {
			log.Printf("%s: encrypting with the bond's key", link.Addr())
		}
		return key
	})
}
