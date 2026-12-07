package capacity

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The units of an arrival_driven caller's arrival_mapping (API-contract v18): open_copy_per_hour,
// at most per_unit units of the caller's rate resource for each hour a source of the population
// has a copy open; and cancellation_policy, whose calls the replay's cancellation policy plays.
const (
	UnitOpenCopyPerHour    = "open_copy_per_hour"
	UnitCancellationPolicy = "cancellation_policy"
)

// ModelEnvelope is the model an open_copy_per_hour caller's target-load count rests on, in
// API-contract v18's words: the statement of that caller's entry in the stream's mode report,
// which is a model and never a measured bound.
const ModelEnvelope = "each open copy makes calls at no more than per_unit per hour of its open time at every moment it is open, whatever its age, identity or lifetime"

// arrivalMappingKeys are the eight members every arrival_mapping holds.
var arrivalMappingKeys = []string{"basis", "content_creating_per_unit", "evidence_ref", "observed_resource_units", "observed_units", "per_unit", "unit", "window_seconds"}

// ArrivalMapping is an arrival_driven caller's target-load mapping (API-contract v18's type
// table): its unit; with open_copy_per_hour, its observation windows' length in seconds, per_unit
// and content_creating_per_unit in millionths (each a decimal string of exactly six places; the
// content rate nil where it is null, unknown content), and the population's open copy-seconds and
// the caller's units in the recorded week; with cancellation_policy, those five are explicit nulls;
// its basis and its evidence. Problem is why the mapping is malformed, "" where it is well formed:
// a missing member, or one that breaks a type or range rule, is no refusal of the manifest, and
// makes that budget's target-load verdict incomplete, naming the caller. A member the type table
// does not name refuses the manifest.
type ArrivalMapping struct {
	Unit                   string
	WindowSeconds          int64
	PerUnit                int64
	ContentCreatingPerUnit *int64
	ObservedUnits          int64
	ObservedResourceUnits  int64
	Basis                  string
	EvidenceRef            *EvidenceRef
	Problem                string
}

// UnmarshalJSON reads a mapping: an unknown member is an error, and every other fault is the
// mapping's Problem.
func (m *ArrivalMapping) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		*m = ArrivalMapping{Problem: "its arrival_mapping is no JSON object"}
		return nil
	}
	for name := range members {
		if !slices.Contains(arrivalMappingKeys, name) {
			return fmt.Errorf("arrival_mapping has the member %q, which API-contract v18's type table does not name", name)
		}
	}
	*m = ArrivalMapping{}
	m.Problem = m.read(members)
	return nil
}

