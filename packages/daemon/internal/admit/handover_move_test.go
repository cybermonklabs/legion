package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAHandOverReadmitsOnlyOnAMoveBackToTodoThatIsProven(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name     string
		recorded int64
		want     int64
	}{
		{name: "a closed child read at 4, the hand-over write's move at 8, a notice at 6 between the read and the write", want: 8},
		{name: "a child whose move back to todo at 3 its record holds", recorded: 3, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			until := fixedNow.Add(-time.Hour)
			parent := root
			stranded := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
				Title: child, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "B", LastDispatchSeq: 4}
			if tc.recorded != 0 {
				stranded.Status, stranded.DispatchStatus, stranded.TodoMoveSeq = "todo", "todo", tc.recorded
			}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if err := seedPut(context.Background(), tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}); err != nil {
					t.Fatalf("seed root: %v", err)
				}
				if err := seedPut(context.Background(), tx, records, stranded); err != nil {
					t.Fatalf("seed child: %v", err)
				}
				if err := records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}); err != nil {
					t.Fatalf("seed fence: %v", err)
				}
			})
			confirmNeverMerged(t, pool, root, child)

			if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover", intake.Handover{Issue: child, Tree: root, Generation: 1, Seq: 4},
				admission.engine, admission); err != nil {
				t.Fatalf("consume the hand-over: %v", err)
			}
			if tc.recorded != 0 {
				if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 || got.ReadmittedSeq != tc.want {
					t.Fatalf("%s after its hand-over = tree %s, generation %d, re-admitted at %d; want its own tree at generation 2, re-admitted at %d, the move its record holds",
						child, got.Tree, got.Generation, got.ReadmittedSeq, tc.want)
				}
				return
			}
			if got := issue(t, pool, child); got.Generation != 1 || got.ReadmittedSeq != 0 {
				t.Fatalf("%s after its hand-over = generation %d, re-admitted at %d; want it as it stood: its record proves no move back to todo",
					child, got.Generation, got.ReadmittedSeq)
			}

			apply(t, pool, admission, "the-hand-over-write", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 8, Type: "issue.updated", Status: "todo",
				Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, admission.engine)
			if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 || got.ReadmittedSeq != tc.want {
				t.Fatalf("%s after its hand-over write's event at 8 = tree %s, generation %d, re-admitted at %d; want its own tree at generation 2, re-admitted at %d",
					child, got.Tree, got.Generation, got.ReadmittedSeq, tc.want)
			}
			ends := endSessions(t, pool, child)
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "the-notice-at-6", intake.StopReached{Issue: child, By: "OTHER-1",
				Cause: record.StopBacklog, BySeq: 3, Seq: 6}, admission.engine, admission); err != nil {
				t.Fatalf("apply the notice at 6: %v", err)
			}
			if got := issue(t, pool, child); got.StoppedBy != "" || got.Generation != 2 || endSessions(t, pool, child) != ends {
				t.Fatalf("%s after a notice at 6, before its hand-over write at 8 = generation %d stopped by %q, %d end_session rows (%d before); want generation 2 with no stop and no release",
					child, got.Generation, got.StoppedBy, endSessions(t, pool, child), ends)
			}
		})
	}
}
