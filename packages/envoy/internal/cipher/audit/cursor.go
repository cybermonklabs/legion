package audit

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"math"
)

// SourceGeneration identifies one database history of the audit table: a UUID that every
// exported row, archive key and progress row names, so transaction ids of two histories are
// never compared. Its text form is the canonical lowercase 8-4-4-4-12 UUID that Projection
// writes as source_generation.
type SourceGeneration [16]byte

// String is the canonical lowercase UUID text.
func (g SourceGeneration) String() string {
	var text [36]byte
	return string(g.appendTo(text[:0]))
}

func (g SourceGeneration) appendTo(dst []byte) []byte {
	var text [36]byte
	for _, part := range []struct{ start, end, dest int }{{0, 4, 0}, {4, 6, 9}, {6, 8, 14}, {8, 10, 19}, {10, 16, 24}} {
		hex.Encode(text[part.dest:], g[part.start:part.end])
	}
	for _, at := range []int{8, 13, 18, 23} {
		text[at] = '-'
	}
	return append(dst, text[:]...)
}

// ParseSourceGeneration accepts only the canonical text String writes.
func ParseSourceGeneration(text string) (SourceGeneration, error) {
	var g SourceGeneration
	if len(text) != 36 {
		return g, &CursorError{Code: "generation"}
	}
	for i, j := 0, 0; i < len(text); {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if text[i] != '-' {
				return SourceGeneration{}, &CursorError{Code: "generation"}
			}
			i++
			continue
		}
		hi, lo := lowerHexDigit(text[i]), lowerHexDigit(text[i+1])
		if hi < 0 || lo < 0 {
			return SourceGeneration{}, &CursorError{Code: "generation"}
		}
		g[j] = byte(hi<<4 | lo)
		i, j = i+2, j+1
	}
	return g, nil
}

func lowerHexDigit(b byte) int {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0')
	case b >= 'a' && b <= 'f':
		return int(b-'a') + 10
	}
	return -1
}

// CursorError names the part of a cursor or generation that was invalid, never its text.
type CursorError struct {
	Code string
}

func (e *CursorError) Error() string { return "audit cursor: invalid " + e.Code }

// CursorPhase is the part of one generation's export order a cursor is in. The legacy phase
// holds the rows with a NULL xact_id, in id order; the xid phase follows it, in (xact_id, id)
// order. Every row inserted after the expansion has an xact_id, so the legacy phase never grows
// once its rows are exported.
type CursorPhase byte

const (
	CursorLegacy CursorPhase = 'l'
	CursorXact   CursorPhase = 'x'
)

// CursorPositionBytes is the length of a cursor's fixed-width position text.
const CursorPositionBytes = 42

// Cursor is a full position in one generation's export order: a row's own position, or the
// position after which a batch starts. A batch may end inside one transaction's rows, so a
// position names the row id as well as the transaction. A legacy position's XactID is zero.
// Its position text is "<phase>-<xact_id>-<id>", the transaction id as twenty and the row id as
// nineteen zero-padded decimal digits, so the lexical order of two positions of one generation
// is their Compare order. Archive keys, object metadata and progress use that one form, with the
// generation beside it.
type Cursor struct {
	Generation SourceGeneration
	Phase      CursorPhase
	XactID     uint64
	AuditID    int64
}

// GenerationStart is the position before the first row of generation's export order.
func GenerationStart(generation SourceGeneration) Cursor {
	return Cursor{Generation: generation, Phase: CursorLegacy}
}

// Validate refuses a cursor that has no fixed-width position: an unknown phase, a legacy
// position naming a transaction, or a negative row id.
func (c Cursor) Validate() error {
	switch c.Phase {
	case CursorLegacy:
		if c.XactID != 0 {
			return &CursorError{Code: "legacy xact_id"}
		}
	case CursorXact:
	default:
		return &CursorError{Code: "phase"}
	}
	if c.AuditID < 0 {
		return &CursorError{Code: "audit_id"}
	}
	return nil
}

// Position is c's fixed-width position text. c must be valid.
func (c Cursor) Position() string {
	var text [CursorPositionBytes]byte
	return string(c.AppendPosition(text[:0]))
}

// AppendPosition appends c's fixed-width position text to dst. c must be valid.
func (c Cursor) AppendPosition(dst []byte) []byte {
	dst = append(dst, byte(c.Phase), '-')
	dst = AppendZeroPadded(dst, c.XactID, 20)
	dst = append(dst, '-')
	return AppendZeroPadded(dst, uint64(c.AuditID), 19)
}

// AppendZeroPadded appends value's decimal digits to dst, zero-padded to width. width is at most
// 20, and value has at most width digits.
func AppendZeroPadded(dst []byte, value uint64, width int) []byte {
	var digits [20]byte
	for i := width - 1; i >= 0; i-- {
		digits[i] = '0' + byte(value%10)
		value /= 10
	}
	return append(dst, digits[:width]...)
}

// ParseCursor reads one position text of generation, accepting only the form AppendPosition
// writes.
func ParseCursor(generation SourceGeneration, position string) (Cursor, error) {
	if len(position) != CursorPositionBytes || position[1] != '-' || position[22] != '-' {
		return Cursor{}, &CursorError{Code: "position"}
	}
	xact, ok := parseZeroPadded(position[2:22])
	if !ok {
		return Cursor{}, &CursorError{Code: "xact_id"}
	}
	id, ok := parseZeroPadded(position[23:])
	if !ok || id > math.MaxInt64 {
		return Cursor{}, &CursorError{Code: "audit_id"}
	}
	c := Cursor{Generation: generation, Phase: CursorPhase(position[0]), XactID: xact, AuditID: int64(id)}
	if err := c.Validate(); err != nil {
		return Cursor{}, err
	}
	return c, nil
}

func parseZeroPadded(digits string) (uint64, bool) {
	var value uint64
	for i := range len(digits) {
		d := digits[i] - '0'
		if d > 9 || value > (math.MaxUint64-uint64(d))/10 {
			return 0, false
		}
		value = value*10 + uint64(d)
	}
	return value, true
}

// Compare orders full cursors: generation bytes, then phase (legacy first), transaction id and
// row id. Two cursors are equal only when every field is. Only positions of one generation have
// an export order; the generation comparison keeps cursors of two histories from comparing equal.
func (c Cursor) Compare(o Cursor) int {
	return cmp.Or(
		bytes.Compare(c.Generation[:], o.Generation[:]),
		cmp.Compare(c.Phase, o.Phase),
		cmp.Compare(c.XactID, o.XactID),
		cmp.Compare(c.AuditID, o.AuditID),
	)
}
