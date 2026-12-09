package audit

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func cursorFixture() PublicCursor {
	id := publicIdentity(123456 * time.Microsecond)
	r := &PublicResume{Identity: id, NextPart: 2, ByteOffset: 31,
		Position: PublicPosition{Segment: SegmentFacts, Ordinal: 17, ScalarOffset: 9, OutputOffset: 31}}
	after := id
	after.AuditID--
	return PublicCursor{Since: id.At.Add(-time.Second + 123*time.Nanosecond), Until: id.At.Add(time.Second + 456*time.Nanosecond),
		PublicVersion: PublicEventVersion1, After: &after, Unfinished: r}
}

func TestPublicCursorBinaryRoundTripsExactPeriods(t *testing.T) {
	t.Parallel()
	for _, at := range []time.Time{
		time.Date(0, 1, 2, 0, 0, 0, 0, time.UTC), time.Unix(-2, 123456000),
		publicIdentity(0).At, time.Date(9999, 12, 30, 0, 0, 0, 0, time.UTC),
	} {
		for _, flags := range []int{0, 1, 2, 3} {
			c := cursorFixture()
			c.Since, c.Until = at.Add(-time.Second+123*time.Nanosecond), at.Add(time.Second+456*time.Nanosecond)
			c.After.At, c.Unfinished.Identity.At = at, at
			if flags&1 == 0 {
				c.After = nil
			}
			if flags&2 == 0 {
				c.Unfinished = nil
			}
			text, err := EncodePublicCursor(c)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodePublicCursor(text, c.Since, c.Until)
			if err != nil || got.Validate(c.Since, c.Until) != nil {
				t.Fatalf("flags %d at %s: %v", flags, at, err)
			}
			again, err := EncodePublicCursor(got)
			if err != nil || again != text || !got.Since.Equal(c.Since) || !got.Until.Equal(c.Until) ||
				got.After != nil && !got.After.At.Equal(at) || got.Unfinished != nil && !got.Unfinished.Identity.At.Equal(at) {
				t.Fatal("binary cursor changed an exact instant or its canonical spelling")
			}
			b, err := base64.RawURLEncoding.DecodeString(text)
			if err != nil || len(b) != 152 || !bytes.Equal(b[:4], []byte{1, 1, 1, byte(flags)}) ||
				binary.BigEndian.Uint32(b[4:8]) != PublicEventVersion1 ||
				int64(binary.BigEndian.Uint64(b[8:16])) != c.Since.Unix() ||
				binary.BigEndian.Uint32(b[16:20]) != uint32(c.Since.Nanosecond()) {
				t.Fatal("record is not the fixed big-endian format/mode/order/period layout")
			}
			if flags&1 == 0 && !cursorZeros(b[32:68]) || flags&2 == 0 && !cursorZeros(b[68:]) {
				t.Fatal("an absent position has nonzero storage")
			}
			if _, err := DecodePublicCursor(text, c.Since.Add(time.Nanosecond), c.Until); !errors.Is(err, ErrPublicCursorInvalid) {
				t.Fatal("cursor binding rounded an accepted request period")
			}
		}
	}
	// An event at the database-truncated lower endpoint is selected by pgx/SQL.
	c := cursorFixture()
	c.Since = c.Unfinished.Identity.At.Add(999 * time.Nanosecond)
	c.After = nil
	if _, err := EncodePublicCursor(c); err != nil {
		t.Fatal("cursor used the original nanosecond lower bound for stored-row membership")
	}
}

