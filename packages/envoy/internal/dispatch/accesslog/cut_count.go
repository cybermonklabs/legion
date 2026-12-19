package accesslog

import (
	"cmp"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CutRequestLine is what a count of the reads served at a cut reads off one request line
// (ParseCutRequestLine): the time the line was written, the request's method and route, the
// status the line names, and where the request's cut came from.
type CutRequestLine struct {
	Time   time.Time
	Method string
	Route  string
	Status int
	// Cut is the line's cut: "as_of" or "token" (CutSource), or "" for a request served at no
	// cut, whose line carries no cut field.
	Cut string
}

// cutLineKeys are the fields ParseCutRequestLine reads, by their place in its seen fields: the cut
// last, the one of them a request line leaves out.
var cutLineKeys = [...]string{slog.TimeKey, slog.MessageKey, "method", "route", "status", "cut"}

// ParseCutRequestLine reads line, one line of the log as the server's default logger writes it
// (slog's text handler, which cmd/dispatch installs), without its newline. Such a line is a run of
// key=value fields one space apart, and a value that is empty or holds a space, an =, a " or a
// control byte is written quoted, with Go's escapes. Each value is read whole: a quoted value is
// read to its closing quote and unquoted, so the text a caller wrote, such as a user agent of
// `probe cut=as_of decoy`, is never read as a field of the line. It answers the fields the
// request line writes at its top level (recorder.write) that a count of the reads at a cut needs.
// It is false for a line whose msg is not Message, for a line that is not such a run of fields,
// for one that names a field it reads twice or lacks the time, the method, the route or the
// status, and for a cut that is neither as_of nor token.
func ParseCutRequestLine(line string) (CutRequestLine, bool) {
	var parsed CutRequestLine
	var message string
	var seen [len(cutLineKeys)]bool
	for rest := line; rest != ""; {
		key, value, next, ok := nextField(rest)
		if !ok {
			return CutRequestLine{}, false
		}
		rest = next
		place := slices.Index(cutLineKeys[:], key)
		if place < 0 {
			continue
		}
		if seen[place] {
			return CutRequestLine{}, false
		}
		seen[place] = true
		switch key {
		case slog.TimeKey:
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return CutRequestLine{}, false
			}
			parsed.Time = at
		case slog.MessageKey:
			message = value
		case "method":
			parsed.Method = value
		case "route":
			parsed.Route = value
		case "status":
			status, err := strconv.Atoi(value)
			if err != nil {
				return CutRequestLine{}, false
			}
			parsed.Status = status
		case "cut":
			if value != CutFromAsOf.word() && value != CutFromToken.word() {
				return CutRequestLine{}, false
			}
			parsed.Cut = value
		}
	}
	// Every field but the cut is on every request line.
	for place := range len(cutLineKeys) - 1 {
		if !seen[place] {
			return CutRequestLine{}, false
		}
	}
	if message != Message {
		return CutRequestLine{}, false
	}
	return parsed, true
}

// nextField reads the first field of rest, a run of fields as slog's text handler writes them:
// its key, its value, unquoted where it was quoted, and the fields after it. It is false where
// rest does not start with such a field: no =, a key that is empty or holds a space or a quote, a
// quoted value that is no Go string literal, or a quoted value that neither a space nor the line's
// end follows.
func nextField(rest string) (key, value, next string, ok bool) {
	key, after, found := strings.Cut(rest, "=")
	if !found || key == "" || strings.ContainsAny(key, ` "`) {
		return "", "", "", false
	}
	if !strings.HasPrefix(after, `"`) {
		value, next, _ = strings.Cut(after, " ")
		return key, value, next, true
	}
	literal, err := strconv.QuotedPrefix(after)
	if err != nil {
		return "", "", "", false
	}
	if value, err = strconv.Unquote(literal); err != nil {
		return "", "", "", false
	}
	next = after[len(literal):]
	if next == "" {
		return key, value, next, true
	}
	if next[0] != ' ' {
		return "", "", "", false
	}
	return key, value, next[1:], true
}

// Refusal reports whether status, a request line's, is a refusal: 400 to 498. A layer inside the
// route's cut gate, or the route's handler, refused a request already served at its cut, so its
// line carries the cut though no read at the cut answered it. Every other status qualifies as a
// read at the cut: below 400, StatusClientClosed (its client closed it while it read) and 5xx.
func Refusal(status int) bool {
	return status >= http.StatusBadRequest && status < StatusClientClosed
}

// CutRow is one row of a CutCount: how many lines it counted of one method, route, cut and status.
type CutRow struct {
	Method string
	Route  string
	Cut    string
	Status int
	Lines  int
}

// cutRowKey is the method, route, cut and status a CutCount counts lines under.
type cutRowKey struct {
	method, route, cut string
	status             int
}

// CutCount counts request lines served at a cut, exactly, per method, route, cut and status, and
// the lines it is given that carry no cut apart. A HEAD line is counted under its own method, in
// rows apart from its route's GET rows, though the server serves HEAD with the route's GET
// handler. Its zero value has counted nothing.
type CutCount struct {
	rows  map[cutRowKey]int
	uncut int
}

// Add counts line under its method, route, cut and status, or, where it carries no cut, among the
// lines at no cut (Uncut).
func (count *CutCount) Add(line CutRequestLine) {
	if line.Cut == "" {
		count.uncut++
		return
	}
	if count.rows == nil {
		count.rows = map[cutRowKey]int{}
	}
	count.rows[cutRowKey{method: line.Method, route: line.Route, cut: line.Cut, status: line.Status}]++
}

// Uncut is how many of the lines Add was given carry no cut.
func (count *CutCount) Uncut() int {
	return count.uncut
}

// Qualifying are the rows whose status is no refusal (Refusal), sorted by route, then method,
// cut and status.
func (count *CutCount) Qualifying() []CutRow {
	return count.rowsWhere(false)
}

// Refused are the rows whose status is a refusal (Refusal), sorted as Qualifying sorts.
func (count *CutCount) Refused() []CutRow {
	return count.rowsWhere(true)
}

// rowsWhere are the rows whose status is a refusal or is none, as refused says, sorted by route,
// then method, cut and status.
func (count *CutCount) rowsWhere(refused bool) []CutRow {
	var rows []CutRow
	for key, lines := range count.rows {
		if Refusal(key.status) == refused {
			rows = append(rows, CutRow{Method: key.method, Route: key.route, Cut: key.cut, Status: key.status, Lines: lines})
		}
	}
	slices.SortFunc(rows, func(a, b CutRow) int {
		return cmp.Or(strings.Compare(a.Route, b.Route), strings.Compare(a.Method, b.Method),
			strings.Compare(a.Cut, b.Cut), cmp.Compare(a.Status, b.Status))
	})
	return rows
}
