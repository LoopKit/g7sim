package g7

import (
	"bytes"
	"crypto/aes"
	"crypto/ecdh"
	"errors"
)

// The LE Secure Connections functions of the Bluetooth Core Specification (Vol 3, Part H, 2.2).
// Values are most significant byte first, as the specification writes them. The channel and the
// controller carry them the other way round: see reversed.

func reversed(b []byte) []byte {
	out := make([]byte, len(b))
	for i, v := range b {
		out[len(b)-1-i] = v
	}
	return out
}

func aesBlock(key, block []byte) []byte {
	c, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // every key here is 16 bytes
	}
	out := make([]byte, 16)
	c.Encrypt(out, block)
	return out
}

func aesCMAC(key, msg []byte) []byte {
	double := func(b []byte) []byte {
		out := make([]byte, 16)
		for i := range b {
			out[i] = b[i] << 1
			if i < 15 {
				out[i] |= b[i+1] >> 7
			}
		}
		if b[0]&0x80 != 0 {
			out[15] ^= 0x87
		}
		return out
	}
	subkey := double(aesBlock(key, make([]byte, 16)))
	msg = append([]byte(nil), msg...)
	if len(msg) == 0 || len(msg)%16 != 0 {
		subkey = double(subkey)
		msg = append(msg, 0x80)
		for len(msg)%16 != 0 {
			msg = append(msg, 0)
		}
	}
	for i := range subkey {
		msg[len(msg)-16+i] ^= subkey[i]
	}
	x := make([]byte, 16)
	for ; len(msg) > 0; msg = msg[16:] {
		for i := range x {
			x[i] ^= msg[i]
		}
		x = aesBlock(key, x)
	}
	return x
}

// smpF4 is the confirm value.
func smpF4(u, v, x []byte, z byte) []byte {
	return aesCMAC(x, bytes.Join([][]byte{u, v, {z}}, nil))
}

var smpF5Salt = []byte{0x6C, 0x88, 0x83, 0x91, 0xAA, 0xF5, 0xA5, 0x38, 0x60, 0x37, 0x0B, 0xDB, 0x5A, 0x60, 0x83, 0xBE}

// smpF5 derives the key for the checks and the long-term key.
func smpF5(dhKey, n1, n2, a1, a2 []byte) (macKey, ltk []byte) {
	t := aesCMAC(smpF5Salt, dhKey)
	f := func(counter byte) []byte {
		return aesCMAC(t, bytes.Join([][]byte{{counter}, []byte("btle"), n1, n2, a1, a2, {0x01, 0x00}}, nil))
	}
	return f(0), f(1)
}

// smpF6 is the key check.
func smpF6(macKey, n1, n2, r, ioCap, a1, a2 []byte) []byte {
	return aesCMAC(macKey, bytes.Join([][]byte{n1, n2, r, ioCap, a1, a2}, nil))
}

// smpAh is the hash half of a resolvable private address.
func smpAh(irk, prand []byte) []byte {
	return aesBlock(irk, append(make([]byte, 13), prand...))[13:]
}

// dhKey takes the peer's public key as the channel carries it: X then Y, each reversed.
func dhKey(private *ecdh.PrivateKey, wire []byte) ([]byte, error) {
	if len(wire) != 64 {
		return nil, errors.New("public key is not 64 bytes")
	}
	// NewPublicKey refuses a point that is not on the curve.
	peer, err := ecdh.P256().NewPublicKey(append(append([]byte{0x04}, reversed(wire[:32])...), reversed(wire[32:])...))
	if err != nil {
		return nil, err
	}
	return private.ECDH(peer)
}

func wirePublicKey(private *ecdh.PrivateKey) []byte {
	b := private.PublicKey().Bytes() // 04 X Y
	return append(reversed(b[1:33]), reversed(b[33:])...)
}

// BTAddress is a Bluetooth device address, most significant byte first.
type BTAddress struct {
	Random bool    `json:"random"`
	Addr   [6]byte `json:"addr"`
}

func (a BTAddress) bytes() []byte {
	t := byte(0)
	if a.Random {
		t = 1
	}
	return append([]byte{t}, a.Addr[:]...)
}

// resolves reports whether a is a private address made with irk.
func (a BTAddress) resolves(irk []byte) bool {
	return a.Random && a.Addr[0]>>6 == 1 && len(irk) == 16 && bytes.Equal(smpAh(irk, a.Addr[:3]), a.Addr[3:])
}
