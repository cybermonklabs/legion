package dispatchlog

import (
	"encoding/json/jsontext"
	"fmt"
	"iter"
	"strconv"
	"strings"
)

// ServerLines is each complete line of a server process's output in one of three forms, in order:
// slog's text form (TextLine), a JSON object with a string level and msg (slog's JSON form), or a
// JSON object with a string severity and message (the Cloud form). The server's default logger
// writes slog's text and its writers with handlers of their own write slog's JSON, so a reader of
// the server's own lines takes every form. It passes over every other line, and over a last line
// with no newline, which the process may still be writing. It holds a JSON line to its level and
// message keys alone, not to the whole of CloudLine's or SlogJSONLine's form, so a reader that
// judges a line's time finds a line whose time is missing or wrong and judges it rather than
// passing it over.
func ServerLines(output string) []Line {
	return serverLines(output, true)
}

// ServerLinesEitherForm is ServerLines for a reader of the lines of a build other than this
// tree's: it reads every form a build of the server writes.
func ServerLinesEitherForm(output string) []Line {
	return serverLines(output, true)
}

func serverLines(output string, everyForm bool) []Line {
	end := strings.LastIndexByte(output, '\n')
	if end < 0 {
		return nil
	}
	var lines []Line
	for raw := range strings.SplitSeq(output[:end], "\n") {
		var read Line
		var err error
		if strings.HasPrefix(raw, "{") {
			if read, err = readJSON(raw, "severity", "message", cloudKeys); err != nil && everyForm {
				read, err = readJSON(raw, "level", "msg", slogKeys)
			}
		} else if everyForm {
			read, err = TextLine(raw)
		} else {
			continue
		}
		if err == nil {
			lines = append(lines, read)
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

func serverLine(raw string) (Line, bool) {
	if strings.HasPrefix(raw, "{") {
		if line, err := readJSON(raw, "severity", "message", cloudKeys); err == nil {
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

// HasRawMessage reports whether raw carries message as its exact message field in slog's text form,
// slog's JSON form, or the Cloud JSON form, even when the line does not parse whole.
func HasRawMessage(raw, message string) bool {
	if strings.HasPrefix(raw, "{") {
		return hasJSONStringMember(raw, "message", message) || hasJSONStringMember(raw, "msg", message)
	}
	return hasTextField(raw, "msg", message)
}

// HasRawField reports whether raw carries key with exact string value in slog's text form or a JSON
// log form, even when the line does not parse whole.
func HasRawField(raw, key, value string) bool {
	if strings.HasPrefix(raw, "{") {
		return hasJSONStringMember(raw, key, value)
	}
	return hasTextField(raw, key, value)
}

func hasTextField(raw, key, value string) bool {
	if key == "" {
		return false
	}
	prefix := key + "="
	for rest := raw; ; {
		at := strings.Index(rest, prefix)
		if at < 0 {
			return false
		}
		if at == 0 || rest[at-1] == ' ' {
			after := rest[at+len(prefix):]
			if strings.HasPrefix(after, `"`) {
				if quoted, err := strconv.QuotedPrefix(after); err == nil {
					if unquoted, err := strconv.Unquote(quoted); err == nil && unquoted == value {
						return true
					}
				}
			} else {
				bare, _, _ := strings.Cut(after, " ")
				if bare == value {
					return true
				}
			}
		}
		rest = rest[at+len(prefix):]
	}
}

func hasJSONStringMember(raw, key, value string) bool {
	if key == "" {
		return false
	}
	quotedKey, err := jsontext.AppendQuote(nil, key)
	if err != nil {
		return false
	}
	needle := string(quotedKey)
	for rest := raw; ; {
		at := strings.Index(rest, needle)
		if at < 0 {
			return false
		}
		if at == 0 || rest[at-1] != '\\' {
			after := strings.TrimLeft(rest[at+len(needle):], " \t")
			if strings.HasPrefix(after, ":") {
				after = strings.TrimLeft(after[1:], " \t")
				if strings.HasPrefix(after, `"`) {
					tok, err := jsontext.NewDecoder(strings.NewReader(after)).ReadToken()
					if err == nil && tok.Kind() == '"' && tok.String() == value {
						return true
					}
				}
			}
		}
		rest = rest[at+len(needle):]
	}
}
