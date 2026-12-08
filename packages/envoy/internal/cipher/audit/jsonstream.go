package audit

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
	"time"
	"unicode/utf8"
)

// JSONStreamError contains only a safe code and the zero-based byte position.
// Neither source errors nor JSON tokens are included in diagnostics.
type JSONStreamError struct {
	Code   string
	Offset int64
}

func (e *JSONStreamError) Error() string {
	return fmt.Sprintf("audit JSON: %s at byte %d", e.Code, e.Offset)
}

// validateProjectionJSON validates one complete root object without materializing
// values, keys, strings or numbers. Its input buffer is 4096 bytes, its rune buffer
// is four bytes. Its grammar stack retains one state byte per nesting level,
// O(depth) metadata with no input-depth cap and no retained scalar/key bytes.
// Escaped unpaired surrogates, which encoding/json accepts, are accepted;
// raw invalid UTF-8 is not. A source error is never successful end of input.
func validateProjectionJSON(input io.Reader) error {
	return scanProjectionJSON(input, nil, nil)
}

// ProjectionRoot is the identity a projection states in its own root object: what an archive
// verifier compares with an index's or a manifest's claims and reports as a row's witness.
type ProjectionRoot struct {
	SourceGeneration SourceGeneration
	AuditID          int64
	At               time.Time
	// Legacy reports a NULL xact_id, and XactID is then zero.
	Legacy bool
	XactID uint64
}

// Cursor is the row's full export position.
func (r ProjectionRoot) Cursor() Cursor {
	c := Cursor{Generation: r.SourceGeneration, Phase: CursorXact, XactID: r.XactID, AuditID: r.AuditID}
	if r.Legacy {
		c.Phase = CursorLegacy
	}
	return c
}

// InspectProjectionJSON validates one complete projection of the recorded version as
// validateProjectionJSON does and reads its root identity on the way. It refuses an unknown
// version before reading. v1's root object holds exactly Projection's fields, in its order,
// with keys written unescaped, so a missing, repeated, reordered, escaped or extra field fails;
// a duplicate identity field cannot pass. v1 writes no insignificant whitespace and neither may
// the input. The four identity values must be in the exact form Projection writes: a canonical
// lowercase UUID, a canonical decimal int64, RFC3339Nano UTC with the shortest fraction, and a
// canonical decimal xid8 string or null. Only those four values and the root keys pass through
// a 64-byte token buffer, bounded by that schema; a longer one fails. Every other key and value
// is validated with validateProjectionJSON's buffers and stack, its size unbounded and nothing
// of it retained. Errors are a ProjectionError for the version, else a JSONStreamError.
func InspectProjectionJSON(version uint32, input io.Reader) (ProjectionRoot, error) {
	if version != ProjectionVersion1 {
		return ProjectionRoot{}, &ProjectionError{Code: "version"}
	}
	var root rootInspector
	if err := scanProjectionJSON(input, &root, nil); err != nil {
		return ProjectionRoot{}, err
	}
	return root.root, nil
}

