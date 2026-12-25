package dispatchlog

import (
	"fmt"
	"strconv"
	"strings"
)

var textOpening = []string{"time", "level", "msg"}

// TextLine reads raw, one line without its newline, as slog's text handler writes a line:
// space-separated key=value fields, from time=, level= and msg= on, each value bare up to the next
// space or a double-quoted Go string literal, read whole and unquoted, and no key twice. A refusal
// names the field it refuses, and the Line that comes with it holds the fields before that one,
// so a reader can keep what a line cut short or garbled still says.
//
// It walks the line as the sequence of fields it is, rather than searching it for "key=", because
// a value is chosen by whoever logged it and can hold that text: a client whose application_name
// is "database=dispatch_test_ab backfill" would otherwise be read as the line's database field.
// A quoted value is keyed on a double quote, the one quote slog writes: a backquote is in slog's
// safe set, so a value that opens with one is written bare, and read as the raw string literal it
// opens it would run across whole fields to the next backquote. A value that opens with a double
// quote and is no literal, or a literal that runs into the next field, is no line slog writes. A
// key written twice, as an attribute named msg is, is refused rather than read with one of its
// two values.
func TextLine(raw string) (Line, error) {
	read := Line{Attrs: map[string]any{}, Raw: raw}
	for field, rest := 0, raw; ; field++ {
		if rest == "" {
			if field < len(textOpening) {
				return read, fmt.Errorf("it ends before its %s=", textOpening[field])
			}
			return read, nil
		}
		key, after, found := strings.Cut(rest, "=")
		if !found || key == "" || strings.ContainsAny(key, " \"") {
			word, _, _ := strings.Cut(rest, " ")
			return read, fmt.Errorf("%q is no key=value field", clip(word))
		}
		if field < len(textOpening) && key != textOpening[field] {
			return read, fmt.Errorf("it has %s= where slog's text form has %s=", key, textOpening[field])
		}
		if _, duplicate := read.Attrs[key]; duplicate || field >= len(textOpening) && (key == "level" || key == "msg") {
			return read, fmt.Errorf("field %s comes twice", key)
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				return read, fmt.Errorf("field %s has an unterminated quoted value", key)
			}
			value, _ = strconv.Unquote(quoted)
			after = after[len(quoted):]
			if after != "" && !strings.HasPrefix(after, " ") {
				return read, fmt.Errorf("field %s runs into the next one", key)
			}
			rest = strings.TrimPrefix(after, " ")
		} else {
			value, rest, _ = strings.Cut(after, " ")
		}
		switch key {
		case "level":
			read.Level = cloudSeverity(value)
		case "msg":
			read.Message = value
		default:
			read.Attrs[key] = value
		}
	}
}

func clip(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
