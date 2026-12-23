package api

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// waitingLineState is a state whose admission line holds three members — a root a person has
// answered, a root whose first phase has never started, and a member a Dispatch link blocks,
// which stands in the line like any other — beside an issue holding a slot and a closed issue
// the line does not name. Each member carries the place the projection gave it and the line's
// own fields beside it: the answered root stands in the returned part, with the moment its work
// came back and the row it kept through the wait, and the two roots that have never started
// stand in the starting part, with the ranks that placed them there and no row at all.
func waitingLineState() State {
	admittedAt := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	answeredAt := admittedAt.Add(-time.Hour)
	holds, waits := true, false
	line := []string{"LEGION-40", "LEGION-20", "LEGION-30"}
	members := map[string]WaitingLineView{
		"LEGION-40": {Part: "returned", Kind: "answered", PartPlace: 1, PartLength: 1,
			HoldsSlot: &holds, Since: &answeredAt},
		"LEGION-20": {Part: "starting", Kind: "queued_root", PartPlace: 1, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "C", RootKey: "LEGION-20"},
		"LEGION-30": {Part: "starting", Kind: "queued_root", PartPlace: 2, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "E", RootKey: "LEGION-30"},
	}
	issues := map[string]Issue{
		"LEGION-10": {Key: "LEGION-10", Phase: phase.Implementing, Status: "in_progress",
			Slot: &SlotView{Index: 0, AdmittedAt: admittedAt}},
		"LEGION-50": {Key: "LEGION-50", Phase: phase.Done, Status: "done"},
	}
	for i, key := range line {
		stands := phase.Admitted
		if key == "LEGION-40" {
			stands = phase.AwaitingPerson
		}
		member := members[key]
		member.Place, member.Length = i+1, len(line)
		issues[key] = Issue{Key: key, Phase: stands, Status: "todo", WaitingLine: &member}
	}
	return State{
		Admission: Admission{Cap: 2, Active: []string{"LEGION-10"}, Waiting: line,
			Blocked: []BlockedIssue{{Issue: "LEGION-30", BlockedBy: []string{"LEGION-99"}}}},
		Issues: issues,
	}
}

// waitingLinesServed is the place of every issue of a state body that carries one, by issue key.
// The key is read by name (WaitingLineField) and an issue without it is in no entry, because
// whether the key is on the wire at all is what the strip is read by: a reader below
// waitingLineContract is to be served no such key, whether its own schema would refuse one it
// does not name or quietly drop it.
func waitingLinesServed(t *testing.T, body []byte) map[string]WaitingLineView {
	t.Helper()
	places := make(map[string]WaitingLineView)
	for key, raw := range issueKeyServed(t, body, WaitingLineField) {
		var place WaitingLineView
		if err := json.Unmarshal(raw, &place); err != nil {
			t.Fatalf("decode the %s of %s, %s: %v", WaitingLineField, key, raw, err)
		}
		places[key] = place
	}
	return places
}

// issueKeyServed is the raw JSON of one key of every issue of a state body that carries it, by
// issue key: the one read behind every test of this package that asks what reached the wire
// (waitingLinesServed above, waitingLineFieldsServed and whysServed). An issue without the key
// is in no entry, because whether the key is on the wire at all is the question each of them
// puts.
func issueKeyServed(t *testing.T, body []byte, name string) map[string]json.RawMessage {
	t.Helper()
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	served := make(map[string]json.RawMessage, len(state.Issues))
	for key, issue := range state.Issues {
		if raw, carried := issue[name]; carried {
			served[key] = raw
		}
	}
	return served
}

// The state route serves each issue of `admission.waiting` its own place in that line and the
// line's length: the places run 1 to the length in the order the list is published in, and no two
// issues stand at the same one. The member a link blocks stands in the line like the answered
// root and the queued root, and what holds it is `admission.blocked` beside this. An issue
// holding a slot and an issue the line does not name are served no `waitingLine` key at all.
func TestTheWaitingLinePlaceIsServedOnEachIssue(t *testing.T) {
	t.Parallel()
	state := waitingLineState()
	body := stateFrom(t, state, "10.1.24.9:4100", podClaims(DaemonAPIVersion()))
	line, served := state.Admission.Waiting, waitingLinesServed(t, body)

	if blocked := state.Admission.Blocked; len(blocked) != 1 || blocked[0].Issue != "LEGION-30" ||
		!slices.Contains(line, "LEGION-30") {
		t.Fatalf("the line %v and the blocked %#v must hold LEGION-30 together; this test proves nothing", line, blocked)
	}
	stands := make(map[int]string, len(line))
	for i, key := range line {
		place, carried := served[key]
		if !carried {
			t.Fatalf("%s stands at %d in %v and is served no %s: %s", key, i+1, line, WaitingLineField, body)
		}
		if place.Place != i+1 || place.Length != len(line) {
			t.Errorf("%s's %s = %+v, want place %d of %d, its place in %v", key, WaitingLineField, place, i+1, len(line), line)
		}
		if taken, twice := stands[place.Place]; twice {
			t.Errorf("%s and %s are both served place %d of %v", taken, key, place.Place, line)
		}
		stands[place.Place] = key
	}
	for _, key := range []string{"LEGION-10", "LEGION-50"} {
		if place, carried := served[key]; carried {
			t.Errorf("%s is served %s %+v, want no such key: the line does not name it", key, WaitingLineField, place)
		}
	}
}

// mergeWaitsServed is what every issue of a state body that carries a `mergeWait` waits on, by
// issue key. The key is read by name (MergeWaitField) and an issue without it is in no entry,
// because whether the key is on the wire at all is what the strip is read by: a reader below
// mergeWaitContract is to be served no such key, whether its own schema would refuse one it does
// not name or quietly drop it.
func mergeWaitsServed(t *testing.T, body []byte) map[string]MergeWaitView {
	t.Helper()
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	waits := make(map[string]MergeWaitView, len(state.Issues))
	for key, issue := range state.Issues {
		raw, carried := issue[MergeWaitField]
		if !carried {
			continue
		}
		var wait MergeWaitView
		if err := json.Unmarshal(raw, &wait); err != nil {
			t.Fatalf("decode the %s of %s, %s: %v", MergeWaitField, key, raw, err)
		}
		waits[key] = wait
	}
	return waits
}