// scanProjectionJSON is the one scanner of a projection row and of an evidence object. root, when
// given, holds v1's root fields and identity (InspectProjectionJSON). ev, when given, is the
// evidence capture (InspectProjectionEvidence, decodeEvidenceObject): the scanner hands it each
// key, value and end below root's own fields, or from the root object on where there is no root,
// and each root field's value to read a row's header, and it keeps what its schema reads in its
// own fixed buffer through the scanner's capture. It never fails the scan and takes no byte of
// its own, so with ev or without it the scan accepts and refuses the same inputs at the same byte.
func scanProjectionJSON(input io.Reader, root *rootInspector, ev *evidenceCapture) error {
	var initialStates [64]uint8
	s := jsonStreamScanner{input: bufio.NewReaderSize(input, 4096), stack: initialStates[:1], strict: root != nil}
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.take()
	if err != nil {
		return err
	}
	if b != '{' {
		return s.fail("root")
	}
	s.stack[0] = jsonObjectFirst
	for len(s.stack) > 0 {
		if err := s.space(); err != nil {
			return err
		}
		b, err := s.peek()
		if err != nil {
			return s.readError(err)
		}
		atRoot := root != nil && len(s.stack) == 1
		capture := ev != nil && !atRoot
		state := s.stack[len(s.stack)-1]
		switch state {
		case jsonObjectFirst, jsonObjectKey:
			if b == '}' && state == jsonObjectFirst {
				if atRoot && root.fields != len(projectionV1Fields) {
					return s.fail("field")
				}
				_, _ = s.take()
				s.stack = s.stack[:len(s.stack)-1]
				if ev != nil && (root == nil || len(s.stack) > 0) {
					ev.end()
				}
				continue
			}
			if b != '"' {
				return s.fail("key")
			}
			if atRoot {
				s.startCapture(root.token[:0])
			} else if capture {
				ev.startKey(&s)
			}
			if err := s.string(); err != nil {
				return err
			}
			if atRoot {
				if err := root.key(&s); err != nil {
					return err
				}
			} else if capture {
				ev.endKey(&s)
			}
			s.stack[len(s.stack)-1] = jsonObjectColon
		case jsonObjectColon:
			if b != ':' {
				return s.fail("colon")
			}
			_, _ = s.take()
			s.stack[len(s.stack)-1] = jsonObjectValue
		case jsonObjectValue, jsonArrayFirst, jsonArrayValue:
			if b == ']' && state == jsonArrayFirst {
				_, _ = s.take()
				s.stack = s.stack[:len(s.stack)-1]
				if ev != nil && (root == nil || len(s.stack) > 0) {
					ev.end()
				}
				continue
			}
			if state == jsonObjectValue {
				s.stack[len(s.stack)-1] = jsonObjectAfter
			} else {
				s.stack[len(s.stack)-1] = jsonArrayAfter
			}
			if atRoot {
				if err := root.value(&s, b); err != nil {
					return err
				}
				if ev != nil {
					ev.rootValue(&s, root.fields-1, b)
				}
			} else if capture {
				ev.startValue(&s, b)
			}
			if err := s.value(b); err != nil {
				return err
			}
			if atRoot {
				if ev != nil {
					ev.rootValueDone(&s, root.fields-1)
				}
				if err := root.valueDone(&s); err != nil {
					return err
				}
			} else if capture && b != '{' && b != '[' {
				ev.endValue(&s)
			}
		case jsonObjectAfter:
			switch b {
			case ',':
				_, _ = s.take()
				s.stack[len(s.stack)-1] = jsonObjectKey
			case '}':
				if atRoot && root.fields != len(projectionV1Fields) {
					return s.fail("field")
				}
				_, _ = s.take()
				s.stack = s.stack[:len(s.stack)-1]
				if ev != nil && (root == nil || len(s.stack) > 0) {
					ev.end()
				}
			default:
				return s.fail("object")
			}
		case jsonArrayAfter:
			switch b {
			case ',':
				_, _ = s.take()
				s.stack[len(s.stack)-1] = jsonArrayValue
			case ']':
				_, _ = s.take()
				s.stack = s.stack[:len(s.stack)-1]
				if ev != nil && (root == nil || len(s.stack) > 0) {
					ev.end()
				}
			default:
				return s.fail("array")
			}
		}
	}
	if err := s.space(); err != nil {
		return err
	}
	_, err = s.peek()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return s.readError(err)
	}
	return s.fail("trailing")
}

// projectionV1Fields is v1's root key order: Projection's fixed header, then
// projectionPrefixes. projectionV1Values is the JSON type each may hold, as Projection's
// beforeValue admits them: kind and actor are strings, the other columns before detail are
// strings or null, and detail and facts are any JSON value.
var (
	projectionV1Fields = [...]string{
		"source_generation", "audit_id", "at", "xact_id", "kind", "enrollment_id",
		"request_id", "grant_id", "actor", "detail", "facts",
	}
	projectionV1Values = [len(projectionV1Fields)]uint8{
		rootString, rootNumber, rootString, rootString | rootNull, rootString, rootString | rootNull,
		rootString | rootNull, rootString | rootNull, rootString, rootAny, rootAny,
	}
)

const (
	rootString uint8 = 1 << iota
	rootNumber
	rootNull
	rootAny
)

// identityFields is how many leading v1 fields are the row identity the inspector reads.
const identityFields = 4

// rootInspector holds a fixed-size token and the identity read so far, never a key or value
// of any field after the identity.
type rootInspector struct {
	fields int
	token  [64]byte
	root   ProjectionRoot
}

func (r *rootInspector) key(s *jsonStreamScanner) error {
	token, overflow := s.endCapture()
	if r.fields == len(projectionV1Fields) || overflow || len(token) != len(projectionV1Fields[r.fields])+2 ||
		string(token[1:len(token)-1]) != projectionV1Fields[r.fields] {
		return s.fail("field")
	}
	r.fields++
	return nil
}

