package g7

import (
	"crypto/rand"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"
)

// Timing of the sensor's advertising, from Jeremy Barnum's sniffer and
// passive-scanner measurements of a real G7 (September 2026).
type Timing struct {
	ReadingInterval time.Duration // the grid: 300.00 s ± 1.2 s
	BurstDelay      time.Duration // first advert after the reading: +2.0…3.2 s

	// How long a burst lasts, measured from its first advert.
	ServedBurst   time.Duration // every expected display collected: ~7 s
	ExtendedBurst time.Duration // an expected display missing, its first two windows: ~26 s
	LateBurst     time.Duration // an expected display missing for longer: ~8 s
	EmptyBurst    time.Duration // nobody connected, an expected display missing: ~25 s

	// After the last link closes the advert keeps going this long while an
	// expected display is still missing (~19 s), or briefly once all are in.
	ExtendedTailAfterClose time.Duration
	ServedTailAfterClose   time.Duration
	ExtendedWindows        int

	// Bare adverts at +60/120/180/240 s that admit any display that has not
	// collected the reading. They start when a display lapses from the types
	// in use and go on for MinuteCallsFor; with no display in use they do not stop.
	MinuteCallLength time.Duration
	MinuteCallsFor   time.Duration

	AdvertisingInterval time.Duration // ~160 ms between adverts
	UnpairedInterval    time.Duration // ~1.3 s before a phone has paired

	SlotHold time.Duration // a display stays in use this long after the reading it last collected

	IdleDisconnect   time.Duration // the sensor closes a read link once it goes quiet
	HandshakeIdle    time.Duration
	RejectionsToLock int
	RejectionLockout time.Duration
}

func MeasuredTiming() Timing {
	return Timing{
		ReadingInterval:        300 * time.Second,
		BurstDelay:             2500 * time.Millisecond,
		ServedBurst:            7 * time.Second,
		ExtendedBurst:          26 * time.Second,
		LateBurst:              8 * time.Second,
		EmptyBurst:             25 * time.Second,
		ExtendedTailAfterClose: 19 * time.Second,
		ServedTailAfterClose:   1 * time.Second,
		ExtendedWindows:        2,
		MinuteCallLength:       3 * time.Second,
		MinuteCallsFor:         time.Hour,
		AdvertisingInterval:    160 * time.Millisecond,
		UnpairedInterval:       1300 * time.Millisecond,
		SlotHold:               15 * time.Minute,
		IdleDisconnect:         2 * time.Second,
		HandshakeIdle:          15 * time.Second,
		RejectionsToLock:       4,
		RejectionLockout:       10 * time.Minute,
	}
}

type AdvertMode int

const (
	AdvertOff  AdvertMode = iota
	AdvertFull            // name, FEBC and manufacturer data
	AdvertBare            // flags only: a burst past its first 7 s, and the minute calls
)

func (m AdvertMode) String() string {
	return [...]string{"off", "full", "bare"}[m]
}

const (
	DisplayMedical = 1
	DisplayPhone   = 2
	DisplayWatch   = 3
)

// Slot is one display type's hold on the sensor.
type Slot struct {
	Key      []byte    `json:"key"`
	LastSeen time.Time `json:"lastSeen"` // the time of the reading it last collected; zero: none yet
	Misses   int       `json:"misses"`
	// Unbonded is a key whose display has no Bluetooth bond with the sensor: its pairing ended
	// before the display's system paired, or the sensor lost its half (LoseBond). The key still authenticates (verdict 05 01 02) but the sensor serves no glucose
	// until the display bonds. A state file from before this field reads as bonded.
	Unbonded bool `json:"unbonded,omitempty"`
}

type Calibration struct {
	Glucose     uint16 `json:"glucose"`
	SensorTime  uint32 `json:"sensorTime"`
	DisplayType byte   `json:"displayType"`
}

