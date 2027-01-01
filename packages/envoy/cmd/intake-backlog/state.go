package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/intake/backlog"
	intakedelivery "github.com/sjawhar/envoy/internal/intake/delivery"
)

const (
	checkpointInterval = 10 * time.Second
	countSettle        = 45 * time.Second
	maxCountLag        = 100 * time.Second
	historyWindow      = 15 * time.Minute
	maxEvents          = 4_400_000
	entryBytes         = 25
	maxCheckpointBytes = (maxEvents*entryBytes+2)/3*4 + 4096
)

type lane uint8

const (
	ci lane = iota
	other
	laneCount
)

func (l lane) name() string {
	if l == ci {
		return string(intakedelivery.LaneCI)
	}
	return string(intakedelivery.LaneOther)
}

func (l lane) threshold() int64 {
	if l == ci {
		return backlog.CIPageThreshold
	}
	return backlog.OtherPageThreshold
}

type operation uint8

const (
	storeStarted operation = iota + 1
	notStored
	acknowledged
)

func (op operation) delta() int64 {
	if op == storeStarted {
		return 1
	}
	return -1
}

type logID [16]byte

func identity(s string) logID {
	sum := sha256.Sum256([]byte(s))
	return logID(sum[:16])
}

type journalEntry struct {
	At int64
	ID logID
	Op operation
}

type journal []journalEntry

func (j journal) MarshalJSON() ([]byte, error) {
	data := make([]byte, 0, len(j)*entryBytes)
	for _, entry := range j {
		data = binary.LittleEndian.AppendUint64(data, uint64(entry.At))
		data = append(data, entry.ID[:]...)
		data = append(data, byte(entry.Op))
	}
	return json.Marshal(data)
}

func (j *journal) UnmarshalJSON(raw []byte) error {
	var data []byte
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	if len(data)%entryBytes != 0 || len(data)/entryBytes > maxEvents {
		return errors.New("invalid checkpoint journal size")
	}
	entries := make(journal, 0, len(data)/entryBytes)
	for offset := 0; offset < len(data); offset += entryBytes {
		row := data[offset : offset+entryBytes]
		entry := journalEntry{
			At: int64(binary.LittleEndian.Uint64(row)),
			ID: logID(row[8:24]),
			Op: operation(row[24]),
		}
		if entry.At <= 0 || entry.Op < storeStarted || entry.Op > acknowledged ||
			(len(entries) > 0 && entries[len(entries)-1].At > entry.At) {
			return errors.New("invalid checkpoint journal entry")
		}
		entries = append(entries, entry)
	}
	*j = entries
	return nil
}

type countEvent struct {
	Lane lane
	late bool
	journalEntry
}

type checkpoint struct {
	Version int                  `json:"version"`
	Seed    int64                `json:"seed"`
	Last    int64                `json:"last"`
	Lanes   [laneCount]laneState `json:"lanes"`
	initial bool
}

type laneState struct {
	Journal        journal       `json:"journal"`
	BaseAt         int64         `json:"base_at"`
	BaseCount      int64         `json:"base_count"`
	BaseAboveSince int64         `json:"base_above_since"`
	NativeAt       int64         `json:"native_at"`
	NativeCount    int64         `json:"native_count"`
	VerifiedAt     int64         `json:"verified_at"`
	NativeOK       bool          `json:"native_ok"`
	BlindThrough   int64         `json:"blind_through"`
	Open           bool          `json:"open"`
	CloseAfter     int64         `json:"close_after,omitempty"`
	Replay         *nativeReplay `json:"native_replay,omitempty"`
}

type nativeReplay struct {
	At         int64 `json:"at"`
	Count      int64 `json:"count"`
	AboveSince int64 `json:"above_since"`
}

func newCheckpoint(seed time.Time) checkpoint {
	state := checkpoint{Version: 1, Seed: seed.UnixNano(), Last: seed.UnixNano(), initial: true}
	for l := range laneCount {
		state.Lanes[l].BaseAt = state.Seed
		state.Lanes[l].NativeAt = seed.Truncate(time.Minute).UnixNano()
	}
	return state
}

