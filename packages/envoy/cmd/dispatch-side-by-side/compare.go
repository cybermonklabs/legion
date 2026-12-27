package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type side int

const (
	base side = iota
	head
)

func (s side) String() string {
	if s == base {
		return "base"
	}
	return "head"
}

type answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// difference is one place where the two servers disagree, charged to the request at index Request
// of the run: Where names the answer's status, a header or a JSON pointer into its body, or a
// table and column, or an event.
type difference struct {
	Request int    `json:"request"`
	Where   string `json:"where"`
	Row     string `json:"row,omitempty"`
	Base    string `json:"base"`
	Head    string `json:"head"`
}

const absent = "(absent)"

// leftOutHeaders are compared on no answer: a clock and a trace name the moment and the process
// that answered, never what the server answered.
var leftOutHeaders = map[string]string{
	"Date":                  "the server's clock at the answer",
	"Traceparent":           "a trace header",
	"Tracestate":            "a trace header",
	"Server-Timing":         "a trace header",
	"X-Request-Id":          "a trace header",
	"X-Cloud-Trace-Context": "a trace header",
}

// derivedHeaders are digests or sizes of the body's bytes, which a matched id or time changes;
// they are compared as the body's own bytes are, so equal where the bodies' bytes are equal.
var derivedHeaders = map[string]string{
	"Etag":           "a digest of the body's bytes: where the bodies differ only by matched ids and times, it is matched as an id",
	"Content-Length": "the size of the body's bytes: where the bodies differ only by matched ids and times, the body's comparison covers it",
}

type window struct{ start, end time.Time }

// comparer holds what the run learns as it compares: the map of the ids each side made, and the
// time each side spent on each request, against which a time each side made is placed. While it
// probes, it learns no pair of ids.
type comparer struct {
	ids     map[string]string
	back    map[string]string
	probing bool
	windows [2][]window
	lag     struct {
		known    bool
		low, top time.Duration
	}
}

func newComparer() *comparer {
	return &comparer{ids: map[string]string{}, back: map[string]string{}}
}

// windowSlack covers the step between the clock that times a request and the database's clock,
// which stamps a row with its transaction's start.
const windowSlack = 50 * time.Millisecond

// window records the span from the send of request at to the end of the settle that follows it, on
// one side.
func (c *comparer) window(s side, at int, start, end time.Time) {
	for len(c.windows[s]) <= at {
		c.windows[s] = append(c.windows[s], window{})
	}
	c.windows[s][at] = window{start: start, end: end}
	if at < len(c.windows[base]) && at < len(c.windows[head]) && !c.windows[base][at].start.IsZero() && !c.windows[head][at].start.IsZero() {
		left, right := c.windows[base][at], c.windows[head][at]
		lag := right.start.Sub(left.start)
		spread := left.end.Sub(left.start) + right.end.Sub(right.start) + time.Second
		low, top := lag-spread, lag+spread
		if !c.lag.known {
			c.lag.known, c.lag.low, c.lag.top = true, low, top
			return
		}
		c.lag.low, c.lag.top = min(c.lag.low, low), max(c.lag.top, top)
	}
}

type placeKind int

const (
	beforeRun placeKind = iota
	during
	between
	beyond
)

type place struct {
	kind placeKind
	at   int
}

func (c *comparer) place(s side, t time.Time) place {
	spans := c.windows[s]
	if len(spans) == 0 || t.Before(spans[0].start.Add(-windowSlack)) {
		return place{kind: beforeRun}
	}
	last := 0
	for k, span := range spans {
		if span.start.IsZero() || t.Before(span.start.Add(-windowSlack)) {
			break
		}
		last = k
	}
	switch {
	case !t.After(spans[last].end.Add(windowSlack)):
		return place{kind: during, at: last}
	case last+1 < len(spans) && !spans[last+1].start.IsZero():
		return place{kind: between, at: last}
	}
	return place{kind: beyond}
}

// sameTime holds a time each side made to have been made at the same step of the run: within the
// same request, or after the same request and before the next. A time past the run, such as an
// expiry, must lie as far ahead of the request that made it on the head as on the base, give or take
// how far apart the two sides ran one request.
func (c *comparer) sameTime(left, right time.Time) bool {
	if left.Equal(right) {
		return true
	}
	l, r := c.place(base, left), c.place(head, right)
	if l.kind != r.kind {
		return false
	}
	switch l.kind {
	case during, between:
		return l.at == r.at
	case beyond:
		step := right.Sub(left)
		return c.lag.known && step >= c.lag.low && step <= c.lag.top
	}
	return false
}

// match holds a value each side made to name the same thing: the first meeting of two values pairs
// them, and each later meeting of either must meet the other. Two equal values pair with each other.
func (c *comparer) match(left, right string) bool {
	paired, known := c.ids[left]
	if known {
		return paired == right
	}
	if _, taken := c.back[right]; taken {
		return false
	}
	if !c.probing {
		c.ids[left], c.back[right] = right, left
	}
	return true
}

var generated = regexp.MustCompile(
	`(?P<time>\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}(?::?\d{2})?))` +
		`|(?P<id>[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}` +
		`|\b[a-z][a-z0-9]{1,15}_[A-Za-z0-9_-]{20,}\b` +
		`|\b[0-9a-f]{32,}\b)`)

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999Z07", "2006-01-02 15:04:05.999999999Z07"}