// window is what the sensor knows about the clients of one reading.
type window struct {
	index       int
	start       time.Time // first advert
	servedTypes map[byte]bool
	servedAddrs map[string]bool
	anyLink     bool
	openLinks   int
	lastClose   time.Time
}

type Sensor struct {
	mu      sync.Mutex
	Timing  Timing
	state   *State
	path    string
	glucose *GlucoseModel

	win         *window
	rejections  int
	lockedUntil time.Time

	linksOpened, controlRefusals, pairingRefusals int

	bondMode    BondMode
	bondPending map[byte]*bondRequest // display types whose system is showing the Pair prompt

	muted   map[byte]bool // display types refused every reading, as if out of range; not saved
	stopped bool          // off the air: no advertising, no links; not saved

	addrTypes map[string]byte // display type each address last authenticated as
}

func NewSensor(state *State, path string, timing Timing) *Sensor {
	if state.Identity == nil {
		state.Identity = NewSensorIdentity(state.Serial)
	}
	s := &Sensor{
		Timing:      timing,
		state:       state,
		path:        path,
		glucose:     NewGlucoseModel(state),
		muted:       map[byte]bool{},
		bondPending: map[byte]*bondRequest{},
		addrTypes:   map[string]byte{},
	}
	s.fillReadings(time.Now())
	return s
}

// CertChain is the sensor's X.509 chain for the certificate exchange.
func (s *Sensor) CertChain() [][]byte { return s.state.Identity.CertChain() }

// SignChallenge signs the display's key-challenge nonce with the sensor leaf.
func (s *Sensor) SignChallenge(displayNonce []byte) []byte {
	return s.state.Identity.SignChallenge(displayNonce)
}

func (s *Sensor) Name() string        { return Models[s.Model()] + s.state.Suffix }
func (s *Sensor) Serial() uint64      { return s.state.Serial }
func (s *Sensor) PairingCode() string { return s.state.Code }

func (s *Sensor) sensorTime(t time.Time) uint32 {
	return uint32(t.Sub(s.state.Activation) / time.Second)
}

func (s *Sensor) readingIndex(t time.Time) int {
	if t.Before(s.state.Activation) {
		return -1
	}
	return int(t.Sub(s.state.Activation) / s.Timing.ReadingInterval)
}

func (s *Sensor) readingTime(i int) time.Time {
	return s.state.Activation.Add(time.Duration(i) * s.Timing.ReadingInterval)
}

// fillReadings generates every reading up to t that does not exist yet.
func (s *Sensor) fillReadings(t time.Time) bool {
	last := s.readingIndex(t)
	added := false
	for i := s.state.nextIndex(); i <= last; i++ {
		r := s.glucose.Reading(i, s.sensorTimeOf(i), s.Timing.ReadingInterval)
		s.state.addReading(r)
		added = true
	}
	return added
}

func (s *Sensor) sensorTimeOf(i int) uint32 {
	return uint32(time.Duration(i) * s.Timing.ReadingInterval / time.Second)
}

// Tick advances readings and windows and returns the advertising the sensor
// should be doing now.
func (s *Sensor) Tick(now time.Time) AdvertMode {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.fillReadings(now) {
		r := s.state.latest()
		log.Printf("reading %d: %s", r.Index, r)
		s.save()
	}

	idx := s.readingIndex(now)
	if idx < 0 {
		return AdvertOff
	}
	if s.win == nil || s.win.index != idx {
		s.closeWindow(now)
		s.win = &window{
			index:       idx,
			start:       s.readingTime(idx).Add(s.Timing.BurstDelay),
			servedTypes: map[byte]bool{},
			servedAddrs: map[string]bool{},
		}
	}
	if s.stopped || now.Before(s.lockedUntil) {
		return AdvertOff
	}

	// A sensor that has never paired advertises all the time, at the slower
	// unpaired interval, so a phone can find it to pair. It settles into the
	// measured grid once a phone has connected.
	if s.state.Slots[DisplayPhone] == nil {
		return AdvertFull
	}

	w := s.win
	if now.Before(w.start) {
		// Between the reading and its first advert, the previous window's
		// minute calls have ended; nothing on the air.
		return AdvertOff
	}
	// A muted display must hear nothing, as if out of range: a connection it is then refused
	// still wakes it. So once the phone has its reading the sensor goes quiet.
	if len(s.muted) > 0 && w.servedTypes[DisplayPhone] {
		return AdvertOff
	}
	if now.Before(s.burstEnd(now)) {
		if now.Before(w.start.Add(s.Timing.ServedBurst)) {
			return AdvertFull
		}
		return AdvertBare
	}
	if s.callsByTheMinute(now) {
		offset := now.Sub(w.start)
		for m := 1; m <= 4; m++ {
			call := time.Duration(m) * time.Minute
			if offset >= call && offset < call+s.Timing.MinuteCallLength {
				if s.typesInUse(now) == 0 {
					return AdvertFull
				}
				return AdvertBare
			}
		}
	}
	return AdvertOff
}

