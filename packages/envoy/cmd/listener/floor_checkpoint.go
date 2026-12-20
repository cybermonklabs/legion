package main

// The floor counting's state, as the floor checkpoint (censusstate.FloorKey) carries it: the one
// JSON value the census store holds as the checkpoint's State and writes with its stream identity,
// owner token and commit nonce (docs/architecture.md, "Service durables", "The census bucket").

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// floorStateVersion is the version of the floor counting's state format. A state of a later
// version is errFloorStateUnsupported, never read as an empty state.
const floorStateVersion = 1

var (
	// errFloorStateUnsupported is a state of a format version this build does not read: the
	// listener counts no floor over it, and writes nothing over it.
	errFloorStateUnsupported = errors.New("the floor checkpoint's state is of a later format")
	// errFloorStateMalformed is a state that is no state of any format: it does not parse, names
	// no version, or holds what no state of its version holds.
	errFloorStateMalformed = errors.New("the floor checkpoint's state is no state of its format")
)

// floorState is the floor counting's committed state: the stream sequence through which the census
// holder has read the stream for it, each durable it tracks by its consumer name, and the
// cumulative totals of each fixed `durable` value, which only a commit of the whole state moves.
type floorState struct {
	Version        int       `json:"version"`
	EpochStartedAt time.Time `json:"epoch_started_at"`
	// ReadFrontier is the stream's last sequence when the holder last read the stream for the
	// floor counting: every sequence at or below it was read, as a stored message or a hole.
	ReadFrontier uint64                   `json:"read_frontier"`
	Durables     map[string]*floorDurable `json:"durables,omitempty"`
	// FloorPassed is envoy_service_durable_floor_passed_messages_total by `durable` value, and
	// Uncounted envoy_service_durable_uncounted_total by value and then by reason.
	FloorPassed map[string]uint64            `json:"floor_passed,omitempty"`
	Uncounted   map[string]map[string]uint64 `json:"uncounted,omitempty"`
}

// floorDurable is one tracked durable of a floor-counted value, as the last list read that read
// it, or proved it gone, left it.
type floorDurable struct {
	// Created is the durable's creation time, its generation: another Created on the same name
	// is a durable made again. A zero Created is a generation the state does not know.
	Created time.Time `json:"created"`
	// Filters are the durable's filter subjects, none for a durable that takes the whole stream.
	Filters []string `json:"filters,omitempty"`
	// Frontier is the stream sequence through which every matching message is counted, as
	// floor passed or uncounted; Floor is the acknowledgement floor (AckFloor.Stream) last read.
	Frontier uint64 `json:"frontier"`
	Floor    uint64 `json:"floor"`
	// Start is the durable's starting floor in this epoch, across its generations: the floor at the
	// first read that tracked it, or a lower first floor of a replacement. Its counted range runs
	// unbroken from Start to Frontier, so nothing at or below Start was read for it.
	Start uint64 `json:"start"`
	// Observed is the stream sequence through which Pending holds every stored message above
	// Frontier that matches Filters.
	Observed uint64 `json:"observed"`
	// Below is what a replacement made below the old generation's frontier keeps of the old
	// generation until it has observed through that frontier.
	Below *floorBelow `json:"below,omitempty"`
	// Gone says the server answered that it holds no such consumer (bus.SessionConsumers.
	// ConsumerGone): the state keeps the generation, so a durable made again under the name is
	// told from a floor advance, and it observes nothing more.
	Gone bool `json:"gone,omitempty"`
	// Pending is each matching sequence above Frontier, through Observed, that no floor advance
	// has counted yet, ascending.
	Pending floorRuns `json:"pending,omitempty"`
	// Counted is each sequence above Frontier that a read already counted as uncounted: a hole it
	// counted as unread, and each sequence the bound closed into a span (floorCounter.bound). No
	// later read counts one of them again, as a hole, as floor passed or in a replacement's
	// observation. It may reach above Observed, which a retiring read that its read bound cut short
	// moves back.
	Counted floorSpans `json:"counted,omitempty"`
	// Replacement is the durable made again under the name, while the interval between Frontier
	// and its first floor is not classified whole: Created, Filters and Pending stay the old
	// generation's, by which each read classifies the interval as far as its read frontier
	// reaches, until a committed read frontier passes the first floor and the replacement becomes
	// the generation the state keeps. A recreation interval is so never split across reads.
	Replacement *floorReplacement `json:"replacement,omitempty"`
}

