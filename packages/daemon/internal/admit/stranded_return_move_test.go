package admit

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestATreesReturnReentersAStrandedChildOnlyOnTheMoveItsLogProvesNow(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-LINGER", "LEGION-2"
	for _, tc := range []struct {
		name   string
		listed int64
		moved  int64
	}{
		{name: "its todo at 2 recorded, then away at 3 and todo at 4, both missed", listed: 4, moved: 4},
		{name: "its todo at 2 recorded, and no later status change", listed: 2, moved: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			var mu sync.Mutex
			var rereads []string
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, Clock: func() time.Time { return fixedNow }, RereadIssue: func(key string) {
					mu.Lock()
					defer mu.Unlock()
					rereads = append(rereads, key)
				}}, log, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, log)
			admission.now = func() time.Time { return fixedNow }
			until := fixedNow.Add(time.Hour)
			putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "lingering",
				Tree: root, Phase: phase.Done, Generation: 3, Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1, HandedOver: true})
			putIssue(t, pool, strandedChild(root, child, "done", 1))
			confirmNeverMerged(t, pool, root, child)
			apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
				Title: "child", Parent: root, Rank: "B", StatusChanged: true}, engine)
			if got := issue(t, pool, child); got.Phase != phase.Done || got.Status != "todo" || got.LastDispatchSeq != 2 || got.TodoMoveSeq != 2 {
				t.Fatalf("%s before its tree's return = %s with %s at %d, move %d; want it stranded at done with todo, its record at its move to todo at 2",
					child, got.Phase, got.Status, got.LastDispatchSeq, got.TodoMoveSeq)
			}

			apply(t, pool, admission, "root-readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", Title: "lingering", Rank: "A", HandedOver: handed, StatusChanged: true}, engine)

			leftOut := func(when string) {
				t.Helper()
				got := issue(t, pool, child)
				if notices := childReenteredNotices(t, pool, child); got.Phase != phase.Done || got.Generation != 2 || got.ReadmittedGeneration != 0 ||
					got.ReadmittedSeq != 0 || got.TodoMoveSeq != 0 || notices != 0 {
					t.Fatalf("%s %s = %s at generation %d, re-admitted at generation %d, sequence %d, move %d, %d child-status notices; want it left at done, generation 2, "+
						"with no move and no notice: its record held the move at 2, and only its event log can tell whether that move opened the todo Dispatch shows now",
						child, when, got.Phase, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.TodoMoveSeq, notices)
				}
			}
			leftOut("after its tree's return")
			mu.Lock()
			asked := 0
			for _, key := range rereads {
				if key == child {
					asked++
				}
			}
			mu.Unlock()
			if asked != 1 {
				t.Fatalf("re-reads of %s asked at its tree's return = %d (all: %v), want 1, so its event log proves the move that opened its current todo", child, asked, rereads)
			}

			parent := root
			summary := dispatch.IssueSummary{Key: child, ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &parent, Rank: "B", LastSeq: tc.listed}
			reconcileListed(t, pool, admission, []intake.DispatchIssue{intake.ListedIssue(summary)}, 10, 10, true)
			leftOut("after a listing whose log read proved no move")
			spPass(t, pool, admission)
			leftOut("after an admission pass")

			for read := 1; read <= 2; read++ {
				reconcileListed(t, pool, admission, []intake.DispatchIssue{provenListing(summary, tc.moved)}, 10, 10, true)
				got := issue(t, pool, child)
				if got.Phase != phase.Admitted || got.Generation != 3 || got.ReadmittedGeneration != 3 || got.ReadmittedSeq != tc.moved || got.TodoMoveSeq != tc.moved {
					t.Fatalf("%s after read %d of its log, which proves its move to todo at %d = %s at generation %d, re-admitted at generation %d, sequence %d, move %d; want admitted at generation 3, re-admitted at 3 with that move",
						child, read, tc.moved, got.Phase, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.TodoMoveSeq)
				}
				if n := childReenteredNotices(t, pool, child); n != 1 {
					t.Fatalf("child-status notices of %s after read %d of its log = %d, want 1: the child re-enters once", child, read, n)
				}
			}
		})
	}
}

func childReenteredNotices(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var n int
	inTx(t, pool, func(tx pgx.Tx) {
		if err := tx.QueryRow(context.Background(), `select count(*) from outbox where kind = 'notice' and issue = $1 and payload->>'kind' = 'child-status'`, key).Scan(&n); err != nil {
			t.Fatalf("count the child-status notices of %s: %v", key, err)
		}
	})
	return n
}