// MinuteCall says whether the window is past its burst, where only minute calls advertise.
func (s *Sensor) MinuteCall(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.minuteCall(now)
}

func (s *Sensor) minuteCall(now time.Time) bool {
	return s.win != nil && now.Sub(s.win.start) >= time.Minute
}

func (s *Sensor) closeWindow(now time.Time) {
	if s.win == nil {
		return
	}
	for t, slot := range s.state.Slots {
		if s.win.servedTypes[t] {
			slot.Misses = 0
		} else if s.isHeld(slot, now) {
			slot.Misses++
			log.Printf("window %d: display type %d did not collect (%d in a row)", s.win.index, t, slot.Misses)
		}
	}
	s.save()
}

func (s *Sensor) isHeld(slot *Slot, now time.Time) bool {
	return slot != nil && now.Sub(slot.LastSeen) < s.Timing.SlotHold
}

func (s *Sensor) burstEnd(now time.Time) time.Time {
	w := s.win
	t := s.Timing
	lastClose := w.lastClose
	if w.openLinks > 0 {
		lastClose = now
	}
	missing, extended := false, false
	for typ, slot := range s.state.Slots {
		if s.isHeld(slot, now) && !w.servedTypes[typ] && !s.muted[typ] {
			missing = true
			if slot.Misses < t.ExtendedWindows {
				extended = true
			}
		}
	}
	end := func(burst, tail time.Duration) time.Time {
		a, b := w.start.Add(burst), lastClose.Add(tail)
		if b.After(a) {
			return b
		}
		return a
	}
	switch {
	case !w.anyLink && missing:
		return w.start.Add(t.EmptyBurst)
	case !w.anyLink:
		return w.start.Add(t.ServedBurst)
	case !missing:
		return end(t.ServedBurst, t.ServedTailAfterClose)
	case extended:
		return end(t.ExtendedBurst, t.ExtendedTailAfterClose)
	default:
		return end(t.LateBurst, t.ServedTailAfterClose)
	}
}

func (s *Sensor) callsByTheMinute(now time.Time) bool {
	nobody := s.typesInUse(now) == 0
	for t, slot := range s.state.Slots {
		if s.win.servedTypes[t] || s.isHeld(slot, now) {
			continue
		}
		if nobody || now.Sub(slot.LastSeen) < s.Timing.SlotHold+s.Timing.MinuteCallsFor {
			return true
		}
	}
	return false
}

// AdvertInterval is the spacing between adverts the sensor uses now.
func (s *Sensor) AdvertInterval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Slots[DisplayPhone] == nil {
		return s.Timing.UnpairedInterval
	}
	return s.Timing.AdvertisingInterval
}

// TypesInUse is the advertisement's byte of display types that collected a reading in the
// last 15 min. It says nothing about their keys or Bluetooth bonds, which outlast it.
func (s *Sensor) TypesInUse() byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typesInUse(time.Now())
}

