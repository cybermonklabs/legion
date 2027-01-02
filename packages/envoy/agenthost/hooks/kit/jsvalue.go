package kit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Field is one property of an Object.
type Field struct {
	Key   string
	Value any
}

// Object is a JavaScript object whose properties keep the order JavaScript gives them: array-index
// keys first in ascending order, then the other keys in the order they were first set.
type Object []Field

// Get is the value of key, and whether the object has it.
func (o Object) Get(key string) (any, bool) {
	for _, field := range o {
		if field.Key == key {
			return field.Value, true
		}
	}
	return nil, false
}

type undefinedValue struct{}

// Undefined is JavaScript's undefined. JSON.stringify skips a property that holds it, writes null for
// an array element that is it, and gives "undefined" for it alone.
var Undefined any = undefinedValue{}

// DecodeJS decodes JSON as JSON.parse does: objects come back as Object, arrays as []any, numbers as
// float64, and a repeated key keeps its first place with its last value. A string keeps a lone
// surrogate escape (\ud800) as its WTF-8 form (DecodeWTF8).
func DecodeJS(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := decodeJSValue(decoder, raw)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, jscError(raw)
	}
	return value, nil
}

func decodeJSValue(decoder *json.Decoder, raw []byte) (any, error) {
	start := decoder.InputOffset()
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch t := token.(type) {
	case json.Delim:
		if t == '[' {
			array := []any{}
			for decoder.More() {
				item, err := decodeJSValue(decoder, raw)
				if err != nil {
					return nil, err
				}
				array = append(array, item)
			}
			_, err := decoder.Token()
			return array, err
		}
		var object objectBuilder
		for decoder.More() {
			keyStart := decoder.InputOffset()
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, _ := keyToken.(string)
			key = jsonStringToken(raw, keyStart, decoder.InputOffset(), key)
			value, err := decodeJSValue(decoder, raw)
			if err != nil {
				return nil, err
			}
			object.set(key, value)
		}
		_, err := decoder.Token()
		return object.sorted(), err
	case string:
		return jsonStringToken(raw, start, decoder.InputOffset(), t), nil
	case json.Number:
		f, err := strconv.ParseFloat(t.String(), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, err
		}
		return f, nil
	default:
		return t, nil
	}
}

func jsonStringToken(raw []byte, start, end int64, decoded string) string {
	if start < 0 || end > int64(len(raw)) || start >= end {
		return decoded
	}
	literal := raw[start:end]
	quote := bytes.IndexByte(literal, '"')
	if quote < 0 || !bytes.Contains(literal[quote:], []byte(`\u`)) {
		return decoded
	}
	return unquoteJSON(literal[quote:])
}

func unquoteJSON(literal []byte) string {
	body := literal[1 : len(literal)-1]
	out := make([]byte, 0, len(body))
	for i := 0; i < len(body); {
		if body[i] != '\\' {
			r, size := utf8.DecodeRune(body[i:])
			if r == utf8.RuneError && size == 1 {
				out = utf8.AppendRune(out, utf8.RuneError)
			} else {
				out = append(out, body[i:i+size]...)
			}
			i += size
			continue
		}
		escape := body[i+1]
		i += 2
		switch escape {
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			unit := jsonHexUnit(body[i : i+4])
			i += 4
			if unit >= 0xd800 && unit <= 0xdbff && i+6 <= len(body) && body[i] == '\\' && body[i+1] == 'u' {
				if low := jsonHexUnit(body[i+2 : i+6]); low >= 0xdc00 && low <= 0xdfff {
					out = utf8.AppendRune(out, utf16.DecodeRune(unit, low))
					i += 6
					break
				}
			}
			out = AppendWTF8(out, unit)
		default:
			out = append(out, escape)
		}
	}
	return string(out)
}

func jsonHexUnit(digits []byte) rune {
	var unit rune
	for _, c := range digits {
		unit <<= 4
		switch {
		case c >= '0' && c <= '9':
			unit |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			unit |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			unit |= rune(c-'A') + 10
		}
	}
	return unit
}

type objectBuilder struct {
	fields Object
	at     map[string]int
}

