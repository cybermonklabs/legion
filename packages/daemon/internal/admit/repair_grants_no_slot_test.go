package admit

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// TestTheParentStatusRepairGivesARepairedAncestorNoSlotAndNoTurn: Dispatch's parent-status repair
// moves each closed issue that has an open issue below it to in_progress, as its own system actor.
// A finished Legion root and its finished child that the repair moves so are observed, and nothing
// more: neither takes a slot, starts a session of any role or begins a new generation, both while
// the project's only slot is held and while it is free.
func TestTheParentStatusRepairGivesARepairedAncestorNoSlotAndNoTurn(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-921", "LEGION-922"
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the only slot held", held: true},
		{name: "the slot free"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			if tc.held {
				seedSlotted(t, pool, "LEGION-RUN", "A")
			}
			parent := root
			finished := func(key string, parent *string, rank string) record.Issue {
				return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
					Title: key, Tree: root, Parent: parent, Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
					Rank: rank, HandedOver: true, LastDispatchSeq: 1}
			}
			putIssue(t, pool, finished(root, nil, "B"))
			putIssue(t, pool, finished(child, &parent, "C"))
			before := slots(t, pool)

			apply(t, pool, admission, "repair-"+root, intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "in_progress", StatusChanged: true, Title: root, Rank: "B", HandedOver: true}, engine)
			apply(t, pool, admission, "repair-"+child, intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "in_progress", StatusChanged: true, Title: child, Rank: "C", Parent: root, HandedOver: true}, engine)
			settleOwedPasses(t, pool, admission)

			for _, key := range []string{root, child} {
				if got := issue(t, pool, key); got.Phase != phase.Done || got.Generation != 1 {
					t.Errorf("the repaired %s stands at %s on generation %d, want it at done on generation 1: the repair is no admission", key, got.Phase, got.Generation)
				}
				if starts := sessionStarts(t, pool, key); starts != 0 {
					t.Errorf("the repaired %s has %d session starts, want none: the repair grants no turn", key, starts)
				}
			}
			assertSlots(t, pool, before)
		})
	}
}

// sessionStarts counts the starts of a session of any role the daemon queued for key.
func sessionStarts(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	starts := 0
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == key && request.Op == "start" {
			starts++
		}
	}
	return starts
}