func (s *Sensor) typesInUse(now time.Time) byte {
	var b byte
	for t, slot := range s.state.Slots {
		if t >= 1 && t <= 8 && s.isHeld(slot, now) {
			b |= 1 << (t - 1)
		}
	}
	return b
}

// LinkAnswer is how the sensor's controller takes a connect request.
type LinkAnswer int

const (
	LinkAccepted LinkAnswer = iota
	// The connect request is never answered: the central polls the first
	// connection events, gets nothing and gives up in its controller. The host
	// never sees a link. A real G7 does this at a minute call to a display
	// that already collected the reading.
	LinkUnanswered
	// The sensor answers the connect request and the link fails before it is
	// established. A real G7 does this to a display that already collected the
	// reading. watchOS counts each one against the sensor: at five in about
	// 5.8 h it connects only above -70 dBm until Bluetooth is toggled.
	LinkFailedToEstablish
)

func (a LinkAnswer) String() string {
	return [...]string{"accepted", "unanswered", "failed to establish"}[a]
}

// LinkOpened decides how the controller takes a new connect request.
func (s *Sensor) LinkOpened(addr string, now time.Time, mode AdvertMode) LinkAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.linksOpened++
	if s.win == nil || s.stopped {
		return LinkUnanswered
	}
	if s.win.servedAddrs[addr] {
		if s.minuteCall(now) {
			log.Printf("%s: already served reading %d; not answering at a minute call", addr, s.win.index)
			return LinkUnanswered
		}
		log.Printf("%s: already served reading %d; the link fails to establish", addr, s.win.index)
		return LinkFailedToEstablish
	}
	s.win.anyLink = true
	s.win.openLinks++
	return LinkAccepted
}

func (s *Sensor) LinkClosed(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.win == nil {
		return
	}
	if s.win.openLinks > 0 {
		s.win.openLinks--
	}
	s.win.lastClose = now
}

// ObserverDisplay picks the display a client that does not authenticate rides, when its link
// cannot say: the phone's, unless the phone's display already collected this window's reading
// from another address, then the watch's. So a phone and a watch that both only observe (each
// riding its own Dexcom app) both get the reading, as with a real sensor. Not the watch's when
// a client of ours authenticated as the watch holds its key: that watch is not riding a Dexcom
// app, so a second observer is the phone again (its address changed), and the phone's reading
// must not be booked to the watch.
func (s *Sensor) ObserverDisplay(addr string) byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.addrTypes[addr]; ok && s.win != nil && s.win.servedAddrs[addr] {
		return t
	}
	watchKey := s.state.Slots[DisplayWatch] != nil && s.state.Slots[DisplayWatch].Key != nil
	if s.win != nil && s.win.servedTypes[DisplayPhone] && !s.win.servedTypes[DisplayWatch] && !watchKey {
		return DisplayWatch
	}
	return DisplayPhone
}

// AppSession records the simulated Dexcom app's session for a display: the app paired with the
// sensor, so it holds that display's slot, and the sensor settles into its grid instead of
// advertising as never paired. Its key is the app's, not a client's: a client of ours that
// authenticates as that display finds no key it knows and pairs with the code.
func (s *Sensor) AppSession(displayType byte, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Slots[displayType] == nil {
		s.state.Slots[displayType] = &Slot{}
		s.save()
	} else if s.state.Slots[displayType].Unbonded {
		s.state.Slots[displayType].Unbonded = false
		s.save()
	}
}

// AdmitDisplay is the check at the client's challenge, once its display type
// is known.
func (s *Sensor) AdmitDisplay(addr string, displayType byte, now time.Time, mode AdvertMode) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.muted[displayType] {
		log.Printf("%s: display type %d is muted; dropping", addr, displayType)
		return false
	}
	s.addrTypes[addr] = displayType
	if s.win != nil && s.win.servedTypes[displayType] {
		log.Printf("%s: display type %d already collected reading %d; dropping", addr, displayType, s.win.index)
		return false
	}
	return true
}

