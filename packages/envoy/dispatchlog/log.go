package dispatchlog

import (
	"encoding/json/jsontext"
	"fmt"
	"iter"
	"strings"
)

// ServerLines is each complete line of a server process's output in the Cloud form's keys, in
// order: one JSON object that names each member once, with a string severity and a string message.
// It passes over every other line, slog's text and slog's JSON among them, and over a last line
// with no newline, which the process may still be writing. It holds a line to those two keys
// alone, not to the whole of CloudLine's form, so a reader that judges a line's time finds a line
// whose time is missing or wrong and judges it rather than passing it over.
func ServerLines(output string) []Line {
	return completeLines(output, cloudServerLine)
}

// ServerLinesEitherForm is ServerLines for a reader of a log that an older build may have written:
// it also reads each line in slog's text form (TextLine) and each JSON object with a string level
// and msg, slog's JSON form.
func ServerLinesEitherForm(output string) []Line {
	return completeLines(output, serverLine)
}

func completeLines(output string, read func(string) (Line, bool)) []Line {
	end := strings.LastIndexByte(output, '\n')
	if end < 0 {
		return nil
	}
	var lines []Line
	for raw := range strings.SplitSeq(output[:end], "\n") {
		if line, ok := read(raw); ok {
			lines = append(lines, line)
		}
	}
	return lines
}

var (
	cloudKeys = stringMembers("severity", "message")
	slogKeys  = stringMembers("level", "msg")
)

func stringMembers(names ...string) func(map[string]jsontext.Value) error {
	return func(members map[string]jsontext.Value) error {
		for _, name := range names {
			if members[name].Kind() != '"' {
				return fmt.Errorf("no string %s", name)
			}
		}
		return nil
	}
}

// WithoutServerLines is text with each line of the server's log, in any of its three forms, cut
// out with its newline, wherever the line begins: a line TextLine reads, from its time=, and a
// line CloudLine or SlogJSONLine reads, from its {. A process's stderr takes each line a slog
// handler writes in one write, so such a line can land between two writes another writer of the
// stream makes of a line of its own, as the runtime does of a collection's line under
// GODEBUG=gctrace=1. Each form escapes each newline in its values, so a line runs from where it
// begins to the stream's next newline.
func WithoutServerLines(text string) string {
	var kept strings.Builder
	start := 0
	for at, end := range serverLineSpans(text) {
		kept.WriteString(text[start:at])
		start = end + 1
	}
	if start == 0 {
		return text
	}
	kept.WriteString(text[start:])
	return kept.String()
}

// EmbeddedServerLines is each line of the server's log in text, in any of its three forms, read
// wherever it begins, as WithoutServerLines finds it: a line that lands inside another writer's
// line, as one can inside a collection's line under GODEBUG=gctrace=1, is read as well as one that
// begins a line of the stream.
func EmbeddedServerLines(text string) []Line {
	var lines []Line
	for at, end := range serverLineSpans(text) {
		if line, ok := serverLine(text[at:end]); ok {
			lines = append(lines, line)
		}
	}
	return lines
}

func serverLineSpans(text string) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		scan := 0
		for scan < len(text) {
			at := strings.IndexAny(text[scan:], "{t")
			if at < 0 {
				return
			}
			at += scan
			length := strings.IndexByte(text[at:], '\n')
			if length < 0 {
				return
			}
			if !isServerLine(text[at : at+length]) {
				scan = at + 1
				continue
			}
			if !yield(at, at+length) {
				return
			}
			scan = at + length + 1
		}
	}
}

func cloudServerLine(raw string) (Line, bool) {
	line, err := readJSON(raw, "severity", "message", cloudKeys)
	return line, err == nil
}

func serverLine(raw string) (Line, bool) {
	if strings.HasPrefix(raw, "{") {
		if line, ok := cloudServerLine(raw); ok {
			return line, true
		}
		line, err := readJSON(raw, "level", "msg", slogKeys)
		return line, err == nil
	}
	line, err := TextLine(raw)
	return line, err == nil
}

func isServerLine(raw string) bool {
	switch {
	case strings.HasPrefix(raw, "{"):
		members, err := object(raw)
		return err == nil && (cloudLineMembers(members) == nil || slogMembers(members) == nil)
	case strings.HasPrefix(raw, "time="):
		_, err := TextLine(raw)
		return err == nil
	}
	return false
}

// HasRawMessage reports whether raw carries message as its exact message: a JSON member message
// (the Cloud form) or msg (slog's JSON form), or the msg field of slog's text form. It is for a
// line that does not parse whole. It looks where RawField looks, and where the line holds two
// messages it is enough that one of them matches.
func HasRawMessage(raw, message string) bool {
	return hasValue(rawValues(raw, "msg", "message", "msg"), message)
}

// HasRawField reports whether raw carries key with exactly value. It looks where RawField looks,
// and where the line holds key twice it is enough that one of the values matches.
func HasRawField(raw, key, value string) bool {
	return hasValue(rawValues(raw, key, key), value)
}

// RawField is the value of key in what is left of a damaged line: that of a JSON member, a string
// unquoted and a number, true or false as its text, or else that of a text field. It looks for both
// wherever the line begins, since a line that lost its front, or that lies behind another writer's
// partial line, does not begin as its form does. A mention inside another value is not found, and
// neither is a value that the damage cut: a string with no closing quote, or a JSON number that the
// line ends in. The damage can have taken one quote of any other value, so only the quote nearest
// to a bare text field says whether that field lies inside a value. A line that holds key twice
// holds two writers' lines, and nothing says whose value is asked for, so it answers none.
func RawField(raw, key string) (value string, found bool) {
	for each := range rawValues(raw, key, key) {
		if found {
			return "", false
		}
		value, found = each, true
	}
	return value, found
}

func hasValue(values iter.Seq[string], want string) bool {
	for value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func rawValues(raw, field string, members ...string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, member := range members {
			name := `"` + member + `"`
			for at := range indexes(raw, name) {
				if at > 0 && raw[at-1] == '\\' {
					continue
				}
				if value, ok := memberValue(raw[at+len(name):]); ok && !yield(value) {
					return
				}
			}
		}
		for at := range indexes(raw, field+"=") {
			start := at + len(field) + 1
			if at > 0 && raw[at-1] != ' ' || insideQuotes(raw, start) {
				continue
			}
			if value, _, err := TextValue(raw[start:], " "); err == nil && !yield(value) {
				return
			}
		}
	}
}

func indexes(raw, part string) iter.Seq[int] {
	return func(yield func(int) bool) {
		for start := 0; ; {
			at := strings.Index(raw[start:], part)
			if at < 0 || !yield(start+at) {
				return
			}
			start += at + len(part)
		}
	}
}

func memberValue(after string) (string, bool) {
	after, found := strings.CutPrefix(strings.TrimLeft(after, " \t"), ":")
	if !found {
		return "", false
	}
	decoder := jsontext.NewDecoder(strings.NewReader(after))
	token, err := decoder.ReadToken()
	if err != nil {
		return "", false
	}
	switch token.Kind() {
	case '"', 't', 'f':
		return token.String(), true
	case '0':
		return token.String(), decoder.InputOffset() < int64(len(after))
	}
	return "", false
}

func insideQuotes(raw string, start int) bool {
	inside := false
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			opens := i > 0 && strings.IndexByte("=:{", raw[i-1]) >= 0
			if i >= start {
				return !opens
			}
			inside = opens
		}
	}
	return inside
}
