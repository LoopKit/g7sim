# Where the emulator differs from a real G7

A gap is a difference between the emulator and a real sensor as far as it is known. Each entry says what a real
G7 does, what the emulator does, and how it is known. The real sensor's behaviour comes from Bluetooth packet logs
(an nRF sniffer, and the packet logs in iPhone and Apple Watch diagnostics) taken alongside G7SensorKit and the
Dexcom app; where something is inferred rather than seen, the entry says so.

## Gaps

### 1. The bond at level *request* is not a real pairing

- **Real G7:** after `07 00` it sends a Bluetooth Security Request (`0B 09`: bond, LE Secure Connections, no
  protection against a man in the middle). The display's system refuses it (Pairing Failed `05 08` within a
  millisecond when the app is not in front), or answers with a Pairing Request, on whose Pairing Response the
  system shows its Pair alert. After Pair the two run LE Secure Connections pairing; the link is encrypted, identity
  keys are exchanged, the sensor sends `08 01` about 0.1 s later, and later connections are encrypted within
  milliseconds of connecting.
- **Emulator (`-bond request`, Bluetooth adapter only):** sends the same Security Request and Pairing Response, so
  the device shows its own alert. On Pair it cannot pair: it declines the rest with Pairing Failed (reason 0x05,
  pairing not supported), then sends `08 01` and serves. The pairing ends as failed on the device, the link is never
  encrypted, and the sensor never appears in the device's Bluetooth settings. A watch was seen to keep the link and
  read glucose and backfill after the declined pairing. Over the Simulator's socket there is no security channel, and
  *request* behaves as *ask*.
- **At `-bond pair` this gap is closed** (Bluetooth adapter only): the pairing is real, the link is encrypted and the
  sensor appears in the device's Bluetooth settings. Checked with an iPhone 11 Pro on iOS 27.3.1: Pair alert, bond,
  encrypted reconnects after the phone changed its address, and a new bond after the sensor lost its own. Not yet
  checked with an Apple Watch.

### 2. When a never-bonded key is thrown away

- **Real G7:** a key whose display never bonded is not thrown away at once. In one set of runs the same key was
  accepted again (`05 01 02`, then a new bond request) from under a minute to about three minutes later; in others
  it was refused about four and fifteen minutes after a failed bond, and the display had to run the key exchange
  again. A lapse after a few minutes without a connection fits both; the rule is not settled.
- **Emulator:** an unbonded key never lapses; it gets `05 01 02` at every connection until the display bonds.

### 3. A missed disconnect can stop advertising

- **Real G7:** keeps its advertising schedule whatever a display does.
- **Emulator:** on the Pi it was once seen to miss a display's disconnect and never advertise again, locking every
  display out until it restarted. Not reproduced since; the cause is not known.

### 4. Only G7SensorKit's handshake is answered

- **Real G7:** pairs with the Dexcom app.
- **Emulator:** answers only the messages G7SensorKit sends, so the Dexcom app connects, reads the certificates and
  never finishes ("Searching for sensor").

### 5. No acknowledgement of the key-exchange rounds

- **Real G7:** acknowledges each J-PAKE round with `0A 00 0N`.
- **Emulator:** sends none, because their order against the round payloads is not established. G7SensorKit ignores
  them; another client might not.

### 6. No limit on displays, and a newcomer of the same type replaces the earlier key

- **Real G7:** three display channels; a second display of a type already in use is refused (`05 02 02`, per
  G7SensorKit's comments).
- **Emulator:** one key per display type, with no limit on types; a newcomer of the same type silently replaces the
  earlier key. `verdictTypeRestricted` is defined and never sent.

### 7. Step timeouts are much longer

- **Real G7:** drops the link after about 4 s without a reply during the handshake.
- **Emulator:** waits 65 s at every handshake step (`handshakeTimeout`, to outlast the client's own 60 s pairing
  deadline) and 6 s of quiet in a session.

## Suspected (not yet shown to differ from a real G7)

- With no display in use, the emulator's minute calls never stop. A real G7 was heard making them for at least
  some hours after its phone was last heard, but with gaps in the recording, so an end is not ruled out.
- A display counts as in use from the reading it collects. On a real G7 a bonded authentication may be enough:
  the two come about 0.25 s apart, too close to tell from the adverts.
- A phone's pairing scan once missed about half of a series of new emulated sensors, though the emulator advertised
  the whole time. The cause is not known; it may be the emulator's advertising.
- On the Pi, "advertising full: HCI command 0x200a return 0x0C" is logged when the set of display types in use
  changes. What a client sees as a result is not known.