func (s *Sensor) SlotKey(displayType byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slot := s.state.Slots[displayType]; slot != nil {
		return slot.Key
	}
	return nil
}

type AuthVerdict struct{ Status, Detail byte }

var (
	verdictBonded         = AuthVerdict{0x01, 0x01}
	verdictNotBonded      = AuthVerdict{0x01, 0x02} // authenticated, no Bluetooth bond
	verdictMismatch       = AuthVerdict{0x02, 0x01}
	verdictTypeRestricted = AuthVerdict{0x02, 0x02}
	verdictNoAppKey       = AuthVerdict{0x02, 0x03}
)

// Authenticated records a client that proved its key. newKey is set when
// the key came out of a J-PAKE exchange on this link.
func (s *Sensor) Authenticated(addr string, displayType byte, newKey []byte, now time.Time) AuthVerdict {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot := s.state.Slots[displayType]
	if newKey != nil {
		// A completed key exchange means the client has the pairing code and
		// physical possession, so it takes the slot, replacing any earlier
		// key for this display type. A new key has no bond yet: a real G7
		// answers 05 01 02 and the display's system pairs at the bond request.
		fresh := &Slot{Key: newKey, Unbonded: true}
		if slot != nil {
			fresh.LastSeen, fresh.Misses = slot.LastSeen, slot.Misses
		}
		s.state.Slots[displayType] = fresh
		s.rejections = 0
		s.save()
		return verdictNotBonded
	}
	if slot == nil {
		return s.reject(verdictNoAppKey, now)
	}
	s.rejections = 0
	if slot.Unbonded {
		return verdictNotBonded
	}
	return verdictBonded
}

func (s *Sensor) Rejected(v AuthVerdict) AuthVerdict {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reject(v, time.Now())
}

func (s *Sensor) reject(v AuthVerdict, now time.Time) AuthVerdict {
	s.rejections++
	if s.rejections >= s.Timing.RejectionsToLock {
		s.lockedUntil = now.Add(s.Timing.RejectionLockout)
		s.rejections = 0
		log.Printf("%d rejections in a row: not accepting connections until %s", s.Timing.RejectionsToLock, s.lockedUntil.Format("15:04:05"))
	}
	return v
}

// Served marks a client as having collected the current reading.
func (s *Sensor) Served(addr string, displayType byte, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.win == nil {
		return
	}
	s.win.servedAddrs[addr] = true
	s.win.servedTypes[displayType] = true
	if slot := s.state.Slots[displayType]; slot != nil {
		slot.LastSeen = s.readingTime(s.win.index)
		slot.Misses = 0
	}
}

// Window is the reading the sensor is advertising now, or -1 between windows.
func (s *Sensor) Window() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.win == nil {
		return -1
	}
	return s.win.index
}

func (s *Sensor) Latest() (*Reading, uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.fillReadings(now)
	return s.state.latest(), s.sensorTime(now)
}

func (s *Sensor) Backfill(start, end uint32) []*Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*Reading
	for _, r := range s.state.Readings {
		if r.Time >= start && r.Time <= end {
			out = append(out, r)
		}
	}
	return out
}

func (s *Sensor) Calibrate(glucose uint16, at uint32, displayType byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Calibration = &Calibration{Glucose: glucose, SensorTime: at, DisplayType: displayType}
	s.glucose.Calibrate(glucose, at)
	s.save()
}

func (s *Sensor) CalibrationBounds() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return CalibrationBoundsMessage(s.state.Calibration, 1)
}

func (s *Sensor) ExtendedVersion() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ExtendedVersionMessage(s.state)
}

func (s *Sensor) Model() string {
	if _, ok := Models[s.state.Model]; ok {
		return s.state.Model
	}
	return "g7"
}

