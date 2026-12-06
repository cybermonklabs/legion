package audit

import (
	"bufio"
	"fmt"
	"io"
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

// ValidateProjectionJSON validates one complete root object without materializing
// values, keys, strings or numbers. Its input buffer is 4096 bytes, its rune buffer
// is four bytes. Its grammar stack retains one state byte per nesting level,
// O(depth) metadata with no input-depth cap and no retained scalar/key bytes.
// Escaped unpaired surrogates, which encoding/json accepts, are accepted;
// raw invalid UTF-8 is not. A source error is never successful end of input.
func ValidateProjectionJSON(input io.Reader) error {
	var initialStates [64]uint8
	s := jsonStreamScanner{input: bufio.NewReaderSize(input, 4096), stack: initialStates[:1]}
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
		state := s.stack[len(s.stack)-1]
		switch state {
		case jsonObjectFirst, jsonObjectKey:
			if b == '}' && state == jsonObjectFirst {
				_, _ = s.take()
				s.stack = s.stack[:len(s.stack)-1]
				continue
			}
			if b != '"' {
				return s.fail("key")
			}
			if err := s.string(); err != nil {
				return err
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
				continue
			}
			if state == jsonObjectValue {
				s.stack[len(s.stack)-1] = jsonObjectAfter
			} else {
				s.stack[len(s.stack)-1] = jsonArrayAfter
			}
			if err := s.value(b); err != nil {
				return err
			}
		case jsonObjectAfter:
			switch b {
			case ',':
				_, _ = s.take()
				s.stack[len(s.stack)-1] = jsonObjectKey
			case '}':
				_, _ = s.take()
				s.stack = s.stack[:len(s.stack)-1]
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
