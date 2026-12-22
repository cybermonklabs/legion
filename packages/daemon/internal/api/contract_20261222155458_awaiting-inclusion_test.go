package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  awaitingInclusionContract,
		states: func(*testing.T) []State { return []State{awaitingInclusionState()} },
	})
}

func awaitingInclusionState() State {
	// These synthetic claims exercise the shared enum in each claim view. The waiting child
	// itself carries no pending task.
	claimView := ClaimView{State: "idle", PendingTask: &PendingTaskView{
		Phase: phase.AwaitingInclusion, QueuedAt: time.Unix(1, 0).UTC(),
	}}
	return State{Issues: map[string]Issue{
		"LEGION-208": {Key: "LEGION-208", Phase: phase.AwaitingInclusion, Status: "in_progress", Workers: map[claim.Role]PhaseView{}},
		"LEGION-209": {
			Key: "LEGION-209", Phase: phase.Held, HeldFrom: string(phase.AwaitingInclusion),
			Architect: &claimView,
			Workers:   map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: claimView}},
			Claims:    map[claim.Token]IssueClaimView{"claim-209": {Role: claim.RoleImplementer, Claim: claimView}},
		},
	}}
}

func TestAwaitingInclusionNarrowsToHeldBelowItsContract(t *testing.T) {
	const key = "LEGION-208"
	const operator = "192.0.2.1:41000"
	state := awaitingInclusionState()
	options := stateOptions(state, nil)
	options.State = fakeSource{state: state, observed: observedPart(state)}
	handler := NewServer("127.0.0.1", 8437, options).Handler
	declared := entryNumber(awaitingInclusionContract)
	for _, tc := range []struct {
		name     string
		contract int
		want     string
	}{
		{name: "previous", contract: declared - 1, want: "held"},
		{name: "declared", contract: declared, want: "awaiting_inclusion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := issueViews(t, stateStating(t, handler, operator, tc.contract))
			if got := issues[key]["phase"]; got != tc.want {
				t.Errorf("state phase = %v, want %q", got, tc.want)
			}
			if got := issues[key]["status"]; got != "in_progress" {
				t.Errorf("state Dispatch status = %v, want in_progress unchanged", got)
			}

			observed := asked(t, handler, operator, "/legion/v1/state?view=observed", tc.contract)
			if observed.Code != http.StatusOK {
				t.Fatalf("observed state returned %d, want 200: %s", observed.Code, observed.Body)
			}
			if got := issueViews(t, observed.Body.Bytes())[key]["phase"]; got != tc.want {
				t.Errorf("observed state phase = %v, want %q", got, tc.want)
			}

			var issue map[string]any
			if err := json.Unmarshal(recordOf(t, handler, operator, key, tc.contract), &issue); err != nil {
				t.Fatalf("decode issue record: %v", err)
			}
			if got := issue["phase"]; got != tc.want {
				t.Errorf("record phase = %v, want %q", got, tc.want)
			}
			if got := issue["status"]; got != "in_progress" {
				t.Errorf("record Dispatch status = %v, want in_progress unchanged", got)
			}
		})
	}
}