func decodeCheckpoint(body []byte, created time.Time) (checkpoint, error) {
	if len(body) > maxCheckpointBytes {
		return checkpoint{}, errors.New("checkpoint exceeds its size bound")
	}
	fields, err := jsonObject(body)
	if err != nil {
		return checkpoint{}, err
	}
	if len(fields) == 1 && bytes.Equal(bytes.TrimSpace(fields["version"]), []byte("1")) && created.UnixNano() > 0 {
		return newCheckpoint(created), nil
	}
	var savedLanes []json.RawMessage
	if len(fields) != 4 || json.Unmarshal(fields["lanes"], &savedLanes) != nil || len(savedLanes) != int(laneCount) {
		return checkpoint{}, errors.New("invalid checkpoint fields")
	}
	var state checkpoint
	if err := json.Unmarshal(fields["version"], &state.Version); err != nil {
		return checkpoint{}, err
	}
	if err := json.Unmarshal(fields["seed"], &state.Seed); err != nil {
		return checkpoint{}, err
	}
	if err := json.Unmarshal(fields["last"], &state.Last); err != nil {
		return checkpoint{}, err
	}
	if state.Version != 1 || state.Seed <= 0 || state.Last < state.Seed {
		return checkpoint{}, errors.New("invalid checkpoint version or time")
	}
	var entries int
	for l := range laneCount {
		decoded, err := decodeLane(savedLanes[l])
		if err != nil {
			return checkpoint{}, err
		}
		state.Lanes[l] = decoded
		s := &state.Lanes[l]
		if s.BaseAt < state.Seed || s.BaseAt > state.Last || s.BaseAboveSince < 0 || s.BaseAboveSince > s.BaseAt ||
			s.NativeAt < time.Unix(0, state.Seed).Truncate(time.Minute).UnixNano() || s.NativeAt > state.Last ||
			s.NativeAt%int64(time.Minute) != 0 || s.NativeCount < 0 || s.VerifiedAt < 0 || s.VerifiedAt > s.NativeAt ||
			s.BlindThrough < 0 || s.BlindThrough > state.Last ||
			s.CloseAfter < 0 || s.CloseAfter > state.Last || (!s.Open && s.CloseAfter != 0) {
			return checkpoint{}, errors.New("invalid checkpoint lane state")
		}
		if a := s.Replay; a != nil && (a.At < s.BaseAt || a.At > s.VerifiedAt ||
			a.Count < 0 || a.AboveSince < 0 || a.AboveSince > a.At) {
			return checkpoint{}, errors.New("invalid checkpoint native replay anchor")
		}
		entries += len(s.Journal)
	}
	if entries > maxEvents {
		return checkpoint{}, errors.New("checkpoint journal exceeds its entry bound")
	}
	seen := make(map[logID]struct{}, entries)
	for l := range laneCount {
		for _, entry := range state.Lanes[l].Journal {
			_, duplicate := seen[entry.ID]
			if duplicate || entry.At <= state.Seed {
				return checkpoint{}, errors.New("invalid checkpoint log identity")
			}
			seen[entry.ID] = struct{}{}
		}
	}
	return state, nil
}

func decodeLane(body []byte) (laneState, error) {
	fields, err := jsonObject(body)
	if err != nil {
		return laneState{}, err
	}
	required := [...]string{"journal", "base_at", "base_count", "base_above_since", "native_at", "native_count", "verified_at", "native_ok", "blind_through", "open"}
	if raw, exists := fields["native_replay"]; exists {
		anchor, err := jsonObject(raw)
		if err != nil {
			return laneState{}, err
		}
		keys := [...]string{"at", "count", "above_since"}
		if len(anchor) != len(keys) {
			return laneState{}, errors.New("invalid checkpoint native replay fields")
		}
		for _, key := range keys {
			value := anchor[key]
			if len(value) == 0 || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return laneState{}, errors.New("missing checkpoint native replay field")
			}
		}
		delete(fields, "native_replay")
	}
	if raw, exists := fields["close_after"]; exists {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return laneState{}, errors.New("invalid checkpoint close time")
		}
		delete(fields, "close_after")
	}
	if len(fields) != len(required) {
		return laneState{}, errors.New("invalid checkpoint lane fields")
	}
	for _, name := range required {
		raw := fields[name]
		if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return laneState{}, errors.New("missing checkpoint lane field")
		}
	}
	var state laneState
	err = json.Unmarshal(body, &state)
	return state, err
}

func (c *checkpoint) apply(now time.Time, events []countEvent) (bool, error) {
	entries := len(c.Lanes[ci].Journal) + len(c.Lanes[other].Journal)
	seen := make(map[logID]struct{}, entries+len(events))
	for l := range laneCount {
		for _, entry := range c.Lanes[l].Journal {
			seen[entry.ID] = struct{}{}
		}
	}
	c.compact(now)
	entries = len(c.Lanes[ci].Journal) + len(c.Lanes[other].Journal)
	late := false
	for _, event := range events {
		if _, duplicate := seen[event.ID]; duplicate {
			continue
		}
		s := &c.Lanes[event.Lane]
		if event.At <= s.BaseAt {
			if event.At > s.VerifiedAt || event.At <= c.Seed {
				s.BlindThrough = max(s.BlindThrough, now.UnixNano())
			}
			continue
		}
		late = late || event.late
		if entries == maxEvents {
			return false, errors.New("checkpoint journal has reached its entry bound")
		}
		entries++
		seen[event.ID] = struct{}{}
		s.Journal = append(s.Journal, event.journalEntry)
	}
	for l := range laneCount {
		slices.SortFunc(c.Lanes[l].Journal, func(a, b journalEntry) int { return cmp.Compare(a.At, b.At) })
	}
	return late, nil
}

