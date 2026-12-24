package g7

import (
	"bytes"
	"crypto/ecdh"
	"encoding/hex"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The sample data of the Bluetooth Core Specification, Vol 3, Part H, Appendix D, and of RFC 4493.
func TestSecureConnectionsSampleData(t *testing.T) {
	h := func(s string) []byte { return unhex(t, s) }
	check := func(name string, got []byte, want string) {
		t.Helper()
		if !bytes.Equal(got, h(want)) {
			t.Errorf("%s = %x, want %s", name, got, want)
		}
	}
	cmacKey := h("2b7e151628aed2a6abf7158809cf4f3c")
	check("CMAC, empty", aesCMAC(cmacKey, nil), "bb1d6929e95937287fa37d129b756746")
	check("CMAC, one block", aesCMAC(cmacKey, h("6bc1bee22e409f96e93d7e117393172a")), "070a16b46b4d4144f79bdd9dd04a287c")

	u := h("20b003d2f297be2c5e2c83a7e9f9a5b9eff49111acf4fddbcc0301480e359de6")
	v := h("55188b3d32f6bb9a900afcfbeed4e72a59cb9ac2f19d7cfb6b4fdd49f47fc5fd")
	n1, n2 := h("d5cb8454d177733effffb2ec712baeab"), h("a6e8e7cc25a75f6e216583f7ff3dc4cf")
	a1, a2 := h("0056123737bfce"), h("00a713702dcfc1")
	check("f4", smpF4(u, v, n1, 0), "f2c916f107a9bd1cf1eda1bea974872d")

	shared := "ec0234a357c8ad05341010a60a397d9b99796b13b4f866f1868d34f373bfa698"
	macKey, ltk := smpF5(h(shared), n1, n2, a1, a2)
	check("f5 MacKey", macKey, "2965f176a1084a02fd3f6a20ce636e20")
	check("f5 LTK", ltk, "6986791169d7cd23980522b594750a38")
	check("f6", smpF6(macKey, n1, n2, h("12a3343bb453bb5408da42d20c2d0fc8"), h("010102"), a1, a2), "e3c473989cd0e8c5d26c0b09da958f61")
	check("ah", smpAh(h("ec0234a357c8ad05341010a60a397d9b"), h("708194")), "0dfbaa")

	// P-256 data set 1.
	a, err := ecdh.P256().NewPrivateKey(h("3f49f6d4a3c55f3874c9b3e3d2103f504aff607beb40b7995899b8a6cd3c1abd"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ecdh.P256().NewPrivateKey(v)
	if err != nil {
		t.Fatal(err)
	}
	check("public key X", reversed(wirePublicKey(a)[:32]), hex.EncodeToString(u))
	for _, pair := range [][2]*ecdh.PrivateKey{{a, b}, {b, a}} {
		got, err := dhKey(pair[0], wirePublicKey(pair[1]))
		if err != nil {
			t.Fatal(err)
		}
		check("DHKey", got, shared)
	}
}

func TestPublicKeyOffTheCurveIsRefused(t *testing.T) {
	k, _ := ecdh.P256().NewPrivateKey(unhex(t, "3f49f6d4a3c55f3874c9b3e3d2103f504aff607beb40b7995899b8a6cd3c1abd"))
	for _, wire := range [][]byte{nil, make([]byte, 64), bytes.Repeat([]byte{0xEE}, 64)} {
		if _, err := dhKey(k, wire); err == nil {
			t.Errorf("% x accepted", wire)
		}
	}
}
