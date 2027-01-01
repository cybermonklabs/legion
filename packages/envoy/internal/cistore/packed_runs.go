package cistore

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const (
	maxUnpackedRunBytes = 4 << 20
	packedSuiteID       = "packed_runs"
)

type packedRuns struct {
	Whole bool   `json:"whole,omitempty"`
	Data  []byte `json:"data"`
}

type packedRun struct {
	Key string `json:"key"`
	Run Check  `json:"run"`
}

func (held packedRun) namesRun() bool {
	return held.Key != "" && held.Run.CheckRunID != 0 && held.Run.Status != ""
}

// MarshalJSON writes the record plain while it fits its byte bound. Past the bound it writes the
// run list compressed, as packed_runs, and loses nothing of it. A list with an entry that names no
// run, or of more than maxUnpackedRunBytes, stays plain, so its write is refused at the bound. A
// packed record is made for the builds that cannot read the list too: it says runs_whole false, the list holding the record's own
// value, so an earlier Dispatch takes no CI result from it, and it holds one more GitHub Actions suite
// (packedSuiteID) that never completes, so an earlier listener settles nothing from it. That
// listener still takes the head's deliveries, and what it writes keeps the suite without the list,
// which a read takes for a record that lacks runs. This build writes that suite again until a
// listing brings the runs, so an earlier listener never settles what is left of them. An overflowed
// record gets no such suite: no build settles one, and the suite could take it past its bound.
func (state State) MarshalJSON() ([]byte, error) {
	buf, _, err := state.marshal()
	return buf, err
}

func (state State) marshal() (buf, list []byte, err error) {
	type stateAlias State
	if state.runsMissing && !state.RunsWhole {
		state.Suites = state.suitesMarkedPacked()
	}
	if leastRunBytes(state.Runs) <= maxRecordBytes {
		plain, err := json.Marshal(stateAlias(state))
		if err != nil || len(plain) <= maxRecordBytes || len(state.Runs) == 0 {
			return plain, nil, err
		}
	}
	packed, list, err := packRuns(state.Runs)
	if errors.Is(err, errNotPacked) {
		plain, err := json.Marshal(stateAlias(state))
		return plain, nil, err
	}
	if err != nil {
		return nil, nil, err
	}
	whole := state.RunsWhole
	state.Runs, state.RunsWhole, state.Suites = nil, false, state.suitesMarkedPacked()
	buf, err = json.Marshal(struct {
		stateAlias
		Packed packedRuns `json:"packed_runs"`
	}{stateAlias(state), packedRuns{Whole: whole, Data: packed}})
	return buf, list, err
}

// encode writes the record and leaves state as a decode of the bytes gives it, so the store can keep it in place of that
// decode (writtenRecords). exact is false where the packed run list holds U+FFFD: a string there can decode to another
// one than state holds, and writtenRecords cannot see it in the compressed bytes.
func (state *State) encode() (buf []byte, exact bool, err error) {
	state.Schema = recordSchema
	buf, list, err := state.marshal()
	if err != nil {
		return nil, false, err
	}
	state.runsMissing = !state.RunsWhole && (list != nil || state.runsMissing && !state.Overflowed)
	return buf, !bytes.Contains(list, utf8Replacement), nil
}

func (state State) suitesMarkedPacked() map[string]Suite {
	if state.Overflowed {
		return state.Suites
	}
	held := maps.Clone(state.Suites)
	if held == nil {
		held = map[string]Suite{}
	}
	held[packedSuiteID] = Suite{ID: packedSuiteID, AppID: contracts.GithubActionsAppID, Status: "packed"}
	return held
}

func leastRunBytes(runs map[string][]Check) int {
	least := 0
	for _, held := range runs {
		for _, run := range held {
			least += len(run.Name) + len(run.URL) + len(run.Status) + len(run.Conclusion) + len(run.ObservedAt) +
				len(run.AppID) + len(run.SuiteID) + len(run.StartedAt) + len(run.CompletedAt)
		}
	}
	return least
}

var errNotPacked = errors.New("cistore: a packed run list names each run and unpacks within its bound")

func packRuns(runs map[string][]Check) (packed, raw []byte, err error) {
	var list []packedRun
	for key, held := range runs {
		for _, run := range held {
			list = append(list, packedRun{Key: key, Run: run})
			if !list[len(list)-1].namesRun() {
				return nil, nil, errNotPacked
			}
		}
	}
	slices.SortFunc(list, func(a, b packedRun) int {
		return cmp.Or(cmp.Compare(a.Run.SuiteID, b.Run.SuiteID), cmp.Compare(a.Run.CheckRunID, b.Run.CheckRunID), cmp.Compare(a.Key, b.Key))
	})
	raw, err = json.Marshal(list)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > maxUnpackedRunBytes {
		return nil, nil, errNotPacked
	}
	var zipped bytes.Buffer
	w := gzip.NewWriter(&zipped)
	if _, err := w.Write(raw); err != nil {
		return nil, nil, err
	}
	if err := w.Close(); err != nil {
		return nil, nil, err
	}
	return zipped.Bytes(), raw, nil
}

func unpackRuns(data []byte) (map[string][]Check, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxUnpackedRunBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxUnpackedRunBytes {
		return nil, errNotPacked
	}
	var list []packedRun
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	runs := map[string][]Check{}
	for _, held := range list {
		if !held.namesRun() {
			return nil, errNotPacked
		}
		runs[held.Key] = append(runs[held.Key], held.Run)
	}
	for key := range runs {
		slices.SortStableFunc(runs[key], func(a, b Check) int { return cmp.Compare(a.CheckRunID, b.CheckRunID) })
	}
	return runs, nil
}

func (state *State) unpack(packed *packedRuns) bool {
	if packed == nil || len(state.Runs) > 0 {
		return false
	}
	runs, err := unpackRuns(packed.Data)
	if err != nil || len(runs) == 0 {
		return false
	}
	state.Runs = runs
	return true
}

func (state *State) restoreRuns(packed *packedRuns) {
	if _, marked := state.Suites[packedSuiteID]; marked || packed != nil {
		delete(state.Suites, packedSuiteID)
		whole := state.unpack(packed) && packed.Whole
		state.RunsWhole, state.runsMissing = whole, !whole
	}
	for id, suite := range state.Suites {
		if suite.TrimmedAttempt > 0 || suite.TrimmedThrough > 0 {
			suite.TrimmedAttempt, suite.TrimmedThrough = 0, 0
			state.Suites[id], state.RunsWhole, state.runsMissing = suite, false, true
		}
	}
}
