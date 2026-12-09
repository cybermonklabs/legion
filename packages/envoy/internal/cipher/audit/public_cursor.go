package audit

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"time"
)

// PublicPartBytes is the maximum decoded payload of a public event part, not a
// fixed cut size. A continuation is a read position, not proof of delivery.
const PublicPartBytes int64 = 2 << 20

const publicCursorBytes = 152

// PublicCursorError identifies an invalid private cursor or source position.
// It deliberately contains no supplied text or source payload.
type PublicCursorError struct{}

func (*PublicCursorError) Error() string { return "audit: invalid public cursor position" }

var ErrPublicCursorInvalid = &PublicCursorError{}

// PublicVersionError distinguishes an unsupported public recipe from bad cursor
// grammar. It is an internal outcome, not a wire error code.
type PublicVersionError struct{ Version uint32 }

func (*PublicVersionError) Error() string { return "audit: unsupported public event version" }

// PublicPosition describes the last output-producing structural site. Ordinal
// counts native descriptors and pieces. ScalarOffset is decoded source progress
// for ordinary scalars, the offset in the argument's encoded output for a
// command argument (projectionScalar.argument), and zero for static syntax.
// OutputOffset counts encoded event bytes, including partial escapes and
// redaction markers. None of these fields is parser state.
type PublicPosition struct {
	Segment      ProjectionSegment
	Ordinal      int64
	ScalarOffset int64
	OutputOffset int64
}

// PublicResume names an unfinished immutable event and the next part's position.
// NextPart permits variable nonempty cuts of at most PublicPartBytes bytes.
type PublicResume struct {
	Identity   ProjectionIdentity
	NextPart   int64
	ByteOffset int64
	Position   PublicPosition
}

// Validate checks coordinate arithmetic alone. Only replay of the selected
// source can establish that this position exists and is unfinished.
func (r PublicResume) Validate() error {
	p := r.Position
	if !publicCursorIdentity(r.Identity) || r.NextPart <= 0 || r.ByteOffset <= 0 || r.ByteOffset == math.MaxInt64 ||
		r.NextPart > r.ByteOffset || (r.ByteOffset-1)/PublicPartBytes >= r.NextPart ||
		p.OutputOffset != r.ByteOffset || p.Ordinal < 0 || p.ScalarOffset < 0 ||
		p.Segment < SegmentKind || p.Segment >= projectionSegmentCount {
		return ErrPublicCursorInvalid
	}
	return nil
}

// PublicCursor is broker-private storage position data for bounded-v1 in (at,
// id) order. The binary record binds that mode/order and the exact request period
// separately from PostgreSQL's whole-microsecond parameter conversion. Optional
// identities are coordinates, never caller-supplied completion flags.
type PublicCursor struct {
	Since, Until  time.Time
	PublicVersion uint32
	After         *ProjectionIdentity
	Unfinished    *PublicResume
}

// Validate binds a cursor to the accepted request instants, including fractions
// smaller than a microsecond. Stored-row membership uses pgx's truncated bounds.
func (c PublicCursor) Validate(since, until time.Time) error {
	if !cursorInstant(c.Since) || !cursorInstant(c.Until) || !c.Since.Before(c.Until) ||
		!c.Since.Equal(since) || !c.Until.Equal(until) {
		return ErrPublicCursorInvalid
	}
	lower, upper := c.Since.Truncate(time.Microsecond), c.Until.Truncate(time.Microsecond)
	member := func(id ProjectionIdentity) bool {
		return publicCursorIdentity(id) && !id.At.Before(lower) && id.At.Before(upper)
	}
	if c.After != nil && !member(*c.After) {
		return ErrPublicCursorInvalid
	}
	if r := c.Unfinished; r != nil {
		if r.Validate() != nil || !member(r.Identity) || c.After != nil &&
			!(r.Identity.At.After(c.After.At) || r.Identity.At.Equal(c.After.At) && r.Identity.AuditID > c.After.AuditID) {
			return ErrPublicCursorInvalid
		}
	}
	if c.PublicVersion != PublicEventVersion1 {
		return &PublicVersionError{Version: c.PublicVersion}
	}
	return nil
}

func cursorInstant(t time.Time) bool { return t.UTC().Year() >= 0 && t.UTC().Year() <= 9999 }

func publicCursorIdentity(id ProjectionIdentity) bool {
	return id.SourceGeneration != [16]byte{} && id.AuditID > 0 && publicInstant(id.At)
}

