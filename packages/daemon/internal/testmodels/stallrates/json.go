package stallrates

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf16"
)

// field is one member of an object.
type field struct {
	key   string
	value any
}

// object is a JSON object that keeps the order of its members. A capture keeps the order GitHub
// answers in, and the summary keeps the order expected.json records, so a capture or a summary
// written again differs from the committed one only where a value differs.
type object []field

func (o object) get(key string) (any, bool) {
	for _, f := range o {
		if f.key == key {
			return f.value, true
		}
	}
	return nil, false
}

func (o object) without(key string) object {
	kept := object{}
	for _, f := range o {
		if f.key != key {
			kept = append(kept, f)
		}
	}
	return kept
}

func (o object) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			out.WriteByte(',')
		}
		key, err := marshalPlain(f.key)
		if err != nil {
			return nil, err
		}
		value, err := marshalPlain(f.value)
		if err != nil {
			return nil, err
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// UnmarshalJSON keeps each member's value as the raw JSON it was read from.
func (o *object) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil {
		return err
	} else if token != json.Delim('{') {
		return fmt.Errorf("want a JSON object, got %v", token)
	}
	fields := object{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		fields = append(fields, field{key: token.(string), value: value})
	}
	*o = fields
	return nil
}

// marshalPlain is json.Marshal without the HTML escapes, which the committed captures do not hold.
func marshalPlain(v any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// capturedJSON writes v in the form the committed captures hold: ASCII, each other character
// escaped, and a space after each comma and colon, or, with an indent, one member a line.
func capturedJSON(v any, indent string) ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if indent != "" {
		encoder.SetIndent("", indent)
	}
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	inString, escaped := false, false
	for _, r := range strings.TrimSuffix(encoded.String(), "\n") {
		if inString {
			switch {
			case escaped:
				escaped = false
			case r == '\\':
				escaped = true
			case r == '"':
				inString = false
			}
			if r > unicode.MaxASCII {
				for _, unit := range utf16.Encode([]rune{r}) {
					fmt.Fprintf(&out, `\u%04x`, unit)
				}
				continue
			}
			out.WriteRune(r)
			continue
		}
		out.WriteRune(r)
		switch r {
		case '"':
			inString = true
		case ',', ':':
			if indent == "" {
				out.WriteByte(' ')
			}
		}
	}
	return out.Bytes(), nil
}

// writeRecords writes records as a JSON array of one record a line, so a new capture's diff reads
// by record.
func writeRecords(path string, records []object) error {
	lines := make([]string, len(records))
	for i, record := range records {
		line, err := capturedJSON(record, "")
		if err != nil {
			return err
		}
		lines[i] = string(line)
	}
	return os.WriteFile(path, []byte("[\n"+strings.Join(lines, ",\n")+"\n]\n"), 0o666)
}

// decodeTree reads data into objects, []any, float64, string, bool and nil, keeping the order of
// each object's members.
func decodeTree(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	value, err := decodeValue(decoder)
	if err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, fmt.Errorf("JSON holds more than one value")
	}
	return value, nil
}

func decodeValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		members := object{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			value, err := decodeValue(decoder)
			if err != nil {
				return nil, err
			}
			members = append(members, field{key: key.(string), value: value})
		}
		_, err := decoder.Token()
		return members, err
	case json.Delim('['):
		items := []any{}
		for decoder.More() {
			item, err := decodeValue(decoder)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err := decoder.Token()
		return items, err
	}
	return token, nil
}

// splitLines splits text at each line break, as a person reads its lines.
func splitLines(text string) []string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// truncate is text's first n characters.
func truncate(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[:n])
}

// tail is text's last n characters.
func tail(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[len(runes)-n:])
}
