package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func backwardMovesState() State {
	worker := func(session string, moves map[string]int) PhaseView {
		return PhaseView{
			Claim:         ClaimView{Session: session, State: "working"},
			BackwardMoves: moves,
		}
	}
	return State{
		Issues: map[string]Issue{
			"LEGION-20": {Key: "LEGION-20", Phase: phase.Implementing, Status: "in_progress",
				Workers: map[claim.Role]PhaseView{
					claim.RoleImplementer: worker("ses_implementer_20", map[string]int{
						"reviewing-implementing": 2,
						"testing-implementing":   1,
					}),
					claim.RoleReviewer: worker("ses_reviewer_20", nil),
				}},
			"LEGION-30": {Key: "LEGION-30", Phase: phase.Implementing, Status: "in_progress",
				Workers: map[claim.Role]PhaseView{
					claim.RoleImplementer: worker("ses_implementer_30", nil),
				}},
		},
	}
}

const backwardMovesField = "backwardMoves"

func backwardMovesServed(t *testing.T, body []byte) map[string]struct {
	carried bool
	counts  map[string]int
} {
	t.Helper()
	var state struct {
		Issues map[string]struct {
			Workers map[string]map[string]json.RawMessage `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	served := map[string]struct {
		carried bool
		counts  map[string]int
	}{}
	for key, issue := range state.Issues {
		for role, worker := range issue.Workers {
			raw, carried := worker[backwardMovesField]
			var counts map[string]int
			if carried {
				if err := json.Unmarshal(raw, &counts); err != nil {
					t.Fatalf("decode the %s of %s's %s, %s: %v", backwardMovesField, key, role, raw, err)
				}
			}
			served[key+"/"+role] = struct {
				carried bool
				counts  map[string]int
			}{carried, counts}
		}
	}
	return served
}

// The state route serves each worker the counts of the moves back its issue has made, one count
// for each `<from>-<to>` pair the daemon counts, and serves no such key at all for a worker whose
// issue has had none: the key's absence is how a reader tells an issue that carries no counts
// from one whose counts the daemon holds, which an empty object would not say.
func TestTheStateRouteServesTheBackwardMoveCounts(t *testing.T) {
	t.Parallel()
	body := stateFrom(t, backwardMovesState(), "10.1.24.9:4100", podClaims(DaemonAPIVersion()))
	served := backwardMovesServed(t, body)

	counted := served["LEGION-20/implementer"]
	want := map[string]int{"reviewing-implementing": 2, "testing-implementing": 1}
	if !counted.carried || len(counted.counts) != len(want) {
		t.Fatalf("LEGION-20's implementer is served %+v, want the two pairs %v: %s", counted, want, body)
	}
	for pair, count := range want {
		if _, _, ok := phase.ParsePair(pair); !ok {
			t.Fatalf("%q is no move back the daemon counts; this test proves nothing", pair)
		}
		if got := counted.counts[pair]; got != count {
			t.Errorf("LEGION-20's implementer is served %d of %s, want %d: %s", got, pair, count, body)
		}
	}

	for _, key := range []string{"LEGION-30/implementer", "LEGION-20/reviewer"} {
		worker, shown := served[key]
		if !shown {
			t.Fatalf("%s is in no worker of %s; this test proves nothing", key, body)
		}
		if worker.carried {
			t.Errorf("%s is served %s %v, want no such key: the daemon holds no count for it",
				key, backwardMovesField, worker.counts)
		}
	}
}
