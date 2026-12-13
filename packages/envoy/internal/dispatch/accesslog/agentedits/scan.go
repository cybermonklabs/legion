// Package agentedits reads the lines of Dispatch's access log that the agent edit measurement
// counts (`c-edit-cost`). `envoy-dispatch agent-edit-share` reads a day's lines of the serving pods on
// stdin, one line per entry, and this package is what it reads each of them with.
//
// A line is Go's slog text form, the form the pods write: `key=value` fields separated by
// spaces, a value bare where it needs no quoting and quoted as strconv.Quote writes it where it
// does. Of each line this keeps `time`, `msg`, `method`, `route`, `path`, `status`,
// `elapsed_ms`, `caller_kind` and `whole_causes`, and nothing else: every other field - `caller`,
// `credential`, `host`, `address`, `peer` and `user_agent` among them - is passed over by its
// bounds alone, so no value of one is ever read out of the line, let alone kept. The measurement
// needs none of them, and the output of a run names no caller.
//
// A line this cannot read refuses the run: the error names the line's number and nothing of the
// line itself, so a refusal prints no caller either.
package agentedits

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// AgentEditMessage is the `msg` of the line a committed agent edit writes (the plan's section 15,
// H13), which `agent-edit-share --tally` counts. It keeps of such a line the same fields as of a
// request's: the tally reads its `path` and its `whole_causes`.
const AgentEditMessage = "dispatch: agent edit"

// maxLineBytes bounds a line this reads. A request's line is a few hundred bytes - every
// caller-written field in it is clipped to accesslog.fieldBytes - so a line past this bound is
// not one of Dispatch's, and the read refuses it by its number.
const maxLineBytes = 1 << 20

// The refusals of a line this cannot read. Each names what the line breaks and no part of the
// line: a line holds callers, addresses and user agents, which no output of the measurement may
// carry.
var (
	errUnkeyedField  = errors.New("a field of the line carries no `=`")
	errUnclosedValue = errors.New("a quoted value of the line is not closed")
	errUnreadValue   = errors.New("a quoted value of the line is not quoted as Go quotes it")
	errTime          = errors.New("the line's time is no RFC 3339 time")
	errStatus        = errors.New("the line's status is no number")
	errElapsed       = errors.New("the line's elapsed_ms is no number")
)

// Line is what the measurement keeps of one line, and all it keeps: the request's end and how
// long it took, what it asked for, how it was answered and which kind of caller asked, and, of an
// agent edit's line, the causes of its whole renders. A field the line does not carry is the zero
// value here.
type Line struct {
	// At is the line's own `time`, which a request's line takes when its handler returns, so a
	// request's span runs from At less Elapsed to At (accesslog.serveLogged).
	At time.Time
	// Message is the line's `msg`: accesslog.Message for a served request, AgentEditMessage for
	// a committed agent edit, and anything else for a line of another kind.
	Message string
	Method  string
	// Route is the route pattern the mux mounted, as the line writes it
	// (`/api/v1/artifacts/{id}/edits`).
	Route string
	// Path is a request line's own path, with its ids, and an agent edit line's path kind
	// (`warm` or `cold`).
	Path string
	// CallerKind is one of accesslog's caller kinds, `session` for an agent's own call.
	CallerKind string
	Status     int
	// ElapsedMS is the line's `elapsed_ms`, how many milliseconds the request took.
	ElapsedMS int64
	// WholeCauses is an agent edit line's `whole_causes`, the causes of its whole renders,
	// comma separated.
	WholeCauses string
}

// Elapsed is how long the request took, the line's `elapsed_ms` as a duration.
func (l Line) Elapsed() time.Duration {
	return time.Duration(l.ElapsedMS) * time.Millisecond
}

// Read scans each line of r in order and hands what it keeps of it to each. A blank line is
// passed over. A line that cannot be read stops the read with an error naming that line's number,
// counted from one over every line of r, blank lines among them, and naming nothing of the line.
func Read(r io.Reader, each func(Line)) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), maxLineBytes)
	number := 0
	for lines.Scan() {
		number++
		text := strings.TrimRight(lines.Text(), "\r")
		if strings.TrimSpace(text) == "" {
			continue
		}
		line, err := Scan(text)
		if err != nil {
			return fmt.Errorf("line %d: %w", number, err)
		}
		each(line)
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read line %d: %w", number+1, err)
	}
	return nil
}

// Scan is what this keeps of one line (Line), or the refusal of a line it cannot read. It reads
// the value of a field it keeps and no other: a field it does not keep is passed over by its
// bounds, so its value is never read out of the line.
func Scan(text string) (Line, error) {
	var line Line
	for at := 0; at < len(text); {
		if text[at] == ' ' {
			at++
			continue
		}
		equals := strings.IndexByte(text[at:], '=')
		if equals < 0 {
			return Line{}, errUnkeyedField
		}
		key := text[at : at+equals]
		at += equals + 1
		end, quoted, err := valueEnd(text, at)
		if err != nil {
			return Line{}, err
		}
		if kept(key) {
			value := text[at:end]
			if quoted {
				if value, err = strconv.Unquote(value); err != nil {
					return Line{}, errUnreadValue
				}
			}
			if err := line.keep(key, value); err != nil {
				return Line{}, err
			}
		}
		at = end
	}
	return line, nil
}

// kept reports whether the measurement keeps the field key names. Every other field is passed
// over unread.
func kept(key string) bool {
	switch key {
	case "time", "msg", "method", "route", "path", "status", "elapsed_ms", "caller_kind", "whole_causes":
		return true
	}
	return false
}

// keep takes the value of one kept field, or refuses a value its field cannot hold.
func (l *Line) keep(key, value string) error {
	var err error
	switch key {
	case "time":
		if l.At, err = time.Parse(time.RFC3339, value); err != nil {
			return errTime
		}
	case "msg":
		l.Message = strings.Clone(value)
	case "method":
		l.Method = strings.Clone(value)
	case "route":
		l.Route = strings.Clone(value)
	case "path":
		l.Path = strings.Clone(value)
	case "status":
		if l.Status, err = strconv.Atoi(value); err != nil {
			return errStatus
		}
	case "elapsed_ms":
		if l.ElapsedMS, err = strconv.ParseInt(value, 10, 64); err != nil {
			return errElapsed
		}
	case "caller_kind":
		l.CallerKind = strings.Clone(value)
	case "whole_causes":
		l.WholeCauses = strings.Clone(value)
	}
	return nil
}

// valueEnd is where the value starting at at ends, one past its last byte, and whether it is
// quoted. A quoted value ends at its closing quote, passing over an escaped one; a bare value
// ends at the next space or at the line's end. A quoted value with no closing quote - a line cut
// in the middle of one - is refused.
func valueEnd(text string, at int) (end int, quoted bool, err error) {
	if at < len(text) && text[at] == '"' {
		for i := at + 1; i < len(text); i++ {
			switch text[i] {
			case '\\':
				i++
			case '"':
				return i + 1, true, nil
			}
		}
		return 0, false, errUnclosedValue
	}
	if space := strings.IndexByte(text[at:], ' '); space >= 0 {
		return at + space, false, nil
	}
	return len(text), false, nil
}