// Status is the snapshot served by the HTTP API.
func (s *Sensor) Status() map[string]interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	slots := map[string]interface{}{}
	for t, slot := range s.state.Slots {
		slots[fmt.Sprint(t)] = map[string]interface{}{
			"lastSeen": slot.LastSeen, "held": s.isHeld(slot, now), "misses": slot.Misses,
			"bonded": !slot.Unbonded,
		}
	}
	out := map[string]interface{}{
		"name": s.Name(), "serial": s.state.Serial, "code": s.state.Code,
		"model": s.Model(), "days": s.state.Days,
		"lifetimeHours": s.state.Lifetime().Hours(), "warmupMinutes": s.state.Warmup.Minutes(),
		"activation": s.state.Activation, "slots": slots, "muted": s.mutedTypes(),
		"glucoseMode": s.glucose.Describe(), "stopped": s.stopped,
		"bondMode": s.bondMode.String(), "bondPending": s.pendingBonds(now),
		"dexcomApp": DexcomApp.Load(),
		"bond": map[string]interface{}{
			"bonded": s.bonded(), "devices": len(s.state.Bonds), "controlRefusals": s.controlRefusals,
			"pairingRefusals": s.pairingRefusals, "linksOpened": s.linksOpened,
		},
	}
	if r := s.state.latest(); r != nil {
		out["latest"] = r
	}
	if s.win != nil {
		var served []byte
		for t := range s.win.servedTypes {
			served = append(served, t)
		}
		out["window"] = map[string]interface{}{"index": s.win.index, "start": s.win.start, "servedTypes": served, "openLinks": s.win.openLinks}
	}
	if now.Before(s.lockedUntil) {
		out["lockedUntil"] = s.lockedUntil
	}
	return out
}

func (s *Sensor) SetGlucoseMode(m GlucoseMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.glucose.SetMode(m)
	s.state.Glucose = m
	s.save()
}

// SetMuted refuses (or again admits) one display type, so it misses readings while the others
// collect them: the sensor stops advertising once the phone has its reading, and never extends a
// window for a muted display. Lasts until the emulator restarts.
func (s *Sensor) SetMuted(displayType byte, muted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if muted {
		s.muted[displayType] = true
	} else {
		delete(s.muted, displayType)
	}
}

func (s *Sensor) mutedTypes() []int {
	out := []int{}
	for t := range s.muted {
		out = append(out, int(t))
	}
	sort.Ints(out)
	return out
}

// SetStopped takes the sensor off the air (or puts it back): no advertising and no new links,
// and the transports drop the open ones, so no display hears it, as if it were out of range of
// everything. Readings go on being made, so a display gets backfill once it is back. Lasts until
// started again or the emulator restarts.
func (s *Sensor) SetStopped(stopped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = stopped
}

func (s *Sensor) Stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// Bonded reports whether a display has bonded. A real G7 bonds with the
// phone that pairs it, and refuses control notifications on links from an
// unbonded phone. Phones rotate their addresses, so the bond is modelled
// for the sensor as a whole, as if one phone were in range. A key whose
// display has not bonded yet (05 01 02) is no bond.
func (s *Sensor) Bonded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bonded()
}

func (s *Sensor) bonded() bool {
	for _, slot := range s.state.Slots {
		if !slot.Unbonded {
			return true
		}
	}
	return false
}

// NoteControlRefused and NotePairingRefused count what an unbonded phone
// ran into, for a test harness reading /status.
func (s *Sensor) NoteControlRefused() {
	s.mu.Lock()
	s.controlRefusals++
	s.mu.Unlock()
}

func (s *Sensor) NotePairingRefused() {
	s.mu.Lock()
	s.pairingRefusals++
	s.mu.Unlock()
}

// ForgetSlots drops every display's key, as a sensor replaced in place would.
func (s *Sensor) ForgetSlots() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Slots = map[byte]*Slot{}
	s.state.Bonds = nil
	s.save()
}

// Retire stops the sensor writing its state file, so a replacement can be
// saved there without being overwritten.
func (s *Sensor) Retire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = ""
}

func (s *Sensor) save() {
	if s.path == "" {
		return
	}
	if err := s.state.Save(s.path); err != nil {
		log.Printf("saving state: %v", err)
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
