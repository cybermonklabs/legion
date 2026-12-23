package dispatchlog

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
)

// ServerLines is each complete line of a server process's output in one of three forms, in order:
// slog's text form (TextLine), a JSON object with a string level and msg (slog's JSON form), or a
// JSON object with a string severity and message (the Cloud form). The server's default logger
// writes slog's text and its writers with handlers of their own write slog's JSON, so a reader of
// the server's own lines takes every form. A line's Level is as its form writes it: WARN in slog's
// forms, WARNING in the Cloud form. It passes over every other line, and over a last line with no
// newline, which the process may still be writing. It holds a JSON line to its level and message
// keys alone, not to the whole of CloudLine's or SlogJSONLine's form, so a reader that judges a
// line's time finds a line whose time is missing or wrong and judges it rather than passing it over.
func ServerLines(output string) []Line {
	end := strings.LastIndexByte(output, '\n')
	if end < 0 {
		return nil
	}
	var lines []Line
	for raw := range strings.SplitSeq(output[:end], "\n") {
		var read Line
		var err error
		if strings.HasPrefix(raw, "{") {
			if read, err = readJSON(raw, "severity", "message", cloudKeys); err != nil {
				read, err = readJSON(raw, "level", "msg", slogKeys)
			}
		} else {
			read, err = TextLine(raw)
		}
		if err == nil {
			lines = append(lines, read)
		}
	}
	return lines
}

// ServerLinesEitherForm is ServerLines, for a reader of the lines of a build other than this tree's,
// which can write any of the three forms.
func ServerLinesEitherForm(output string) []Line {
	return ServerLines(output)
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

// WithoutCloudLines is text with each line CloudLine reads cut out with its newline, wherever the
// line begins. A process's stderr takes each line logging.NewCloudHandler writes in one write, so
// such a line can land between two writes another writer of the stream makes of a line of its
// own, as the runtime does of a collection's line under GODEBUG=gctrace=1. A Cloud line escapes
// each newline in its values, so it runs from its { to the stream's next newline.
func WithoutCloudLines(text string) string {
	var kept strings.Builder
	start, scan := 0, 0
	for scan < len(text) {
		at := strings.IndexByte(text[scan:], '{')
		if at < 0 {
			break
		}
		at += scan
		length := strings.IndexByte(text[at:], '\n')
		if length < 0 {
			break
		}
		if _, err := CloudMembers(text[at : at+length]); err != nil {
			scan = at + 1
			continue
		}
		kept.WriteString(text[start:at])
		start = at + length + 1
		scan = start
	}
	if start == 0 {
		return text
	}
	kept.WriteString(text[start:])
	return kept.String()
}