// floorBelow is, of a replacement whose first floor lies below the old generation's frontier, the
// durable's starting floor (floorDurable.Start), the old frontier and the old filters, and whether
// the replacement's filters match what the old ones did not (Wider). Between that starting floor
// and that frontier the earlier generations counted every stored sequence their filters matched and
// every hole they read past, so the replacement counts there only a stored sequence the old filters
// did not match; at or below the starting floor nothing was read for the durable, and the
// replacement counts there as a first read does (floorPlan.belowHoles).
type floorBelow struct {
	Start    uint64   `json:"start"`
	Frontier uint64   `json:"frontier"`
	Filters  []string `json:"filters,omitempty"`
	Wider    bool     `json:"wider,omitempty"`
}

// counted reports whether the old generation of b counted sequence, whose subject is subject.
func (b *floorBelow) counted(sequence uint64, subject string) bool {
	return b != nil && sequence > b.Start && sequence <= b.Frontier && floorMatches(b.Filters, subject)
}

// end is the old frontier of b, through which its rules hold, and 0 where there is none.
func (b *floorBelow) end() uint64 {
	if b == nil {
		return 0
	}
	return b.Frontier
}

// floorReplacement is a durable's replacement generation: its Created, its filters and the floor
// the first list read that met it read, the end of the recreation interval.
type floorReplacement struct {
	Created    time.Time `json:"created"`
	Filters    []string  `json:"filters,omitempty"`
	FirstFloor uint64    `json:"first_floor"`
}

// newFloorState is the state of a new checkpoint epoch: nothing read, nothing tracked, every total
// at 0.
func newFloorState() *floorState {
	return &floorState{Version: floorStateVersion, Durables: map[string]*floorDurable{}, FloorPassed: map[string]uint64{}, Uncounted: map[string]map[string]uint64{}}
}

// clone is a copy of s that shares nothing a proposal changes with s.
func (s *floorState) clone() *floorState {
	next := &floorState{Version: s.Version, EpochStartedAt: s.EpochStartedAt, ReadFrontier: s.ReadFrontier, Durables: make(map[string]*floorDurable, len(s.Durables)), FloorPassed: make(map[string]uint64, len(s.FloorPassed)), Uncounted: make(map[string]map[string]uint64, len(s.Uncounted))}
	for name, durable := range s.Durables {
		copied := *durable
		copied.Filters = slices.Clone(durable.Filters)
		copied.Pending = slices.Clone(durable.Pending)
		copied.Counted = slices.Clone(durable.Counted)
		if durable.Replacement != nil {
			replacement := *durable.Replacement
			replacement.Filters = slices.Clone(replacement.Filters)
			copied.Replacement = &replacement
		}
		if durable.Below != nil {
			below := *durable.Below
			below.Filters = slices.Clone(below.Filters)
			copied.Below = &below
		}
		next.Durables[name] = &copied
	}
	for value, n := range s.FloorPassed {
		next.FloorPassed[value] = n
	}
	for value, reasons := range s.Uncounted {
		next.Uncounted[value] = make(map[string]uint64, len(reasons))
		for reason, n := range reasons {
			next.Uncounted[value][reason] = n
		}
	}
	return next
}

// pending is how many sequences the state's durables hold pending, together.
func (s *floorState) pending() int {
	n := 0
	for _, durable := range s.Durables {
		n += len(durable.Pending)
	}
	return n
}

// held is how much the state's durables hold against the pending bound together: each pending
// sequence, and each span of counted sequences.
func (s *floorState) held() int {
	n := 0
	for _, durable := range s.Durables {
		n += durable.held()
	}
	return n
}

// held is how much the durable holds against the pending bound.
func (d *floorDurable) held() int { return len(d.Pending) + len(d.Counted) }

// addUncounted grows the uncounted total of value and reason by n.
func (s *floorState) addUncounted(value, reason string, n uint64) {
	if n == 0 {
		return
	}
	if s.Uncounted[value] == nil {
		s.Uncounted[value] = map[string]uint64{}
	}
	s.Uncounted[value][reason] += n
}

// addFloorPassed grows the floor-passed total of value by n.
func (s *floorState) addFloorPassed(value string, n uint64) {
	if n != 0 {
		s.FloorPassed[value] += n
	}
}

// encodeFloorState is s as the checkpoint's State holds it.
func encodeFloorState(s *floorState) (json.RawMessage, error) {
	return json.Marshal(s)
}