// six is a decimal string of exactly six places; integer a JSON integer of 0 or more.
var (
	six     = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})\.([0-9]{6})$`)
	integer = regexp.MustCompile(`^(0|[1-9][0-9]{0,17})$`)
)

// read fills the mapping from its members and answers its problem, "" for none.
func (m *ArrivalMapping) read(members map[string]json.RawMessage) string {
	for _, name := range arrivalMappingKeys {
		if _, held := members[name]; !held {
			return "its arrival_mapping lacks " + name
		}
	}
	null := func(name string) bool { return strings.TrimSpace(string(members[name])) == "null" }
	text := func(name string) (string, bool) {
		var s string
		return s, json.Unmarshal(members[name], &s) == nil && !null(name)
	}
	whole := func(name string) (int64, bool) {
		n, err := strconv.ParseInt(strings.TrimSpace(string(members[name])), 10, 64)
		return n, err == nil && integer.MatchString(strings.TrimSpace(string(members[name])))
	}
	millionths := func(name string) (int64, bool) {
		s, ok := text(name)
		parts := six.FindStringSubmatch(s)
		if !ok || parts == nil {
			return 0, false
		}
		units, _ := strconv.ParseInt(parts[1], 10, 64)
		fraction, _ := strconv.ParseInt(parts[2], 10, 64)
		return units*1_000_000 + fraction, true
	}
	unit, ok := text("unit")
	if !ok || unit != UnitOpenCopyPerHour && unit != UnitCancellationPolicy {
		return fmt.Sprintf("its arrival_mapping's unit %s is neither %s nor %s", members["unit"], UnitOpenCopyPerHour, UnitCancellationPolicy)
	}
	m.Unit = unit
	if m.Basis, ok = text("basis"); !ok || m.Basis == "" {
		return "its arrival_mapping's basis is no non-empty string"
	}
	var ref EvidenceRef
	if null("evidence_ref") || jsonv2.Unmarshal(members["evidence_ref"], &ref, jsonv2.RejectUnknownMembers(true)) != nil ||
		requireMembers("arrival_mapping.evidence_ref", members["evidence_ref"], reflect.TypeFor[EvidenceRef]()) != nil || ref.check() != nil {
		return "its arrival_mapping's evidence_ref is not in the form API-contract v18 gives every evidence_ref"
	}
	m.EvidenceRef = &ref
	rates := []string{"window_seconds", "per_unit", "content_creating_per_unit", "observed_units", "observed_resource_units"}
	if unit == UnitCancellationPolicy {
		for _, name := range rates {
			if !null(name) {
				return fmt.Sprintf("its arrival_mapping is of unit %s, and its %s is %s, not the explicit null that unit takes", unit, name, members[name])
			}
		}
		return ""
	}
	if m.WindowSeconds, ok = whole("window_seconds"); !ok || m.WindowSeconds < 1 {
		return fmt.Sprintf("its arrival_mapping's window_seconds %s is no positive integer", members["window_seconds"])
	}
	if m.PerUnit, ok = millionths("per_unit"); !ok {
		return fmt.Sprintf("its arrival_mapping's per_unit %s is no decimal string of exactly six places", members["per_unit"])
	}
	if !null("content_creating_per_unit") {
		content, ok := millionths("content_creating_per_unit")
		if !ok || content > m.PerUnit {
			return fmt.Sprintf("its arrival_mapping's content_creating_per_unit %s is no decimal string of exactly six places from 0 to per_unit", members["content_creating_per_unit"])
		}
		m.ContentCreatingPerUnit = &content
	}
	for _, field := range []struct {
		name string
		to   *int64
	}{{"observed_units", &m.ObservedUnits}, {"observed_resource_units", &m.ObservedResourceUnits}} {
		if *field.to, ok = whole(field.name); !ok {
			return fmt.Sprintf("its arrival_mapping's %s %s is no integer of 0 or more", field.name, members[field.name])
		}
	}
	return ""
}

// Population is the frozen census a modeled caller's target-load count reads, as the replay plays
// it: each copy, and m, the highest number of copies the ready-arrival manifest gives any one
// source.
type Population struct {
	Copies       []PopulationCopy
	Multiplicity int64
}

// PopulationCopy is one copy of the population: its source pull request, its ready_arrival (before
// the span for a carry-in copy of opening_snapshot, which is open from the span's start), and its
// one terminal copy_outcome, the zero time where it is open at the evaluation boundary.
type PopulationCopy struct {
	Source       string
	ReadyAt, End time.Time
}

// openSpan is one copy open over [from, to), by its source's index.
type openSpan struct {
	source   int
	from, to time.Time
}

// openSpans is each copy of p open inside [from, end): a carry-in copy from from, and a copy open at
// the boundary to end; in order of their opening.
func (p Population) openSpans(from, end time.Time) ([]openSpan, int) {
	sources := map[string]int{}
	var out []openSpan
	for _, c := range p.Copies {
		to := end
		if !c.End.IsZero() && c.End.Before(end) {
			to = c.End
		}
		open := maxInstant(c.ReadyAt, from)
		if !open.Before(to) {
			continue
		}
		i, held := sources[c.Source]
		if !held {
			i = len(sources)
			sources[c.Source] = i
		}
		out = append(out, openSpan{source: i, from: open, to: to})
	}
	slices.SortFunc(out, func(a, b openSpan) int { return a.from.Compare(b.from) })
	return out, len(sources)
}

// openTerm is one open_copy_per_hour caller's count in a budget: its rate toward the primary limit
// and toward the content limits, in millionths of a unit per open copy-hour times m (the content
// rate nil where it is unknown), and its window w by which each interval is widened on each side.
type openTerm struct {
	rate        int64
	contentRate *int64
	widen       time.Duration
}

// modeledScale is the denominator of a modeled count: a rate in millionths of a unit per hour
// times an open time in nanoseconds.
var modeledScale = new(big.Int).Mul(big.NewInt(1_000_000), big.NewInt(int64(time.Hour)))

// openCounter counts a term's open source-time over a window as its starts rise: the sum, over the
// population's sources, of the longest time any one copy of the source is open within
// [t − w, t + length + w). Spans are added once the window reaches them and dropped once it has
// passed them, so a sweep over rising starts reads each span a bounded number of times.
type openCounter struct {
	spans   []openSpan
	next    int
	active  []openSpan
	longest []time.Duration
	touched []int
	widen   time.Duration
	length  time.Duration
}

func newOpenCounter(spans []openSpan, sources int, widen, length time.Duration) *openCounter {
	return &openCounter{spans: spans, longest: make([]time.Duration, sources), widen: widen, length: length}
}

// at is the open source-time of the window starting at t; t never falls between two calls.
func (c *openCounter) at(t time.Time) time.Duration {
	lo, hi := t.Add(-c.widen), t.Add(c.length+c.widen)
	for c.next < len(c.spans) && c.spans[c.next].from.Before(hi) {
		c.active = append(c.active, c.spans[c.next])
		c.next++
	}
	c.active = slices.DeleteFunc(c.active, func(s openSpan) bool { return !s.to.After(lo) })
	for _, s := range c.active {
		open := minInstant(s.to, hi).Sub(maxInstant(s.from, lo))
		if open <= 0 {
			continue
		}
		if c.longest[s.source] == 0 {
			c.touched = append(c.touched, s.source)
		}
		c.longest[s.source] = max(c.longest[s.source], open)
	}
	var sum time.Duration
	for _, i := range c.touched {
		sum += c.longest[i]
		c.longest[i] = 0
	}
	c.touched = c.touched[:0]
	return sum
}

// breakpoints are the window starts at which the term's open source-time changes slope: for each
// span [a, b), a − length − w, b − length − w, a + w and b + w. Between two of them it is a sum of
// maxima of linear functions, so convex, and highest at an end.
func (c *openCounter) breakpoints() []time.Time {
	var out []time.Time
	for _, s := range c.spans {
		out = append(out, s.from.Add(-c.length-c.widen), s.to.Add(-c.length-c.widen), s.from.Add(c.widen), s.to.Add(c.widen))
	}
	return out
}
