package cistore

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// DecodeHeadRecord decodes an ordinary head read without the settler's case folding.
func DecodeHeadRecord(owner, repo, number, sha string, records []cievidence.StoredRecord) (State, bool, error) {
	if len(records) == 0 {
		return State{}, false, nil
	}
	var state State
	if err := json.Unmarshal(records[0].Value, &state); err != nil {
		return State{}, false, fmt.Errorf("decode the CI record of %s/%s#%s at %s: %w", owner, repo, number, sha, err)
	}
	if state.Owner != owner || state.Repo != repo || state.Number != number || state.SHA != sha || state.Overflowed {
		return State{}, false, fmt.Errorf("the CI record of %s/%s#%s at %s names another head or overflowed", owner, repo, number, sha)
	}
	return state, true, nil
}

// FoldHeadRecords decodes and merges the records a settler read of one head, or answers its
// overflow with the same expiry facts.
func FoldHeadRecords(owner, repo, number, sha string, maxAge time.Duration, records []cievidence.StoredRecord) (State, bool, error) {
	var states []State
	var earliest, latest time.Time
	overflowed := false
	for _, entry := range records {
		var state State
		if err := json.Unmarshal(entry.Value, &state); err != nil {
			return State{}, false, fmt.Errorf("decode the CI record of %s/%s#%s at %s under %s: %w", owner, repo, number, sha, entry.Key, err)
		}
		named := strings.EqualFold(state.Owner, owner) && strings.EqualFold(state.Repo, repo)
		if !named || state.Number != number || state.SHA != sha || entry.Key != Key(state.Owner, state.Repo, state.Number, state.SHA) {
			return State{}, false, fmt.Errorf("the CI record of %s/%s#%s at %s under %s names another head (%s/%s#%s at %s)",
				owner, repo, number, sha, entry.Key, state.Owner, state.Repo, state.Number, state.SHA)
		}
		overflowed = overflowed || state.Overflowed
		if earliest.IsZero() || entry.Created.Before(earliest) {
			earliest = entry.Created
		}
		if entry.Created.After(latest) {
			latest = entry.Created
		}
		states = append(states, state)
	}
	if len(states) == 0 {
		return State{}, false, nil
	}
	var expiresAt, lastExpiresAt time.Time
	if maxAge > 0 {
		expiresAt, lastExpiresAt = earliest.Add(maxAge), latest.Add(maxAge)
	}
	if overflowed {
		return State{}, false, &OverflowError{Owner: owner, Repo: repo, Number: number, SHA: sha,
			ExpiresAt: expiresAt, LastExpiresAt: lastExpiresAt, MultiKey: len(states) > 1}
	}
	merged := MergeStates(states...)
	merged.ExpiresAt, merged.LastExpiresAt, merged.MultiKey = expiresAt, lastExpiresAt, len(states) > 1
	merged.HeadRecords = states
	return merged, true, nil
}
