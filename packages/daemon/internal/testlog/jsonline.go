package testlog

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

// ProductionLogger is a logger that writes to w as the daemon's does: slog's JSON handler with the
// daemon's handler options (redact.HandlerOptions, cmd/legion's logger).
func ProductionLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, redact.HandlerOptions(nil)))
}

// JSONLine is one JSON object of the daemon's JSON log, a whole line or a nested value of one: its
// keys in the order written, and the JSON of each value as written.
type JSONLine struct {
	Keys   []string
	Values map[string]json.RawMessage
}

// DecodeJSONLine decodes raw, which must be a JSON object, into its keys in order and the JSON of
// each value. A value written as a quoted string stays a string, so it never passes for the object
// it spells.
func DecodeJSONLine(t testing.TB, raw []byte) JSONLine {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("%s opens with %v (%v), want a JSON object", raw, open, err)
	}
	decoded := JSONLine{Values: map[string]json.RawMessage{}}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			t.Fatalf("read a key of %s: %v", raw, err)
		}
		key, _ := token.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatalf("read the value of %s in %s: %v", key, raw, err)
		}
		decoded.Keys = append(decoded.Keys, key)
		decoded.Values[key] = value
	}
	return decoded
}

// RenderedLine is msg with attrs as production writes it (ProductionLogger), decoded.
func RenderedLine(t testing.TB, msg string, attrs []any) JSONLine {
	t.Helper()
	var buf bytes.Buffer
	ProductionLogger(&buf).Info(msg, attrs...)
	return DecodeJSONLine(t, bytes.TrimSpace(buf.Bytes()))
}

// LoggedLines is each line of logs whose message is one of msgs, decoded, in the order written.
// Every line of logs must be a JSON object.
func LoggedLines(t testing.TB, logs string, msgs ...string) []JSONLine {
	t.Helper()
	var lines []JSONLine
	for text := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		if text == "" {
			continue
		}
		line := DecodeJSONLine(t, []byte(text))
		msg, _ := line.Value(t, slog.MessageKey)
		if got, isText := msg.(string); isText && slices.Contains(msgs, got) {
			lines = append(lines, line)
		}
	}
	return lines
}

// Value is the value of key in l as encoding/json decodes it into an any (an object a map, a list
// a slice, a number a float64), and whether l has the key at all.
func (l JSONLine) Value(t testing.TB, key string) (any, bool) {
	t.Helper()
	raw, ok := l.Values[key]
	if !ok {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s = %s: %v", key, raw, err)
	}
	return v, true
}

// DecodeValue decodes raw, one JSON value, with each number kept as written (json.Number), so a
// number compares exactly, however large it is, and an integer never passes for a float.
func DecodeValue(t testing.TB, raw []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

// Object is the value of key in l, which must be a JSON object, decoded with its keys in order.
func (l JSONLine) Object(t testing.TB, key string) JSONLine {
	t.Helper()
	raw, ok := l.Values[key]
	if !ok {
		t.Fatalf("the line has no %s, want an object", key)
	}
	return DecodeJSONLine(t, raw)
}

// WantKeys fails the test unless l's keys are exactly want, in that order, and no value is null:
// an absent value is a missing key.
func (l JSONLine) WantKeys(t testing.TB, want ...string) {
	t.Helper()
	if !slices.Equal(l.Keys, want) {
		t.Errorf("the keys are %v, want %v", l.Keys, want)
	}
	for key, raw := range l.Values {
		if string(raw) == "null" {
			t.Errorf("%s is written null, want it left out", key)
		}
	}
}

// WantValues fails the test unless l holds each key of want with that value, compared as decoded
// JSON: an object written as a quoted string is a string, never the object it spells.
func (l JSONLine) WantValues(t testing.TB, want map[string]any) {
	t.Helper()
	for key, w := range want {
		got, ok := l.Value(t, key)
		if !ok {
			t.Errorf("the line has no %s, want %v", key, w)
			continue
		}
		if !reflect.DeepEqual(got, w) {
			t.Errorf("%s = %s, want %#v", key, l.Values[key], w)
		}
	}
}

// WantMissing fails the test for each of keys that l holds: an absent value is a missing key.
func (l JSONLine) WantMissing(t testing.TB, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if raw, ok := l.Values[key]; ok {
			t.Errorf("the line names %s %s, want it left out", key, raw)
		}
	}
}

// WantTime fails the test unless l writes key as the moment want, whatever its zone: a time the
// record read back may carry another location than the one written.
func (l JSONLine) WantTime(t testing.TB, key string, want time.Time) {
	t.Helper()
	got, ok := l.Value(t, key)
	text, isText := got.(string)
	if !ok || !isText {
		t.Errorf("%s = %s, want the time %s", key, l.Values[key], want)
		return
	}
	if at, err := time.Parse(time.RFC3339Nano, text); err != nil || !at.Equal(want) {
		t.Errorf("%s = %s (%v), want the time %s", key, text, err, want)
	}
}

// Time is the moment l writes under key, whatever its zone, failing the test where l writes no
// RFC 3339 time there: the JSON handler writes the time of a line (slog.TimeKey) and each
// time.Time a value holds so.
func (l JSONLine) Time(t testing.TB, key string) time.Time {
	t.Helper()
	got, ok := l.Value(t, key)
	text, isText := got.(string)
	if !ok || !isText {
		t.Fatalf("%s = %s, want a time", key, l.Values[key])
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%s = %s, want a time: %v", key, text, err)
	}
	return at
}

// JSONTime is the RFC 3339 text the JSON handler and time.Time's own JSON write for at.
func JSONTime(at time.Time) string { return at.Format(time.RFC3339Nano) }

// JSONStrings is keys as the JSON of a list decodes: [] where keys is nil.
func JSONStrings(keys []string) []any {
	list := make([]any, len(keys))
	for i, key := range keys {
		list[i] = key
	}
	return list
}
