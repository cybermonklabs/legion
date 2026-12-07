package projection

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Rows that hold several of one role are served from the role's row now, the one with the highest
// entry (record.PhaseRowOf), as the admission pass weighs it: the served entry is that row's, which
// the start of the role's open run raised on that run and on the row of its step (record.Run.Entry),
// and so is the served worker's handoff record, whichever of the rows comes first or last. Here the
// implementer's row of step 3 is its row now, with no report yet, and then its row of step 1, whose
// entry stands above step 3's, which holds a report; the open run is of the step of the row now.
// The rows are handed to the state as the store's AllPhases would answer them, and the run as its
// OpenRuns would (storedRuns).
func TestTheStateServesARolesRowNow(t *testing.T) {
	t.Parallel()
	implementer := claim.Token("legion-legion-legion-208-implementer")
	at := func(minute int) time.Time { return time.Date(2026, 11, 22, 7, minute, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name  string
		rows  []record.PhaseRow
		place int
		entry int64
	}{
		{"step 3's row is the highest", []record.PhaseRow{
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 1, EntryRaisedAt: at(1),
				HandoffRecord: "implement-1", HandoffVersion: 1},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 3, Entry: 3, EntryRaisedAt: at(3)},
		}, 3, 3},
		{"step 1's row is the highest", []record.PhaseRow{
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 4, EntryRaisedAt: at(4)},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 3, Entry: 3, EntryRaisedAt: at(3),
				HandoffRecord: "implement-2", HandoffVersion: 2},
		}, 1, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := projectionStore{
				issues: []record.Issue{{Key: "LEGION-208", Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", Tree: "LEGION-208", Status: "in_progress", Phase: phase.Implementing, Generation: 1}},
				phases: map[string][]record.PhaseRow{"LEGION-208": tc.rows},
				runs: storedRuns(t, openRun{key: "LEGION-208", generation: 1, task: "a",
					line: []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleImplementer}, place: tc.place, token: implementer,
					entry: tc.entry}),
			}
			got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Claims: []supervise.Claim{
				{Token: implementer, Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_implementer"},
			}, Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			issue := got.Issues["LEGION-208"]
			if issue.PhaseEntry != tc.entry {
				t.Errorf("the served phase entry = %d, want %d, the entry of the implementer's row now", issue.PhaseEntry, tc.entry)
			}
			worker, served := issue.Workers[claim.RoleImplementer]
			if !served {
				t.Fatal("the implementer is served no worker")
			}
			if worker.HandoffRecord != nil {
				t.Errorf("the served implementer's handoff record = %+v, want none, as its row now holds none", worker.HandoffRecord)
			}
		})
	}
}