func TestPublicCursorRejectsMalformedBinaryRecords(t *testing.T) {
	t.Parallel()
	c := cursorFixture()
	text, err := EncodePublicCursor(c)
	if err != nil {
		t.Fatal(err)
	}
	original, _ := base64.RawURLEncoding.DecodeString(text)
	for _, test := range []struct {
		name   string
		mutate func([]byte)
	}{
		{"format", func(b []byte) { b[0]++ }}, {"mode", func(b []byte) { b[1]++ }},
		{"order", func(b []byte) { b[2]++ }}, {"flags", func(b []byte) { b[3] |= 4 }},
		{"reserved", func(b []byte) { b[121] = 1 }},
		{"absent completed", func(b []byte) { b[3] &^= 1 }}, {"absent unfinished", func(b []byte) { b[3] &^= 2 }},
		{"period nanos", func(b []byte) { binary.BigEndian.PutUint32(b[16:20], 1_000_000_000) }},
		{"period seconds overflow", func(b []byte) { binary.BigEndian.PutUint64(b[8:16], math.MaxUint64/2) }},
		{"nonincreasing period", func(b []byte) { copy(b[20:32], b[8:20]) }},
		{"zero generation", func(b []byte) { clear(b[68:84]) }},
		{"zero id", func(b []byte) { clear(b[96:104]) }},
		{"negative id", func(b []byte) { b[96] = 0xff }},
		{"submicrosecond event", func(b []byte) { b[95]++ }},
		{"event time overflow", func(b []byte) { binary.BigEndian.PutUint64(b[84:92], math.MaxInt64) }},
		{"event outside period", func(b []byte) { binary.BigEndian.PutUint64(b[84:92], uint64(c.Until.Unix()+1)); clear(b[92:96]) }},
		{"unfinished not after completed", func(b []byte) { copy(b[68:104], b[32:68]) }},
		{"zero next part", func(b []byte) { clear(b[104:112]) }},
		{"negative next part", func(b []byte) { b[104] = 0x80 }},
		{"too many parts", func(b []byte) { binary.BigEndian.PutUint64(b[104:112], 32) }},
		{"too few parts", func(b []byte) {
			binary.BigEndian.PutUint64(b[112:120], uint64(3*PublicPartBytes))
			copy(b[144:152], b[112:120])
		}},
		{"zero byte offset", func(b []byte) { clear(b[112:120]) }},
		{"negative byte offset", func(b []byte) { b[112] = 0x80 }},
		{"unfinished length overflow", func(b []byte) {
			binary.BigEndian.PutUint64(b[104:112], math.MaxInt64)
			binary.BigEndian.PutUint64(b[112:120], math.MaxInt64)
			binary.BigEndian.PutUint64(b[144:152], math.MaxInt64)
		}},
		{"wrong output offset", func(b []byte) { b[151]++ }},
		{"negative ordinal", func(b []byte) { b[128] = 0x80 }},
		{"negative scalar", func(b []byte) { b[136] = 0x80 }},
		{"xact segment", func(b []byte) { b[120] = byte(SegmentXactID) }},
		{"end segment", func(b []byte) { b[120] = byte(projectionSegmentCount) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := bytes.Clone(original)
			test.mutate(b)
			got, err := DecodePublicCursor(base64.RawURLEncoding.EncodeToString(b), c.Since, c.Until)
			if !errors.Is(err, ErrPublicCursorInvalid) || !reflect.DeepEqual(got, PublicCursor{}) {
				t.Fatalf("malformed record returned a position: %+v, %v", got, err)
			}
		})
	}
	// 152 bytes leave two spare bits in the last base64 character.
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, text[len(text)-1])
	spare := text[:len(text)-1] + string(alphabet[last|1])
	for _, malformed := range []string{"", text[:len(text)-1], text + "A", text + "=", text + "\n", "\n" + text[1:], text[:40] + "\r" + text[41:], spare, strings.Repeat("A", 4096)} {
		if _, err := DecodePublicCursor(malformed, c.Since, c.Until); !errors.Is(err, ErrPublicCursorInvalid) || strings.Contains(err.Error(), malformed) && malformed != "" {
			t.Fatal("noncanonical text was accepted or echoed")
		}
	}
	b := bytes.Clone(original)
	binary.BigEndian.PutUint32(b[4:8], PublicEventVersion1+1)
	_, err = DecodePublicCursor(base64.RawURLEncoding.EncodeToString(b), c.Since, c.Until)
	var version *PublicVersionError
	if !errors.As(err, &version) || errors.Is(err, ErrPublicCursorInvalid) || version.Version != PublicEventVersion1+1 {
		t.Fatal("unsupported public recipe was not distinguished from cursor invalidity")
	}
}

func TestPublicCursorAllowsVariableNonemptyPartCuts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ parts, offset int64 }{{1, 1}, {1, PublicPartBytes}, {2, 31}, {3, 2*PublicPartBytes + 1}} {
		c := cursorFixture()
		c.Unfinished.NextPart, c.Unfinished.ByteOffset, c.Unfinished.Position.OutputOffset = test.parts, test.offset, test.offset
		if _, err := EncodePublicCursor(c); err != nil {
			t.Fatalf("valid variable part cuts %d/%d: %v", test.parts, test.offset, err)
		}
	}
}

func TestPublicPositionIsIndependentOfWindowChunking(t *testing.T) {
	t.Parallel()
	identity := publicIdentity(123456 * time.Microsecond)
	for fixture, fields := range publicWindowFixtures(t) {
		source := memoryFixture(t, fields, 3, 2)
		baseline, err := NewPublicEvent(PublicEventVersion1, identity, publicFrozen(0), source)
		if err != nil {
			t.Fatal(err)
		}
		var positions []PublicPosition
		var one [1]byte
		for {
			n, done, err := baseline.Window(t.Context(), one[:])
			if err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				position, err := baseline.PublicPosition()
				if err != nil || position.OutputOffset != int64(len(positions)+1) {
					t.Fatal("public position did not count emitted bytes")
				}
				positions = append(positions, position)
			}
			if done {
				break
			}
		}
		for _, chunk := range []int{3, 17, 257, 4096} {
			p, _ := NewPublicEvent(PublicEventVersion1, identity, publicFrozen(0), source)
			buf := make([]byte, chunk)
			offset := 0
			for {
				n, done, err := p.Window(t.Context(), buf)
				if err != nil {
					t.Fatal(err)
				}
				offset += n
				position, err := p.PublicPosition()
				if err != nil || offset > 0 && position != positions[offset-1] {
					t.Fatalf("fixture %d chunk %d offset %d: %+v, want %+v (%v)", fixture, chunk, offset, position, positions[offset-1], err)
				}
				if done {
					break
				}
			}
		}
	}
	archive, _ := NewProjection(ProjectionVersion1, identity, memoryFixture(t, publicFullFixture(), 3, 2), Redactor{})
	if _, err := archive.PublicPosition(); err == nil {
		t.Fatal("archive numeric version 1 was accepted as the public recipe")
	}
}
