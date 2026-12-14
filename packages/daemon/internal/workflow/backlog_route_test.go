package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move to backlog pauses an issue whose run has started, the one that has agents and work to
// save: it holds its admission slot or has stood in a phase of its run (record.Issue.TakenBack).
// An issue that never started has neither, and its return through the line could start nothing,
// since the line's return resumes claims and opens no tree and starts no first phase. A root whose
// tree the operator holds is the operator's to clean up. Each of those leaves as an icebox does.
func TestABacklogPausesOnlyAnIssueWhoseRunStarted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		key       string
		takenBack bool
		slot      bool
		operator  bool
		paused    bool
	}{
		{name: "a root whose run stood in a phase", key: "LEGION-208", takenBack: true, paused: true},
		{name: "a root that holds its slot while its architect writes the design", key: "LEGION-208", slot: true, paused: true},
		{name: "a root that waits in the line for its tree to open", key: "LEGION-208"},
		{name: "a root that ran before, waiting under the operator's tree", key: "LEGION-208", takenBack: true, operator: true},
		{name: "a released child that never started", key: "LEGION-209"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 7, Status: "todo", DispatchStatus: "todo", Rank: "U",
				HandedOver: true, LastDispatchSeq: 1}
			seedAt(t, pool, root, phase.Admitted)
			if tc.key != root.Key {
				parent := root.Key
				seedAt(t, pool, record.Issue{Key: tc.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root.Key,
					Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
					Rank: "V", LastDispatchSeq: 1}, phase.Admitted)
				seedTreeLifecycle(t, pool, root.Key)
			}
			if tc.takenBack {
				if _, err := pool.Exec(t.Context(), `update issues set taken_back = true where key = $1`, tc.key); err != nil {
					t.Fatal(err)
				}
			}
			switch {
			case tc.slot:
				seedSlot(t, pool, record.Slot{Issue: tc.key, AdmittedAt: time.Now().UTC()})
			case tc.operator:
				seedOperatorTree(t, pool, root.Key)
			}
			issue := storedIssue(t, pool, tc.key)
			engine := testEngine(config.DesignGateRootIssues, nil)

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.leave(ctx, tx, issue, record.BacklogStatus, "a test")
			})

			if got := storedIssue(t, pool, tc.key); (got.Backlog != nil) != tc.paused {
				t.Fatalf("%s after its backlog: pause %+v at phase %s; want paused %t", tc.key, got.Backlog, got.Phase, tc.paused)
			}
		})
	}
}