func (c *checkpoint) compact(now time.Time) {
	cutoff := now.Add(-historyWindow).UnixNano()
	for l := range laneCount {
		s := &c.Lanes[l]
		floor := cutoff
		if s.BlindThrough != 0 {
			// An evaluator outage can leave older originals waiting in the
			// subscription. Keep room to replay them from the covered cut.
			floor = min(floor, s.VerifiedAt)
		}
		if floor > s.BaseAt {
			tally := s.estimate(floor, l.threshold())
			s.BaseCount, s.BaseAboveSince = tally.count, tally.since
			if s.Replay != nil && s.Replay.At <= floor {
				s.Replay = nil
			}
			s.BaseAt = floor
		}
		first := 0
		for first < len(s.Journal) && s.Journal[first].At <= floor {
			first++
		}
		if first > 0 {
			copy(s.Journal, s.Journal[first:])
			s.Journal = s.Journal[:len(s.Journal)-first]
		}
	}
}

type backlogTally struct {
	count int64
	since int64
}

func (s *laneState) estimate(until, threshold int64) backlogTally {
	from := s.BaseAt
	tally := backlogTally{count: s.BaseCount, since: s.BaseAboveSince}
	if anchor := s.Replay; anchor != nil && anchor.At <= until {
		from = anchor.At
		tally = backlogTally{count: anchor.Count, since: anchor.AboveSince}
	}
	return s.replayAfter(from, until, threshold, tally)
}

func (s *laneState) replayAfter(from, until, threshold int64, tally backlogTally) backlogTally {
	first, _ := slices.BinarySearchFunc(s.Journal, from+1, func(entry journalEntry, at int64) int {
		return cmp.Compare(entry.At, at)
	})
	for i := first; i < len(s.Journal); {
		at := s.Journal[i].At
		if at > until {
			break
		}
		delta := int64(0)
		for i < len(s.Journal) && s.Journal[i].At == at {
			delta += s.Journal[i].Op.delta()
			i++
		}
		tally.count += delta
		tally.since = above(tally.since, at, tally.count, threshold)
	}
	return tally
}

func above(since, at, count, threshold int64) int64 {
	if count <= threshold {
		return 0
	}
	if since == 0 {
		return at
	}
	return since
}

type reading struct {
	Message     string `json:"msg"`
	Lane        string `json:"lane"`
	State       string `json:"state"`
	Count       int64  `json:"count"`
	Measurement string `json:"measurement"`
	Transport   string `json:"transport,omitempty"`
}

type countCoverage struct {
	relayUnavailable bool
	delayed          bool
}

func (c *checkpoint) evaluate(l lane, now time.Time, coverage countCoverage) reading {
	s := &c.Lanes[l]
	settled := now.Add(-countSettle).UnixNano()
	cut := settled
	if coverage.delayed {
		cut -= int64(maxCountLag)
	}
	observed := s.estimate(cut, l.threshold())
	count := s.estimate(now.UnixNano(), l.threshold()).count
	known := !coverage.delayed && s.BlindThrough == 0
	current := known && observed.count >= 0 && count >= 0 && s.NativeOK && s.VerifiedAt >= now.Add(-maxNativeAge).UnixNano()
	if s.Open {
		if s.CloseAfter == 0 {
			s.CloseAfter = c.Last
		}
		if known && observed.count > l.threshold() {
			s.CloseAfter = max(s.CloseAfter, settled)
		}
	}
	if s.Open && current && count <= l.threshold() && observed.count <= l.threshold() {
		// A partial delivery can leave the journal low while the work subscription remains above threshold.
		current = s.NativeAt == s.VerifiedAt && s.VerifiedAt >= s.CloseAfter && s.NativeCount <= l.threshold()
		if current {
			s.Open = false
			s.CloseAfter = 0
		}
	}
	if !s.Open && !coverage.relayUnavailable && s.BlindThrough == 0 &&
		observed.since > 0 && cut-observed.since >= int64(backlog.PageHoldMinutes*time.Minute) {
		s.Open = true
		s.CloseAfter = settled
	}
	result := reading{
		Message: backlog.StateMessage, Lane: l.name(), State: "closed",
		Count: max(count, 0), Measurement: "unreconciled",
	}
	if s.BlindThrough != 0 {
		result.Transport = "untrusted"
	}
	if s.Open {
		result.State = "open"
	}
	if current {
		result.Measurement = "current"
	}
	return result
}