func (r *rootInspector) value(s *jsonStreamScanner, b byte) error {
	field := r.fields - 1
	allowed := projectionV1Values[field]
	var kind uint8
	switch {
	case b == '"':
		kind = rootString
	case b == 'n':
		kind = rootNull
	case b == '-' || b >= '0' && b <= '9':
		kind = rootNumber
	}
	if allowed&rootAny == 0 && allowed&kind == 0 {
		return s.fail("header")
	}
	if field < identityFields {
		s.startCapture(r.token[:0])
	}
	return nil
}

func (r *rootInspector) valueDone(s *jsonStreamScanner) error {
	field := r.fields - 1
	if field >= identityFields {
		return nil
	}
	token, overflow := s.endCapture()
	if overflow {
		return s.fail("header")
	}
	// value refused every type projectionV1Values does not allow, and token[0] is the first byte
	// of the value: generation and at are strings, and xact_id a string or null.
	var ok bool
	switch field {
	case 0:
		var err error
		r.root.SourceGeneration, err = ParseSourceGeneration(string(unquoted(token)))
		ok = err == nil
	case 1:
		r.root.AuditID, ok = canonicalInt64(token)
	case 2:
		r.root.At, ok = canonicalUTC(unquoted(token))
	case 3:
		if token[0] == 'n' {
			r.root.Legacy, ok = true, true
		} else {
			r.root.XactID, ok = canonicalUint64(unquoted(token))
		}
	}
	if !ok {
		return s.fail("header")
	}
	return nil
}

// unquoted is a captured string token without its quotes. Escapes stay as written, so an
// identity value in any form but Projection's unescaped one fails its parse.
func unquoted(token []byte) []byte {
	if len(token) < 2 {
		return nil
	}
	return token[1 : len(token)-1]
}

func canonicalInt64(text []byte) (int64, bool) {
	value, err := strconv.ParseInt(string(text), 10, 64)
	var again [20]byte
	return value, err == nil && bytes.Equal(strconv.AppendInt(again[:0], value, 10), text)
}

func canonicalUint64(text []byte) (uint64, bool) {
	value, err := strconv.ParseUint(string(text), 10, 64)
	var again [20]byte
	return value, err == nil && bytes.Equal(strconv.AppendUint(again[:0], value, 10), text)
}

func canonicalUTC(text []byte) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, string(text))
	var again [64]byte
	return at, err == nil && bytes.Equal(at.UTC().AppendFormat(again[:0], time.RFC3339Nano), text)
}

const (
	jsonObjectFirst uint8 = iota
	jsonObjectKey
	jsonObjectColon
	jsonObjectValue
	jsonObjectAfter
	jsonArrayFirst
	jsonArrayValue
	jsonArrayAfter
)

type jsonStreamScanner struct {
	input  *bufio.Reader
	offset int64
	stack  []uint8
	// capture, while non-nil, receives each byte take reads, up to its fixed capacity unless
	// grow is set; overflow records that a byte did not fit. The root inspector sets it, and the
	// evidence capture, which grows it for the one scalar of an unbounded form it keeps.
	capture  []byte
	grow     bool
	overflow bool
	// strict refuses insignificant whitespace, which no projection writes.
	strict bool
}

func (s *jsonStreamScanner) startCapture(into []byte) {
	s.capture, s.grow, s.overflow = into, false, false
}

// startGrowingCapture is startCapture of a capture that grows past into's capacity: a scalar of
// an unbounded form, whose bytes alone it holds.
func (s *jsonStreamScanner) startGrowingCapture(into []byte) {
	s.capture, s.grow, s.overflow = into, true, false
}

func (s *jsonStreamScanner) endCapture() ([]byte, bool) {
	token := s.capture
	s.capture = nil
	return token, s.overflow
}