func (b *objectBuilder) set(key string, value any) {
	if i, seen := b.at[key]; seen {
		b.fields[i].Value = value
		return
	}
	if b.at == nil {
		b.at = map[string]int{}
	}
	b.at[key] = len(b.fields)
	b.fields = append(b.fields, Field{key, value})
}

func (b *objectBuilder) sorted() Object { return b.fields.sorted() }

func (o Object) sorted() Object {
	indexes := Object{}
	names := make(Object, 0, len(o))
	for _, field := range o {
		if isArrayIndex(field.Key) {
			indexes = append(indexes, field)
		} else {
			names = append(names, field)
		}
	}
	if len(indexes) == 0 {
		return names
	}
	sort.SliceStable(indexes, func(i, j int) bool {
		a, _ := strconv.ParseUint(indexes[i].Key, 10, 32)
		b, _ := strconv.ParseUint(indexes[j].Key, 10, 32)
		return a < b
	})
	return append(indexes, names...)
}

// JSONStringify is JSON.stringify(value) for a value decoded from JSON, and "undefined" for a value
// that is absent (nil json.RawMessage).
func JSONStringify(raw json.RawMessage) string {
	if raw == nil {
		return "undefined"
	}
	value, err := DecodeJS(raw)
	if err != nil {
		return string(raw)
	}
	return Stringify(value, "")
}

// StringifyValue is JSON.stringify(value).
func StringifyValue(value any) string { return Stringify(value, "") }

// Stringify is JSON.stringify(value, null, indent).
func Stringify(value any, indent string) string {
	if value == Undefined {
		return "undefined"
	}
	var out strings.Builder
	writeJS(&out, value, indent, "")
	return out.String()
}

func writeJS(out *strings.Builder, value any, indent, prefix string) {
	inner := prefix + indent
	open := func(c byte) {
		out.WriteByte(c)
	}
	item := func(first bool) {
		if !first {
			out.WriteByte(',')
		}
		if indent != "" {
			out.WriteByte('\n')
			out.WriteString(inner)
		}
	}
	closeWith := func(c byte, any bool) {
		if any && indent != "" {
			out.WriteByte('\n')
			out.WriteString(prefix)
		}
		out.WriteByte(c)
	}
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case undefinedValue:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case json.Number:
		f, _ := strconv.ParseFloat(v.String(), 64)
		writeJSNumber(out, f)
	case float64:
		writeJSNumber(out, v)
	case int:
		out.WriteString(strconv.Itoa(v))
	case int64:
		out.WriteString(strconv.FormatInt(v, 10))
	case string:
		out.WriteString(QuoteJS(v))
	case json.RawMessage:
		decoded, err := DecodeJS(v)
		if err != nil {
			out.Write(v)
			return
		}
		writeJS(out, decoded, indent, prefix)
	case []string:
		open('[')
		for i, s := range v {
			item(i == 0)
			out.WriteString(QuoteJS(s))
		}
		closeWith(']', len(v) > 0)
	case []any:
		open('[')
		for i, element := range v {
			item(i == 0)
			writeJS(out, element, indent, inner)
		}
		closeWith(']', len(v) > 0)
	case Object:
		open('{')
		written := 0
		for _, field := range v {
			if field.Value == Undefined {
				continue
			}
			item(written == 0)
			out.WriteString(QuoteJS(field.Key))
			out.WriteByte(':')
			if indent != "" {
				out.WriteByte(' ')
			}
			writeJS(out, field.Value, indent, inner)
			written++
		}
		closeWith('}', written > 0)
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sortStrings(keys)
		sortJSKeys(keys)
		object := make(Object, 0, len(keys))
		for _, key := range keys {
			object = append(object, Field{key, v[key]})
		}
		writeJS(out, object, indent, prefix)
	default:
		raw, _ := json.Marshal(v)
		writeJS(out, json.RawMessage(raw), indent, prefix)
	}
}

func sortStrings(keys []string) { sort.Strings(keys) }

func writeJSNumber(out *strings.Builder, f float64) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		out.WriteString("null")
		return
	}
	out.WriteString(FormatJSNumber(f))
}
