package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// entryQueuedField and entryConfirmedField are the names the two times carry on the wire, and
// architectStallsField the name of a root's arms beside them. The tests read the keys by these
// names rather than repeating the strings, as the sibling contract's tests read `phaseEntry` by
// phaseEntryField.
const (
	entryQueuedField     = "entryQueuedAt"
	entryConfirmedField  = "entryConfirmedAt"
	architectStallsField = "architectStalls"
)

// architectHandshakeState is a state of three roots standing at admitted, the phase a root's own
// architect works, which the handshake answers differently:
//
//   - LEGION-20's architect claim recorded the handshake of the entry its row names and a turn of
//     its worker confirmed a task of that entry, so the root carries both numbers and both times;
//   - LEGION-30's architect claim recorded that entry queued and no turn has confirmed it, so the
//     root carries the queued time alone, which is the root whose architect may have taken nothing;
//   - LEGION-40's claim recorded no handshake, so the root carries the two numbers and neither
//     time, which is what a root of the release before this one reads as: its migration gives the
//     claim the two numbers and no handshake.
func architectHandshakeState(queued, confirmed time.Time) State {
	architect := func(session string) *ClaimView {
		return &ClaimView{Session: session, State: "working"}
	}
	root := func(key string) Issue {
		return Issue{Key: key, Phase: phase.Admitted, Status: "in_progress", Tree: key,
			PhaseEntry: 1, GivenEntry: 1, Architect: architect("ses_architect_" + key),
			Workers: map[claim.Role]PhaseView{}}
	}
	both, queuedOnly, neither := root("LEGION-20"), root("LEGION-30"), root("LEGION-40")
	both.EntryQueuedAt, both.EntryConfirmedAt = &queued, &confirmed
	queuedOnly.EntryQueuedAt = &queued
	return State{Issues: map[string]Issue{
		"LEGION-20": both, "LEGION-30": queuedOnly, "LEGION-40": neither,
	}}
}

// entryTimesServed is, for every issue of a state body, whether it carries each of the two times
// and what each is. Presence is kept apart from value because what the route is held to here is
// whether the key is on the wire at all: a root whose claim was queued no task of its entry
// carries neither key.
func entryTimesServed(t *testing.T, body []byte) map[string]struct {
	queued, confirmed *time.Time
} {
	t.Helper()
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	served := map[string]struct{ queued, confirmed *time.Time }{}
	for key, issue := range state.Issues {
		at := func(field string) *time.Time {
			raw, carried := issue[field]
			if !carried {
				return nil
			}
			var value time.Time
			if err := json.Unmarshal(raw, &value); err != nil {
				t.Fatalf("decode the %s of %s, %s: %v", field, key, raw, err)
			}
			return &value
		}
		served[key] = struct{ queued, confirmed *time.Time }{at(entryQueuedField), at(entryConfirmedField)}
	}
	return served
}

// The state route serves a root the handshake between the daemon and its architect: the entry its
// architect's work stands at, the entry its claim was queued, the time a task of that entry was
// first queued and the time a turn of its worker first confirmed one. A root whose claim recorded
// no handshake is served the two numbers and neither time, which is what a root of the release
// before this one reads as.
func TestTheStateRouteServesARootsArchitectHandshake(t *testing.T) {
	t.Parallel()
	queued := time.Date(2026, 11, 12, 9, 15, 0, 0, time.UTC)
	confirmed := queued.Add(41 * time.Second)
	body := stateFrom(t, architectHandshakeState(queued, confirmed), "10.1.24.9:4100", podClaims(DaemonAPIVersion()))

	entries := phaseEntriesServed(t, body)
	times := entryTimesServed(t, body)
	for _, key := range []string{"LEGION-20", "LEGION-30", "LEGION-40"} {
		entry, shown := entries[key]
		if !shown {
			t.Fatalf("%s is in no issue of %s; this test proves nothing", key, body)
		}
		if !entry.carried || entry.entry != 1 || entry.given != 1 {
			t.Errorf("the root %s is served %+v, want entry 1 given 1: the architect is the role that works admitted. %s",
				key, entry, body)
		}
	}

	held := times["LEGION-20"]
	if held.queued == nil || !held.queued.Equal(queued) || held.confirmed == nil || !held.confirmed.Equal(confirmed) {
		t.Errorf("the root whose architect took its task is served queued %v confirmed %v, want %s and %s: %s",
			held.queued, held.confirmed, queued, confirmed, body)
	}
	unconfirmed := times["LEGION-30"]
	if unconfirmed.queued == nil || !unconfirmed.queued.Equal(queued) || unconfirmed.confirmed != nil {
		t.Errorf("the root whose architect confirmed nothing is served queued %v confirmed %v, want %s and no key: %s",
			unconfirmed.queued, unconfirmed.confirmed, queued, body)
	}
	before := times["LEGION-40"]
	if before.queued != nil || before.confirmed != nil {
		t.Errorf("the root whose claim was queued no task of its entry is served queued %v confirmed %v, want neither key: %s",
			before.queued, before.confirmed, body)
	}
}
