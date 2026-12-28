package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAStrandedChildsReentryRecordsItsOwnMoveBackToTodo(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-LINGER", "LEGION-2"
	childEvent := func(seq int64, status, title string, moved bool) intake.DispatchIssue {
		return intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: title,
			Parent: root, Rank: "B", StatusChanged: moved}
	}
	for _, tc := range []struct {
		name  string
		child func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine)
		last  int64
		want  int64
		moved int64
	}{
		{name: "a person's todo at 2, then an edit at 4", last: 4, want: 2,
			child: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine) {
				putIssue(t, pool, strandedChild(root, child, "done", 1))
				confirmNeverMerged(t, pool, root, child)
				apply(t, pool, admission, "child-todo", childEvent(2, "todo", "child", true), engine)
				apply(t, pool, admission, "child-edit", childEvent(4, "todo", "child renamed", false), engine)
			}},
		{name: "a closed child whose edit at 7 is the first event of its todo at 5, its todo at 2 recorded", last: 7, moved: 5,
			child: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine) {
				putIssue(t, pool, strandedChild(root, child, "done", 1))
				confirmNeverMerged(t, pool, root, child)
				apply(t, pool, admission, "child-todo", childEvent(2, "todo", "child", true), engine)
				apply(t, pool, admission, "child-done", childEvent(3, "done", "child", true), engine)
				confirmNeverMerged(t, pool, child)
				apply(t, pool, admission, "child-edit", childEvent(7, "todo", "child renamed", false), engine)
			}},
		{name: "a closed child whose edit at 7 is the first event of its todo at 5, no move recorded", last: 7, moved: 5,
			child: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine) {
				putIssue(t, pool, strandedChild(root, child, "done", 3))
				confirmNeverMerged(t, pool, root, child)
				apply(t, pool, admission, "child-edit", childEvent(7, "todo", "child renamed", false), engine)
			}},
		{name: "a row at todo that names no move, at 4", last: 4, moved: 3,
			child: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine) {
				putIssue(t, pool, strandedChild(root, child, "todo", 4))
				confirmNeverMerged(t, pool, root, child)
			}},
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

			tc.child(t, pool, admission, engine)
			if got := issue(t, pool, child); got.Phase != phase.Done || got.Status != "todo" || got.LastDispatchSeq != tc.last {
				t.Fatalf("%s before its root's re-admission = %s with %s at %d; want it stranded at done with todo, Dispatch's sequence %d",
					child, got.Phase, got.Status, got.LastDispatchSeq, tc.last)
			}

			apply(t, pool, admission, "root-readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", Title: "lingering", Rank: "A", HandedOver: handed, StatusChanged: true}, engine)

			got := issue(t, pool, child)
			if tc.want != 0 {
				if got.Phase != phase.Admitted || got.Generation != 3 || got.ReadmittedGeneration != 3 || got.ReadmittedSeq != tc.want {
					t.Fatalf("%s after its root's re-admission = %s at generation %d, re-admitted at generation %d, sequence %d (Dispatch's %d); want admitted at generation 3, re-admitted at 3, sequence %d",
						child, got.Phase, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.LastDispatchSeq, tc.want)
				}
				stopsAround(t, pool, admission, child, tc.want)
				return
			}
			if got.Phase != phase.Done || got.Generation != 2 || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 {
				t.Fatalf("%s after its root's re-admission = %s at generation %d, re-admitted at generation %d, sequence %d (Dispatch's %d); want it left at done, generation 2, re-admitted at no sequence: nothing proves the move that opened its todo",
					child, got.Phase, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.LastDispatchSeq)
			}
			mu.Lock()
			asked := slices.Contains(rereads, child)
			mu.Unlock()
			if !asked {
				t.Fatalf("the re-reads asked at the root's re-admission = %v; want %s read again, so its event log proves its move", rereads, child)
			}

			parent := root
			reconcileListed(t, pool, admission, []intake.DispatchIssue{provenListing(dispatch.IssueSummary{Key: child, ResolvedRepo: "acme/widgets", Title: "child renamed",
				Status: "todo", Parent: &parent, Rank: "B", LastSeq: tc.last}, tc.moved)}, 10, 10, true)
			got = issue(t, pool, child)
			if got.Phase != phase.Admitted || got.Generation != 3 || got.ReadmittedGeneration != 3 || got.ReadmittedSeq != tc.moved || got.TodoMoveSeq != tc.moved {
				t.Fatalf("%s after the listing whose log proves its move at %d = %s at generation %d, re-admitted at generation %d, sequence %d, move %d; want admitted at generation 3, re-admitted at 3 with that move",
					child, tc.moved, got.Phase, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.TodoMoveSeq)
			}
			stopsAround(t, pool, admission, child, tc.moved)
		})
	}
}

func stopsAround(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string, opened int64) {
	t.Helper()
	ends := endSessions(t, pool, key)
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", fmt.Sprintf("the-stop-at-%d", opened-1), intake.StopReached{Issue: key, By: "OTHER-1",
		Cause: record.StopBacklog, BySeq: 3, Seq: opened - 1}, admission.engine, admission); err != nil {
		t.Fatalf("apply the stop at %d: %v", opened-1, err)
	}
	if got := issue(t, pool, key); got.StoppedBy != "" || endSessions(t, pool, key) != ends {
		t.Fatalf("%s after a stop at %d, sent before its move back to todo at %d = stopped by %q, %d end_session rows (%d before); want no stop and no release",
			key, opened-1, opened, got.StoppedBy, endSessions(t, pool, key), ends)
	}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", fmt.Sprintf("the-stop-at-%d", opened+1), intake.StopReached{Issue: key, By: "OTHER-1",
		Cause: record.StopBacklog, BySeq: 4, Seq: opened + 1}, admission.engine, admission); err != nil {
		t.Fatalf("apply the stop at %d: %v", opened+1, err)
	}
	if got := issue(t, pool, key); got.StoppedBy != "OTHER-1" {
		t.Fatalf("%s after a stop at %d, sent after its move back to todo at %d = stopped by %q; want it held by OTHER-1", key, opened+1, opened, got.StoppedBy)
	}
}

func endSessions(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var n int
	inTx(t, pool, func(tx pgx.Tx) {
		if err := tx.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'`, key).Scan(&n); err != nil {
			t.Fatalf("count the end_session rows of %s: %v", key, err)
		}
	})
	return n
}

func strandedChild(root, child, status string, seq int64) record.Issue {
	parent := root
	return record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "child",
		Tree: root, Parent: &parent, Phase: phase.Done, Generation: 2, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: seq}
}
