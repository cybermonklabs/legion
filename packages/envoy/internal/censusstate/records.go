package censusstate

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// The bucket's two keys. FrontierKey holds the census's committed record, written whole: it is
// smaller than one NATS message by its bound (MaxAwaited). FloorKey holds the floor counting's
// checkpoint through internal/kvchunk, a record whole under the key while it fits one message and
// a manifest naming its chunks once it does not. The version of FloorKey's layout is in its name;
// each record carries the version of its format too (frontierVersion, floorVersion).
const (
	FrontierKey = "census/frontier"
	FloorKey    = "floor-v1"
)

// MaxAwaited is the most awaited sequences a census record holds: the census durable's
// MaxAckPending, the most messages an earlier holder can have been delivered and not committed. A
// record with more is no record of this format, so a commit that would write one is refused before
// anything is sent, and one read from the bucket is ErrMalformed.
const MaxAwaited = 256

// The format versions this build writes and reads. A record of a later version is
// ErrUnsupportedVersion, and of none or an earlier one ErrMalformed: neither is ever read as a zero
// record or as no record.
const (
	frontierVersion = 1
	floorVersion    = 1
)

var (
	// ErrUnsupportedVersion is a record of a format version this build does not read, which a
	// later build wrote. Its reader stops: it serves nothing of it, and refuses to write over it
	// (Store.CommitFrontier, Store.StartBaseline, Store.CommitFloor), since a write of this format
	// would drop what the later one holds.
	ErrUnsupportedVersion = errors.New("censusstate: the record is of a format version this build does not read")
	// ErrMalformed is a value under a record's key that is no record of this build's format for
	// that key: one that does not parse, a field it does not name or a value out of its bounds,
	// another key's record, or a chunked checkpoint whose chunks do not join (kvchunk.ErrDamaged).
	// It is never read as zero. A writer may replace it, at the revision the read answered, and
	// the replacement deletes none of the chunks it names: nothing proves they are its own.
	ErrMalformed = errors.New("censusstate: the value under the key is no record of its format")
	// ErrUnresolved is a write whose answer was lost: it was sent, and the read of the key from the
	// bucket's leader that would say whether it landed did not answer. The candidate the commit
	// answers is what a later Store.ResolveFrontier or Store.ResolveFloor reads the key for.
	ErrUnresolved = errors.New("censusstate: a write was sent and whether it landed is not known")
	// ErrNotOpen is a read or a write of a store whose bucket is not open: its NATS user's grant
	// has not let it open the bucket yet, or it has not been opened (Store.Open).
	ErrNotOpen = errors.New("censusstate: the census bucket is not open")
	// ErrInvalid is a commit whose record this format cannot hold, or that moves back a total or a
	// frontier an ordinary commit only moves forward. Nothing is sent.
	ErrInvalid = errors.New("censusstate: the record is not one this format holds")
)

// Frontier is the census's committed record (FrontierKey): the notification stream's identity
// (bus.StreamIDMetadataKey), the baseline the count starts from - its stream sequence and the
// writer's UTC wall-clock time when it wrote the baseline - the frontier F, at or below which every
// stream sequence is classified, the awaited sequences an earlier holder was delivered and did not
// commit, the committed uncounted total U, and the nonce of the commit that wrote it. A Frontier
// the store hands out shares its Awaited with the store's copy, so it is read and never changed.
type Frontier struct {
	Stream            string
	BaselineSequence  uint64
	BaselineWrittenAt time.Time
	Frontier          uint64
	Awaited           []uint64
	Uncounted         uint64
	Nonce             string
}

// frontierRecord is FrontierKey's value: a JSON object whose first member is the version, so it
// never opens as a kvchunk manifest does, and which names its key, so a copy of it under another
// key is no record of that key.
type frontierRecord struct {
	Version           int       `json:"version"`
	Key               string    `json:"key"`
	Stream            string    `json:"stream"`
	Nonce             string    `json:"nonce"`
	BaselineSequence  uint64    `json:"baseline_sequence"`
	BaselineWrittenAt time.Time `json:"baseline_written_at"`
	Frontier          uint64    `json:"frontier"`
	Awaited           []uint64  `json:"awaited"`
	Uncounted         uint64    `json:"uncounted"`
}

// check reports why f is no record this format holds: a stream with no identity, a baseline with
// no write time, a baseline past F + 1 (F starts at max(baseline, 1) - 1 or at the baseline
// itself, and only grows), more awaited sequences than MaxAwaited, or awaited sequences that are
// not each above 0 and at or below F, in ascending order, each once.
func (f Frontier) check() error {
	switch {
	case f.Stream == "":
		return errors.New("the record names no stream")
	case f.BaselineWrittenAt.IsZero():
		return errors.New("the record's baseline has no write time")
	case f.BaselineSequence > f.Frontier && f.BaselineSequence-f.Frontier > 1:
		return fmt.Errorf("the baseline sequence %d is past the frontier %d + 1", f.BaselineSequence, f.Frontier)
	case len(f.Awaited) > MaxAwaited:
		return fmt.Errorf("the record awaits %d sequences, more than %d", len(f.Awaited), MaxAwaited)
	}
	for i, sequence := range f.Awaited {
		if sequence == 0 || sequence > f.Frontier || (i > 0 && sequence <= f.Awaited[i-1]) {
			return fmt.Errorf("the awaited sequences %v are not each in [1, %d], ascending, each once", f.Awaited, f.Frontier)
		}
	}
	return nil
}

