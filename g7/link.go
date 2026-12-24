package g7

// Char names the CGM service characteristics a session talks on.
type Char int

const (
	CharAuth Char = iota
	CharControl
	CharBackfill
	CharCertificate
)

func (c Char) String() string {
	return [...]string{"auth", "control", "backfill", "cert"}[c]
}

// Link is one central's connection, as the BLE layer provides it.
type Link interface {
	Addr() string
	Notify(c Char, b []byte) error
	Close()
}

// SecurityLink is implemented by a link that reaches the Bluetooth security manager of the
// display's system (the link's L2CAP channel 6): a Bluetooth adapter does, the iOS Simulator's
// socket does not. The messages are Security Manager PDUs, opcode first.
type SecurityLink interface {
	SendSMP(pdu []byte) error
	// OnSMP has f called with each message the display's system sends, in order.
	OnSMP(f func(pdu []byte))
}

// EncryptingLink is a SecurityLink whose controller can encrypt it with a key the sensor holds,
// which real pairing needs.
type EncryptingLink interface {
	Link
	SecurityLink
	DisplayAddress() BTAddress // as used on this link: a phone's changes
	SensorAddress() BTAddress
	// OnKeyRequest has f called when the display's system starts encryption: f returns the
	// long-term key, most significant byte first, or nil for none.
	OnKeyRequest(f func() []byte)
	// OnEncryption has f called when encryption comes on, or fails to.
	OnEncryption(f func(on bool))
	// Encrypted reports whether the link is encrypted, or is about to be: its key was given.
	Encrypted() bool
}

// Handler is the sensor's side of one connection. The BLE layer calls it
// from that connection's own goroutine, in the order the central's writes
// arrived, so an implementation needs no locking of its own.
type Handler interface {
	Write(c Char, data []byte)
	Subscribed(c Char)
	Closed()
}

// NewHandler builds the handler for a new link. mode is what the sensor was
// advertising when the link came up. Tests override it to install a stub.
var NewHandler = newHandler
