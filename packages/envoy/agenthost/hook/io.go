package hook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
)

const withheld = "<withheld>"

const scrubRun = 10

// Held is the set of secrets that one hook run holds, so that nothing it prints shows one: each
// run of ten characters of a held value is withheld wherever it appears.
type Held struct {
	mu      sync.Mutex
	values  map[string]bool
	windows map[string]bool
}

// Hold adds value to the secrets that the run withholds. A value shorter than ten characters is not
// held.
func (h *Held) Hold(value string) string {
	if len(value) < scrubRun {
		return value
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.values == nil {
		h.values = map[string]bool{}
		h.windows = map[string]bool{}
	}
	if h.values[value] {
		return value
	}
	h.values[value] = true
	for at := 0; at+scrubRun <= len(value); at++ {
		h.windows[value[at:at+scrubRun]] = true
	}
	return value
}

// Scrub is text with each held secret withheld.
func (h *Held) Scrub(text string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.windows) == 0 || len(text) < scrubRun {
		return text
	}
	type span struct{ start, end int }
	var spans []span
	for at := 0; at+scrubRun <= len(text); at++ {
		if !h.windows[text[at:at+scrubRun]] {
			continue
		}
		end := at + scrubRun
		if n := len(spans); n > 0 && at <= spans[n-1].end {
			spans[n-1].end = end
		} else {
			spans = append(spans, span{at, end})
		}
	}
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	from := 0
	for _, s := range spans {
		out.WriteString(text[from:s.start])
		out.WriteString(withheld)
		from = s.end
	}
	out.WriteString(text[from:])
	return out.String()
}

type scrubbing struct {
	held *Held
	w    io.Writer
}

func (s scrubbing) Write(p []byte) (int, error) {
	text := s.held.Scrub(string(p))
	if _, err := io.WriteString(s.w, text); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Out writes text to stdout with held secrets withheld.
func (r *Run) Out(text string) {
	_, _ = io.WriteString(scrubbing{&r.Held, r.Stdout}, text)
}

// Outf formats to stdout with held secrets withheld.
func (r *Run) Outf(format string, args ...any) { r.Out(fmt.Sprintf(format, args...)) }

// Err writes text to stderr with held secrets withheld.
func (r *Run) Err(text string) {
	_, _ = io.WriteString(scrubbing{&r.Held, r.Stderr}, text)
}

// Warnf writes one line "envoy: <text>" to stderr, as the plugins' hooks report a failure they
// carry on after.
func (r *Run) Warnf(format string, args ...any) {
	r.Err("envoy: " + fmt.Sprintf(format, args...) + "\n")
}

// ReadStdin reads the host's whole input once.
func (r *Run) ReadStdin() ([]byte, error) {
	if r.stdin != nil {
		return r.stdin, nil
	}
	raw, err := io.ReadAll(r.Stdin)
	if err != nil {
		return nil, err
	}
	r.stdin = raw
	return raw, nil
}

// MessageFor is an error's text as the plugins print it, with held secrets withheld by the caller's
// writer.
func MessageFor(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ParseJSON decodes raw as JSON.parse does, with JSON.parse's messages for the common failures. An
// object comes back as map[string]json.RawMessage, with the last of repeated keys, and an array as
// []json.RawMessage; other values as string, float64, bool or nil.
func ParseJSON(raw []byte) (any, error) {
	trimmed := bytes.TrimFunc(raw, unicode.IsSpace)
	if len(trimmed) == 0 {
		return nil, errors.New("JSON Parse error: Unexpected EOF")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	var value json.RawMessage
	if err := decoder.Decode(&value); err != nil {
		return nil, jsonParseError(trimmed, err)
	}
	if decoder.More() {
		return nil, errors.New("JSON Parse error: Unable to parse JSON string")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("JSON Parse error: Unable to parse JSON string")
	}
	return decodeShallow(value)
}

func decodeShallow(value json.RawMessage) (any, error) {
	trimmed := bytes.TrimFunc(value, unicode.IsSpace)
	switch {
	case len(trimmed) > 0 && trimmed[0] == '{':
		var object map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &object); err != nil {
			return nil, err
		}
		return object, nil
	case len(trimmed) > 0 && trimmed[0] == '[':
		var array []json.RawMessage
		if err := json.Unmarshal(trimmed, &array); err != nil {
			return nil, err
		}
		return array, nil
	default:
		var scalar any
		if err := json.Unmarshal(trimmed, &scalar); err != nil {
			return nil, err
		}
		return scalar, nil
	}
}

func jsonParseError(raw []byte, err error) error {
	var syntax *json.SyntaxError
	if errors.Is(err, io.ErrUnexpectedEOF) || (errors.As(err, &syntax) && strings.Contains(syntax.Error(), "unexpected end")) {
		if bytes.Count(raw, []byte(`"`))%2 == 1 {
			return errors.New("JSON Parse error: Unterminated string")
		}
		if raw[0] == '{' && !bytes.Contains(raw, []byte(":")) {
			return errors.New("JSON Parse error: Expected '}'")
		}
		return errors.New("JSON Parse error: Unexpected EOF")
	}
	if r := raw[0]; (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
		end := 0
		for end < len(raw) && ((raw[end] >= 'a' && raw[end] <= 'z') || (raw[end] >= 'A' && raw[end] <= 'Z') || (raw[end] >= '0' && raw[end] <= '9') || raw[end] == '_' || raw[end] == '$') {
			end++
		}
		return fmt.Errorf("JSON Parse error: Unexpected identifier %q", string(raw[:end]))
	}
	if raw[0] == '{' {
		return errors.New("JSON Parse error: Expected '}'")
	}
	return errors.New("JSON Parse error: Unable to parse JSON string")
}

// JSONString is raw as a string when it is a JSON string.
func JSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimFunc(raw, unicode.IsSpace)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err != nil {
		return "", false
	}
	return text, true
}

// JSONIsNull is whether raw is JSON null.
func JSONIsNull(raw json.RawMessage) bool {
	return string(bytes.TrimFunc(raw, unicode.IsSpace)) == "null"
}