func parseTime(text string) (time.Time, bool) {
	for _, layout := range timeLayouts {
		if at, err := time.Parse(layout, text); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

type segment struct {
	text string
	kind string
}

func segments(text string) []segment {
	var parts []segment
	at := 0
	timeGroup := generated.SubexpIndex("time")
	for _, found := range generated.FindAllStringSubmatchIndex(text, -1) {
		if found[0] > at {
			parts = append(parts, segment{text: text[at:found[0]]})
		}
		kind := "id"
		if found[2*timeGroup] >= 0 {
			kind = "time"
		}
		parts = append(parts, segment{text: text[found[0]:found[1]], kind: kind})
		at = found[1]
	}
	if at < len(text) {
		parts = append(parts, segment{text: text[at:]})
	}
	return parts
}

// sameString holds two strings to be the same once the ids and times they name are matched. An id
// both strings name alike pairs with itself, so that neither side can later name it for another.
func (c *comparer) sameString(left, right string) bool {
	l, r := segments(left), segments(right)
	if len(l) != len(r) {
		return false
	}
	for k := range l {
		if l[k].kind != r[k].kind {
			return false
		}
		switch l[k].kind {
		case "":
			if l[k].text != r[k].text {
				return false
			}
		case "time":
			lt, lok := parseTime(l[k].text)
			rt, rok := parseTime(r[k].text)
			if !lok || !rok {
				if l[k].text != r[k].text {
					return false
				}
				continue
			}
			if !c.sameTime(lt, rt) {
				return false
			}
		case "id":
			if !c.match(l[k].text, r[k].text) {
				return false
			}
		}
	}
	return true
}

func (c *comparer) answers(at int, left, right answer) []difference {
	var found []difference
	differ := func(where, l, r string) {
		found = append(found, difference{Request: at, Where: where, Base: l, Head: r})
	}
	if left.Status != right.Status {
		differ("status", strconv.Itoa(left.Status), strconv.Itoa(right.Status))
	}
	sameBytes := bytes.Equal(left.Body, right.Body)
	names := map[string]bool{}
	for name := range left.Header {
		names[http.CanonicalHeaderKey(name)] = true
	}
	for name := range right.Header {
		names[http.CanonicalHeaderKey(name)] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if _, out := leftOutHeaders[name]; out {
			continue
		}
		l, lok := left.Header[name]
		r, rok := right.Header[name]
		lt, rt := headerText(l, lok), headerText(r, rok)
		_, derived := derivedHeaders[name]
		switch {
		case !lok || !rok:
			differ("header "+name, lt, rt)
		case derived && sameBytes:
			if lt != rt {
				differ("header "+name, lt, rt)
			}
		case name == "Content-Length":
		case derived:
			if !c.match(lt, rt) {
				differ("header "+name, lt, rt)
			}
		default:
			if !c.sameString(lt, rt) {
				differ("header "+name, lt, rt)
			}
		}
	}
	lv, lerr := decodeJSON(left.Body)
	rv, rerr := decodeJSON(right.Body)
	if lerr != nil || rerr != nil {
		if !c.sameString(string(left.Body), string(right.Body)) {
			differ("body", string(left.Body), string(right.Body))
		}
		return found
	}
	c.values("body ", "", lv, rv, func(where, l, r string) { differ(where, l, r) })
	return found
}

func headerText(values []string, present bool) string {
	if !present {
		return absent
	}
	return strings.Join(values, ", ")
}

func decodeJSON(body []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return value, nil
}

func render(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

func pointerStep(name string) string {
	return "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(name)
}

// values walks two decoded JSON values side by side and reports each place they differ, by its JSON
// pointer after prefix.
func (c *comparer) values(prefix, pointer string, left, right any, differ func(where, l, r string)) {
	where := strings.TrimSpace(prefix + pointer)
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok {
			differ(where, render(left), render(right))
			return
		}
		keys := map[string]bool{}
		for key := range l {
			keys[key] = true
		}
		for key := range r {
			keys[key] = true
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			lv, lok := l[key]
			rv, rok := r[key]
			step := pointer + pointerStep(key)
			switch {
			case !rok:
				differ(prefix+step, render(lv), absent)
			case !lok:
				differ(prefix+step, absent, render(rv))
			default:
				c.values(prefix, step, lv, rv, differ)
			}
		}
	case []any:
		r, ok := right.([]any)
		if !ok {
			differ(where, render(left), render(right))
			return
		}
		for k := range max(len(l), len(r)) {
			step := pointer + "/" + strconv.Itoa(k)
			switch {
			case k >= len(r):
				differ(prefix+step, render(l[k]), absent)
			case k >= len(l):
				differ(prefix+step, absent, render(r[k]))
			default:
				c.values(prefix, step, l[k], r[k], differ)
			}
		}
	case string:
		r, ok := right.(string)
		if !ok || !c.sameString(l, r) {
			differ(where, render(left), render(right))
		}
	default:
		if render(left) != render(right) {
			differ(where, render(left), render(right))
		}
	}
}