// EncodePublicCursor writes one fixed-width, big-endian binary record. Reserved
// bytes and absent slots are zero, giving each position exactly one spelling.
func EncodePublicCursor(c PublicCursor) (string, error) {
	if err := c.Validate(c.Since, c.Until); err != nil {
		return "", err
	}
	var b [publicCursorBytes]byte
	b[0], b[1], b[2] = 1, 1, 1 // format 1, bounded-v1, (at,id)
	binary.BigEndian.PutUint32(b[4:8], c.PublicVersion)
	putCursorTime(b[8:20], c.Since)
	putCursorTime(b[20:32], c.Until)
	if c.After != nil {
		b[3] |= 1
		putCursorIdentity(b[32:68], *c.After)
	}
	if r := c.Unfinished; r != nil {
		b[3] |= 2
		putCursorIdentity(b[68:104], r.Identity)
		binary.BigEndian.PutUint64(b[104:112], uint64(r.NextPart))
		binary.BigEndian.PutUint64(b[112:120], uint64(r.ByteOffset))
		b[120] = byte(r.Position.Segment)
		binary.BigEndian.PutUint64(b[128:136], uint64(r.Position.Ordinal))
		binary.BigEndian.PutUint64(b[136:144], uint64(r.Position.ScalarOffset))
		binary.BigEndian.PutUint64(b[144:152], uint64(r.Position.OutputOffset))
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// DecodePublicCursor checks exact encoded and decoded lengths as well as Strict
// base64url spare bits. Go's decoder ignores newlines even in Strict mode; the
// two length checks reject those too. No decoded counter controls allocation.
func DecodePublicCursor(text string, since, until time.Time) (PublicCursor, error) {
	invalid := func() (PublicCursor, error) { return PublicCursor{}, ErrPublicCursorInvalid }
	if len(text) != base64.RawURLEncoding.EncodedLen(publicCursorBytes) {
		return invalid()
	}
	var b [publicCursorBytes]byte
	n, err := base64.RawURLEncoding.Strict().Decode(b[:], []byte(text))
	if err != nil || n != len(b) || b[0] != 1 || b[1] != 1 || b[2] != 1 || b[3]&^byte(3) != 0 ||
		!cursorZeros(b[121:128]) || b[3]&1 == 0 && !cursorZeros(b[32:68]) ||
		b[3]&2 == 0 && !cursorZeros(b[68:152]) {
		return invalid()
	}
	c := PublicCursor{PublicVersion: binary.BigEndian.Uint32(b[4:8])}
	var ok bool
	if c.Since, ok = readCursorTime(b[8:20]); !ok {
		return invalid()
	}
	if c.Until, ok = readCursorTime(b[20:32]); !ok {
		return invalid()
	}
	if b[3]&1 != 0 {
		id, ok := readCursorIdentity(b[32:68])
		if !ok {
			return invalid()
		}
		c.After = &id
	}
	if b[3]&2 != 0 {
		id, ok := readCursorIdentity(b[68:104])
		if !ok {
			return invalid()
		}
		c.Unfinished = &PublicResume{Identity: id,
			NextPart: int64(binary.BigEndian.Uint64(b[104:112])), ByteOffset: int64(binary.BigEndian.Uint64(b[112:120])),
			Position: PublicPosition{Segment: ProjectionSegment(b[120]), Ordinal: int64(binary.BigEndian.Uint64(b[128:136])),
				ScalarOffset: int64(binary.BigEndian.Uint64(b[136:144])), OutputOffset: int64(binary.BigEndian.Uint64(b[144:152]))}}
	}
	if err := c.Validate(since, until); err != nil {
		return PublicCursor{}, err
	}
	return c, nil
}

func cursorZeros(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func putCursorTime(dst []byte, t time.Time) {
	binary.BigEndian.PutUint64(dst[:8], uint64(t.Unix()))
	binary.BigEndian.PutUint32(dst[8:12], uint32(t.Nanosecond()))
}

func readCursorTime(b []byte) (time.Time, bool) {
	seconds, nanos := int64(binary.BigEndian.Uint64(b[:8])), binary.BigEndian.Uint32(b[8:12])
	// Bound seconds before time.Unix can normalize or overflow an extreme value.
	if seconds < -62_167_219_200 || seconds > 253_402_300_799 || nanos >= 1_000_000_000 {
		return time.Time{}, false
	}
	return time.Unix(seconds, int64(nanos)).UTC(), true
}

func putCursorIdentity(dst []byte, id ProjectionIdentity) {
	copy(dst[:16], id.SourceGeneration[:])
	putCursorTime(dst[16:28], id.At)
	binary.BigEndian.PutUint64(dst[28:36], uint64(id.AuditID))
}

func readCursorIdentity(b []byte) (ProjectionIdentity, bool) {
	id := ProjectionIdentity{SourceGeneration: [16]byte(b[:16]), AuditID: int64(binary.BigEndian.Uint64(b[28:36]))}
	var ok bool
	id.At, ok = readCursorTime(b[16:28])
	return id, ok && publicCursorIdentity(id)
}

// PublicPosition reports output coordinates only. It neither exports the private
// continuation nor accepts one, and it refuses archive recipes even though their
// numeric version is also 1. The store validates this value by replay, never by a
// setter. Finality is deliberately not part of the value.
func (p *Projection) PublicPosition() (PublicPosition, error) {
	if p.failed != nil {
		return PublicPosition{}, p.failed
	}
	if p.state.recipe != recipePublicEvent1 || p.state.public == nil {
		return PublicPosition{}, errors.New("audit: output position requires the public event recipe")
	}
	position := p.state.public.position
	position.OutputOffset = p.state.outputOffset
	return position, nil
}
