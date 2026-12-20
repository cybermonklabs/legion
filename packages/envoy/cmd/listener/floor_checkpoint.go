package main

// The floor counting's state, as the floor checkpoint (censusstate.FloorKey) carries it: the one
// JSON value the census store holds as the checkpoint's State and writes with its stream identity,
// owner token and commit nonce (docs/architecture.md, "Service durables", "The census bucket").

import (
	"bytes"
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
	// Observed is the stream sequence through which Pending holds every stored message above
	// Frontier that matches Filters.
	Observed uint64 `json:"observed"`
	// Gone says the server answered that it holds no such consumer (bus.SessionConsumers.
	// ConsumerGone): the state keeps the generation, so a durable made again under the name is
	// told from a floor advance, and it observes nothing more.
	Gone bool `json:"gone,omitempty"`
	// Pending is each matching sequence above Frontier, through Observed, that no floor advance
	// has counted yet, ascending.
	Pending floorRuns `json:"pending,omitempty"`
	// Replacement is the durable made again under the name, while the interval between Frontier
	// and its first floor is not classified whole: Created, Filters and Pending stay the old
	// generation's, by which each read classifies the interval as far as its read frontier
	// reaches, until a committed read frontier passes the first floor and the replacement becomes
	// the generation the state keeps. A recreation interval is so never split across reads.
	Replacement *floorReplacement `json:"replacement,omitempty"`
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
		if durable.Replacement != nil {
			replacement := *durable.Replacement
			replacement.Filters = slices.Clone(replacement.Filters)
			copied.Replacement = &replacement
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

// newFloorOwner is a fresh owner token, which a census holder claims the checkpoint with once for
// each pin id it holds: crypto/rand.Text's 26 characters, so no two holds draw the same one.
func newFloorOwner() string { return rand.Text() }