func (s *jsonStreamScanner) fail(code string) error { return &JSONStreamError{code, s.offset} }
func (s *jsonStreamScanner) readError(err error) error {
	if err == io.EOF {
		return s.fail("truncated")
	}
	return s.fail("source")
}
func (s *jsonStreamScanner) peek() (byte, error) {
	b, err := s.input.Peek(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}
func (s *jsonStreamScanner) take() (byte, error) {
	b, err := s.input.ReadByte()
	if err != nil {
		return 0, s.readError(err)
	}
	s.offset++
	if s.capture != nil {
		if len(s.capture) < cap(s.capture) || s.grow {
			s.capture = append(s.capture, b)
		} else {
			s.overflow = true
		}
	}
	return b, nil
}
func (s *jsonStreamScanner) space() error {
	for {
		b, err := s.peek()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return s.readError(err)
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return nil
		}
		if s.strict {
			return s.fail("space")
		}
		_, _ = s.take()
	}
}
func (s *jsonStreamScanner) value(b byte) error {
	switch b {
	case '{':
		_, _ = s.take()
		s.stack = append(s.stack, jsonObjectFirst)
		return nil
	case '[':
		_, _ = s.take()
		s.stack = append(s.stack, jsonArrayFirst)
		return nil
	case '"':
		return s.string()
	case 't':
		return s.literal("true")
	case 'f':
		return s.literal("false")
	case 'n':
		return s.literal("null")
	default:
		if b == '-' || b >= '0' && b <= '9' {
			return s.number()
		}
		return s.fail("value")
	}
}
func (s *jsonStreamScanner) literal(literal string) error {
	for i := range len(literal) {
		b, err := s.take()
		if err != nil {
			return err
		}
		if b != literal[i] {
			return s.fail("literal")
		}
	}
	return nil
}
func (s *jsonStreamScanner) string() error {
	_, _ = s.take()
	for {
		b, err := s.take()
		if err != nil {
			return err
		}
		switch {
		case b == '"':
			return nil
		case b < 0x20:
			return s.fail("string")
		case b == '\\':
			b, err = s.take()
			if err != nil {
				return err
			}
			switch b {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				for range 4 {
					b, err = s.take()
					if err != nil {
						return err
					}
					if !jsonHex(b) {
						return s.fail("escape")
					}
				}
			default:
				return s.fail("escape")
			}
		case b >= utf8.RuneSelf:
			var runeBytes [utf8.UTFMax]byte
			runeBytes[0] = b
			width := utf8SequenceWidth(b)
			if width == 0 {
				return s.fail("utf8")
			}
			for i := 1; i < width; i++ {
				runeBytes[i], err = s.take()
				if err != nil {
					return err
				}
			}
			if r, n := utf8.DecodeRune(runeBytes[:width]); r == utf8.RuneError && n == 1 {
				return s.fail("utf8")
			}
		}
	}
}
func jsonHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}
func utf8SequenceWidth(b byte) int {
	switch {
	case b < utf8.RuneSelf:
		return 1
	case b >= 0xc2 && b <= 0xdf:
		return 2
	case b >= 0xe0 && b <= 0xef:
		return 3
	case b >= 0xf0 && b <= 0xf4:
		return 4
	}
	return 0
}

// numberLex is shared by the validating scanner and lossless span serializer.
// It retains grammar state alone, never a numeric lexeme or floating-point value.
type numberLex uint8

const (
	numberStart numberLex = iota
	numberMinus
	numberZero
	numberInteger
	numberDot
	numberFraction
	numberExponent
	numberExponentSign
	numberExponentDigits
)

func (n *numberLex) feed(b byte) bool {
	digit := b >= '0' && b <= '9'
	switch *n {
	case numberStart:
		if b == '-' {
			*n = numberMinus
			return true
		}
		fallthrough
	case numberMinus:
		if b == '0' {
			*n = numberZero
			return true
		}
		if b >= '1' && b <= '9' {
			*n = numberInteger
			return true
		}
	case numberZero, numberInteger:
		if digit && *n == numberInteger {
			return true
		}
		if b == '.' {
			*n = numberDot
			return true
		}
		if b == 'e' || b == 'E' {
			*n = numberExponent
			return true
		}
	case numberDot:
		if digit {
			*n = numberFraction
			return true
		}
	case numberFraction:
		if digit {
			return true
		}
		if b == 'e' || b == 'E' {
			*n = numberExponent
			return true
		}
	case numberExponent:
		if b == '+' || b == '-' {
			*n = numberExponentSign
			return true
		}
		fallthrough
	case numberExponentSign:
		if digit {
			*n = numberExponentDigits
			return true
		}
	case numberExponentDigits:
		if digit {
			return true
		}
	}
	return false
}
func (n numberLex) complete() bool {
	return n == numberZero || n == numberInteger || n == numberFraction || n == numberExponentDigits
}
func (s *jsonStreamScanner) number() error {
	var state numberLex
	for {
		b, err := s.peek()
		if err == io.EOF {
			break
		}
		if err != nil {
			return s.readError(err)
		}
		if !(b >= '0' && b <= '9' || b == '-' || b == '+' || b == '.' || b == 'e' || b == 'E') {
			break
		}
		if !state.feed(b) {
			return s.fail("number")
		}
		_, _ = s.take()
	}
	if !state.complete() {
		return s.fail("number")
	}
	return nil
}