// encodeFrontier is f as FrontierKey stores it, its write time in UTC.
func encodeFrontier(f Frontier) ([]byte, error) {
	awaited := f.Awaited
	if awaited == nil {
		awaited = []uint64{}
	}
	return json.Marshal(frontierRecord{
		Version: frontierVersion, Key: FrontierKey, Stream: f.Stream, Nonce: f.Nonce,
		BaselineSequence: f.BaselineSequence, BaselineWrittenAt: f.BaselineWrittenAt.UTC(),
		Frontier: f.Frontier, Awaited: awaited, Uncounted: f.Uncounted,
	})
}

// decodeFrontier is the record value holds under FrontierKey, or why it is none:
// ErrUnsupportedVersion for a later format, ErrMalformed for anything else that is not this
// format's record of this key.
func decodeFrontier(value []byte) (Frontier, error) {
	var record frontierRecord
	if err := decodeVersioned(value, frontierVersion, &record); err != nil {
		return Frontier{}, fmt.Errorf("%s: %w", FrontierKey, err)
	}
	if record.Key != FrontierKey {
		return Frontier{}, fmt.Errorf("%s: %w: the record names the key %q", FrontierKey, ErrMalformed, record.Key)
	}
	f := Frontier{
		Stream: record.Stream, BaselineSequence: record.BaselineSequence, BaselineWrittenAt: record.BaselineWrittenAt.UTC(),
		Frontier: record.Frontier, Awaited: record.Awaited, Uncounted: record.Uncounted, Nonce: record.Nonce,
	}
	if !validNonce(f.Nonce) {
		return Frontier{}, fmt.Errorf("%s: %w: the record's nonce %q is none a commit makes", FrontierKey, ErrMalformed, f.Nonce)
	}
	if err := f.check(); err != nil {
		return Frontier{}, fmt.Errorf("%s: %w: %w", FrontierKey, ErrMalformed, err)
	}
	return f, nil
}

// Floor is the floor counting's committed checkpoint (FloorKey): the notification stream's
// identity, the owner token of the census holder that wrote it, the nonce of the commit that wrote
// it, and State, the floor counting's own record, which it encodes and decodes itself and the
// store carries as one JSON value, exactly as it was written. A Floor the store hands out shares
// State with the store's copy, so it is read and never changed.
type Floor struct {
	Stream string
	Owner  string
	Nonce  string
	State  json.RawMessage
}

// floorRecord is FloorKey's record, the bytes kvchunk lays out: a JSON object whose first member
// is the version and which names its key.
type floorRecord struct {
	Version int             `json:"version"`
	Key     string          `json:"key"`
	Stream  string          `json:"stream"`
	Owner   string          `json:"owner"`
	Nonce   string          `json:"nonce"`
	State   json.RawMessage `json:"state"`
}

// check reports why f is no checkpoint this format holds: no stream identity, no owner, or a State
// that is no JSON value or is null.
func (f Floor) check() error {
	switch {
	case f.Stream == "":
		return errors.New("the checkpoint names no stream")
	case f.Owner == "":
		return errors.New("the checkpoint names no owner")
	case !json.Valid(f.State) || bytes.Equal(bytes.TrimSpace(f.State), []byte("null")):
		return errors.New("the checkpoint's state is no JSON value")
	}
	return nil
}

// encodeFloor is f as FloorKey's record holds it.
func encodeFloor(f Floor) ([]byte, error) {
	return json.Marshal(floorRecord{Version: floorVersion, Key: FloorKey, Stream: f.Stream, Owner: f.Owner, Nonce: f.Nonce, State: f.State})
}

// decodeFloor is the checkpoint record holds, the record joined or read whole under FloorKey, or
// why it is none, as decodeFrontier says.
func decodeFloor(record []byte) (Floor, error) {
	var stored floorRecord
	if err := decodeVersioned(record, floorVersion, &stored); err != nil {
		return Floor{}, fmt.Errorf("%s: %w", FloorKey, err)
	}
	if stored.Key != FloorKey {
		return Floor{}, fmt.Errorf("%s: %w: the checkpoint names the key %q", FloorKey, ErrMalformed, stored.Key)
	}
	f := Floor{Stream: stored.Stream, Owner: stored.Owner, Nonce: stored.Nonce, State: stored.State}
	if !validNonce(f.Nonce) {
		return Floor{}, fmt.Errorf("%s: %w: the checkpoint's nonce %q is none a commit makes", FloorKey, ErrMalformed, f.Nonce)
	}
	if err := f.check(); err != nil {
		return Floor{}, fmt.Errorf("%s: %w: %w", FloorKey, ErrMalformed, err)
	}
	return f, nil
}

// decodeVersioned decodes value into record, a format of version want: its version first, read
// alone, so a later format with members this build does not know is ErrUnsupportedVersion and
// never a parse error; then the whole value, which may hold no member record does not name and
// nothing after its one object. A value that does not parse, or names no version, or one below 1,
// is ErrMalformed.
func decodeVersioned(value []byte, want int, record any) error {
	var head struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(value, &head); err != nil || head.Version == nil || *head.Version < 1 {
		return fmt.Errorf("%w: the value names no format version", ErrMalformed)
	}
	if *head.Version != want {
		return fmt.Errorf("%w: version %d, and this build reads %d", ErrUnsupportedVersion, *head.Version, want)
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(record); err != nil {
		return fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: the value holds more than one JSON object", ErrMalformed)
	}
	return nil
}

// nonceLength is the length of a commit's nonce, crypto/rand.Text's 26 characters of RFC 4648
// base32 (A to Z and 2 to 7): 130 bits, so no two commits draw the same one.
const nonceLength = 26

// newNonce is a fresh commit nonce.
func newNonce() string { return rand.Text() }

// validNonce reports whether nonce is one newNonce makes.
func validNonce(nonce string) bool {
	return len(nonce) == nonceLength && !slices.ContainsFunc([]byte(nonce), func(c byte) bool {
		return (c < 'A' || c > 'Z') && (c < '2' || c > '7')
	})
}