// decodeFloorState is the state raw holds: its version read alone first, so a later format is
// errFloorStateUnsupported and never a parse error, then the whole value, which holds no member a
// state of this version does not name and nothing after its one object.
func decodeFloorState(raw json.RawMessage) (*floorState, error) {
	var head struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil || head.Version == nil || *head.Version < 1 {
		return nil, fmt.Errorf("%w: it names no format version", errFloorStateMalformed)
	}
	if *head.Version != floorStateVersion {
		return nil, fmt.Errorf("%w: version %d, and this build reads %d", errFloorStateUnsupported, *head.Version, floorStateVersion)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	state := newFloorState()
	if err := decoder.Decode(state); err != nil {
		return nil, fmt.Errorf("%w: %w", errFloorStateMalformed, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: it holds more than one JSON object", errFloorStateMalformed)
	}
	if state.EpochStartedAt.IsZero() {
		return nil, fmt.Errorf("%w: it names no epoch start", errFloorStateMalformed)
	}
	state.EpochStartedAt = state.EpochStartedAt.UTC()
	for name, durable := range state.Durables {
		if durable == nil {
			return nil, fmt.Errorf("%w: the durable %s holds no state", errFloorStateMalformed, name)
		}
		if len(durable.Pending) > 0 && (durable.Pending[0] <= durable.Frontier || durable.Pending[len(durable.Pending)-1] > durable.Observed) {
			return nil, fmt.Errorf("%w: the durable %s holds pending sequences outside (%d, %d]", errFloorStateMalformed, name, durable.Frontier, durable.Observed)
		}
		if len(durable.Counted) > 0 && durable.Counted[0].First <= durable.Frontier {
			return nil, fmt.Errorf("%w: the durable %s holds counted sequences at or below its frontier %d", errFloorStateMalformed, name, durable.Frontier)
		}
		if slices.ContainsFunc(durable.Pending, durable.Counted.contains) {
			return nil, fmt.Errorf("%w: the durable %s holds a sequence both pending and counted", errFloorStateMalformed, name)
		}
		if durable.Start > durable.Frontier {
			return nil, fmt.Errorf("%w: the durable %s starts at %d, past its frontier %d", errFloorStateMalformed, name, durable.Start, durable.Frontier)
		}
		if below := durable.Below; below != nil && (below.Start > below.Frontier || below.Frontier <= durable.Observed) {
			return nil, fmt.Errorf("%w: the durable %s keeps an old generation from %d through %d, which its observation through %d does not lie below", errFloorStateMalformed, name, below.Start, below.Frontier, durable.Observed)
		}
	}
	if state.Durables == nil {
		state.Durables = map[string]*floorDurable{}
	}
	if state.FloorPassed == nil {
		state.FloorPassed = map[string]uint64{}
	}
	if state.Uncounted == nil {
		state.Uncounted = map[string]map[string]uint64{}
	}
	return state, nil
}

// floorRuns is a set of stream sequences, ascending, each once. The checkpoint holds it as
// delta-encoded runs: a flat list of pairs, the gap from the end of the run before (from 0 for the
// first) to the run's first sequence, then how many sequences the run holds. So a durable that
// matches every message, or every other one, holds a long list in few bytes.
type floorRuns []uint64

// MarshalJSON writes the runs of r.
func (r floorRuns) MarshalJSON() ([]byte, error) {
	encoded := make([]uint64, 0, 2)
	var end uint64
	for i := 0; i < len(r); {
		first, length := r[i], uint64(1)
		for i+int(length) < len(r) && r[i+int(length)] == first+length {
			length++
		}
		encoded = append(encoded, first-end, length)
		end = first + length - 1
		i += int(length)
	}
	return json.Marshal(encoded)
}

// UnmarshalJSON reads the runs MarshalJSON writes. A run of no sequence, one that does not start
// past the run before it, or runs past the most a durable holds pending, are no set this counting
// writes.
func (r *floorRuns) UnmarshalJSON(data []byte) error {
	var encoded []uint64
	if err := json.Unmarshal(data, &encoded); err != nil {
		return err
	}
	if len(encoded)%2 != 0 {
		return errors.New("the runs hold an odd count of numbers")
	}
	var sequences floorRuns
	var end uint64
	for i := 0; i < len(encoded); i += 2 {
		gap, length := encoded[i], encoded[i+1]
		if gap == 0 || length == 0 || gap > ^uint64(0)-end || length-1 > ^uint64(0)-(end+gap) {
			return fmt.Errorf("the run at %d, a gap of %d and %d sequences, does not follow the run before it", i/2, gap, length)
		}
		if length > uint64(floorPendingBound-len(sequences)) {
			return fmt.Errorf("the runs hold more than the %d sequences a durable may hold pending", floorPendingBound)
		}
		first := end + gap
		for k := uint64(0); k < length; k++ {
			sequences = append(sequences, first+k)
		}
		end = first + length - 1
	}
	*r = sequences
	return nil
}

// floorSpan is the stream sequences First through Last, both included.
type floorSpan struct{ First, Last uint64 }

// floorSpans is a set of stream sequences held as spans, ascending, apart and never adjacent, so a
// run of holes or of evicted sequences takes one span whatever its length. The checkpoint holds it
// as floorRuns does: pairs of the gap from the end of the span before and the span's length.
type floorSpans []floorSpan

// union is s with every sequence of add.
func (s floorSpans) union(add ...floorSpan) floorSpans {
	if len(add) == 0 {
		return s
	}
	all := append(slices.Clone(s), add...)
	slices.SortFunc(all, func(a, b floorSpan) int { return cmp.Compare(a.First, b.First) })
	out := all[:1]
	for _, span := range all[1:] {
		if end := &out[len(out)-1]; span.First <= end.Last+1 {
			end.Last = max(end.Last, span.Last)
			continue
		}
		out = append(out, span)
	}
	return out
}

// within is how many sequences of first through last s holds.
func (s floorSpans) within(first, last uint64) uint64 {
	var n uint64
	i, _ := slices.BinarySearchFunc(s, first, func(span floorSpan, sequence uint64) int { return cmp.Compare(span.Last, sequence) })
	for ; i < len(s) && s[i].First <= last; i++ {
		n += min(s[i].Last, last) - max(s[i].First, first) + 1
	}
	return n
}

// contains reports whether s holds sequence.
func (s floorSpans) contains(sequence uint64) bool { return s.within(sequence, sequence) == 1 }

// above is s without each sequence at or below frontier.
func (s floorSpans) above(frontier uint64) floorSpans {
	i, _ := slices.BinarySearchFunc(s, frontier+1, func(span floorSpan, sequence uint64) int { return cmp.Compare(span.Last, sequence) })
	out := slices.Clone(s[i:])
	if len(out) > 0 && out[0].First <= frontier {
		out[0].First = frontier + 1
	}
	return out
}

// MarshalJSON writes the spans of s as gap and length pairs.
func (s floorSpans) MarshalJSON() ([]byte, error) {
	encoded := make([]uint64, 0, 2*len(s))
	var end uint64
	for _, span := range s {
		encoded = append(encoded, span.First-end, span.Last-span.First+1)
		end = span.Last
	}
	return json.Marshal(encoded)
}

// UnmarshalJSON reads the pairs MarshalJSON writes. A span of no sequence, one that does not start
// past the span before it with a sequence between them, or more spans than the pending bound, are
// no set this counting writes.
func (s *floorSpans) UnmarshalJSON(data []byte) error {
	var encoded []uint64
	if err := json.Unmarshal(data, &encoded); err != nil {
		return err
	}
	if len(encoded)%2 != 0 {
		return errors.New("the spans hold an odd count of numbers")
	}
	if len(encoded)/2 > floorPendingBound {
		return fmt.Errorf("the spans hold more than the %d a durable may hold", floorPendingBound)
	}
	spans := make(floorSpans, 0, len(encoded)/2)
	var end uint64
	for i := 0; i < len(encoded); i += 2 {
		gap, length := encoded[i], encoded[i+1]
		least := uint64(2)
		if i == 0 {
			least = 1
		}
		if gap < least || length == 0 || gap > ^uint64(0)-end || length-1 > ^uint64(0)-(end+gap) {
			return fmt.Errorf("the span at %d, a gap of %d and %d sequences, does not follow the span before it", i/2, gap, length)
		}
		first := end + gap
		end = first + length - 1
		spans = append(spans, floorSpan{First: first, Last: end})
	}
	*s = spans
	return nil
}

// newFloorOwner is a fresh owner token, which a census holder claims the checkpoint with once for
// each pin id it holds: crypto/rand.Text's 26 characters, so no two holds draw the same one.
func newFloorOwner() string { return rand.Text() }
