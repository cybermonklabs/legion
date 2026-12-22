package projection

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Rows that hold several of one role are served from the role's row now (record.RoleRowNowRun), the
// row of the step whose run raised the role's highest entry, as the admission pass weighs it: the
// served entry is the one the start of the role's open run raised on that run (record.Run.Entry),
// and the served worker's handoff record is the record of that step's row, whichever of the rows
// comes first or last. A phase worker's row holds no entry of its own, so the runs decide. Here the
// implementer's run of step 3 raised its highest entry, and that step's row holds no report yet
// beside its row of step 1, whose earlier run raised a lower entry and which holds one; and then
// its run of step 1 again raised an entry above step 3's, whose row holds a report. The rows are
// handed to the state as the store's AllPhases would answer them, and the runs as its OpenRuns and
// EntryRuns would (storedRuns).
func TestTheStateServesARolesRowNow(t *testing.T) {
	t.Parallel()
	implementer := claim.Token("legion-legion-legion-208-implementer")
	line := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleImplementer}
	// run is a run of the implementer's step at place raising entry, ended where a later start
	// ended it.
	run := func(place int, entry int64, ended bool) startedRun {
		return startedRun{key: "LEGION-208", generation: 1, task: "a", line: line, place: place, token: implementer, entry: entry, ended: ended}
	}
	for _, tc := range []struct {
		name string
		rows []record.PhaseRow
		runs []startedRun
		// at is the place of the step the issue runs, the place of the role's open run.
		at    int
		entry int64
	}{
		{"step 3's run is the highest", []record.PhaseRow{
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1,
				HandoffRecord: "implement-1", HandoffVersion: 1},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 3},
		}, []startedRun{run(1, 1, true), run(3, 3, false)}, 3, 3},
		{"step 1's run is the highest", []record.PhaseRow{
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 3,
				HandoffRecord: "implement-2", HandoffVersion: 2},
		}, []startedRun{run(1, 1, true), run(3, 3, true), run(1, 4, false)}, 1, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := projectionStore{
				issues: []record.Issue{{Key: "LEGION-208", Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", Tree: "LEGION-208", Status: "in_progress", Phase: phase.Implementing, Generation: 1,
					Running: []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: tc.at},
						Role: claim.RoleImplementer, Phase: phase.Implementing}}}},
				phases: map[string][]record.PhaseRow{"LEGION-208": tc.rows},
				runs:   storedRuns(t, tc.runs...),
			}
			got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Claims: []supervise.Claim{
				{Token: implementer, Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_implementer"},
			}, Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			issue := got.Issues["LEGION-208"]
			if issue.PhaseEntry != tc.entry {
				t.Errorf("the served phase entry = %d, want %d, the entry of the implementer's run now", issue.PhaseEntry, tc.entry)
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
