package dispatchsettings

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strconv"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

var errNotJSON = errors.New("not JSON")

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?`)

type positionScanner struct {
	text []uint16
	at   int
}

func (s *positionScanner) char() uint16 {
	if s.at < len(s.text) {
		return s.text[s.at]
	}
	return 0xffff
}

func (s *positionScanner) space() {
	for s.at < len(s.text) {
		switch s.text[s.at] {
		case ' ', '\t', '\n', '\r':
			s.at++
		default:
			return
		}
	}
}

func (s *positionScanner) expect(c uint16) error {
	if s.char() != c {
		return errNotJSON
	}
	s.at++
	return nil
}

func (s *positionScanner) string() error {
	if err := s.expect('"'); err != nil {
		return err
	}
	for s.at < len(s.text) {
		c := s.text[s.at]
		if c == '"' {
			s.at++
			return nil
		}
		if c < ' ' {
			return errNotJSON
		}
		if c == '\\' {
			s.at += 2
		} else {
			s.at++
		}
	}
	return errNotJSON
}

func (s *positionScanner) startsWith(word string) bool {
	if s.at+len(word) > len(s.text) {
		return false
	}
	for i := range len(word) {
		if s.text[s.at+i] != uint16(word[i]) {
			return false
		}
	}
	return true
}

func (s *positionScanner) value() error {
	s.space()
	c := s.char()
	if c == '{' || c == '[' {
		closer := uint16('}')
		if c == '[' {
			closer = ']'
		}
		s.at++
		s.space()
		if s.char() == closer {
			s.at++
			return nil
		}
		for {
			if closer == '}' {
				s.space()
				if err := s.string(); err != nil {
					return err
				}
				s.space()
				if err := s.expect(':'); err != nil {
					return err
				}
			}
			if err := s.value(); err != nil {
				return err
			}
			s.space()
			if s.char() == ',' {
				s.at++
				continue
			}
			return s.expect(closer)
		}
	}
	if c == '"' {
		return s.string()
	}
	for _, word := range []string{"true", "false", "null"} {
		if s.startsWith(word) {
			s.at += len(word)
			return nil
		}
	}
	rest := s.text[min(s.at, len(s.text)):]
	ascii := make([]byte, 0, len(rest))
	for _, unit := range rest {
		if unit >= 0x80 {
			break
		}
		ascii = append(ascii, byte(unit))
	}
	match := jsonNumber.Find(ascii)
	if match == nil {
		return errNotJSON
	}
	s.at += len(match)
	return nil
}

func jsonErrorPosition(text []uint16) (string, bool) {
	s := &positionScanner{text: text}
	err := s.value()
	if err == nil {
		s.space()
		if s.at < len(s.text) {
			err = errNotJSON
		}
	}
	if err == nil {
		return "", false
	}
	before := text[:min(s.at, len(text))]
	lines, column := 1, 0
	for _, unit := range before {
		if unit == '\n' {
			lines++
			column = 0
		} else {
			column++
		}
	}
	return "line " + strconv.Itoa(lines) + ", column " + strconv.Itoa(column+1), true
}

func jsonValid(text string) bool { return json.Valid([]byte(text)) }

func decodeJSONValue(text string) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.UseNumber()
	value, err := decodeJSONToken(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errNotJSON
	}
	return value, nil
}

func decodeJSONToken(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	if delim == '[' {
		array := []any{}
		for decoder.More() {
			item, err := decodeJSONToken(decoder)
			if err != nil {
				return nil, err
			}
			array = append(array, item)
		}
		_, err := decoder.Token()
		return array, err
	}
	object := hookkit.Object{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, _ := keyToken.(string)
		value, err := decodeJSONToken(decoder)
		if err != nil {
			return nil, err
		}
		replaced := false
		for i := range object {
			if object[i].Key == key {
				object[i].Value = value
				replaced = true
				break
			}
		}
		if !replaced {
			object = append(object, hookkit.Field{Key: key, Value: value})
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return jsPropertyOrder(object), nil
}

func isArrayIndex(key string) bool {
	if key == "" || (len(key) > 1 && key[0] == '0') {
		return false
	}
	n, err := strconv.ParseUint(key, 10, 64)
	return err == nil && n < 1<<32-1
}

func jsPropertyOrder(object hookkit.Object) hookkit.Object {
	indexes := hookkit.Object{}
	names := hookkit.Object{}
	for _, field := range object {
		if isArrayIndex(field.Key) {
			indexes = append(indexes, field)
		} else {
			names = append(names, field)
		}
	}
	sort.SliceStable(indexes, func(i, j int) bool {
		a, _ := strconv.ParseUint(indexes[i].Key, 10, 64)
		b, _ := strconv.ParseUint(indexes[j].Key, 10, 64)
		return a < b
	})
	return append(indexes, names...)
}
