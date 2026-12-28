package admit

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAStrandedChildsReentryRecordsItsOwnMoveBackToTodo(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-LINGER", "LEGION-2"
	childEvent := func(seq int64, title string, moved bool) intake.DispatchIssue {
		return intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo", Title: title,
			Parent: root, Rank: "B", StatusChanged: moved}
	}
	for _, tc := range []struct {
		name  string
		child func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine)
		want  int64
	}{
		{name: "a person's todo at 2, then an edit at 4", want: 2,
			child: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine) {
				putIssue(t, pool, strandedChild(root, child, "done", 1))
				confirmNeverMerged(t, pool, root, child)
				apply(t, pool, admission, "child-todo", childEvent(2, "child", true), engine)
				apply(t, pool, admission, "child-edit", childEvent(4, "child renamed", false), engine)
			}},
		{name: "a row at todo that names no move, at 4",
			child: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine *workflow.Engine) {
				putIssue(t, pool, strandedChild(root, child, "todo", 4))
				confirmNeverMerged(t, pool, root, child)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			until := fixedNow.Add(time.Hour)
			putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "lingering",
				Tree: root, Phase: phase.Done, Generation: 3, Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1, HandedOver: true})

			tc.child(t, pool, admission, engine)
			if got := issue(t, pool, child); got.Phase != phase.Done || got.Status != "todo" || got.LastDispatchSeq != 4 {
				t.Fatalf("%s before its root's re-admission = %s with %s at %d; want it stranded at done with todo, Dispatch's sequence 4",
					child, got.Phase, got.Status, got.LastDispatchSeq)
			}

			apply(t, pool, admission, "root-readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", Title: "lingering", Rank: "A", HandedOver: handed, StatusChanged: true}, engine)

			got := issue(t, pool, child)
			if tc.want == 0 {
				if got.Phase != phase.Done || got.Generation != 2 || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 {
					t.Fatalf("%s after its root's re-admission = %s at generation %d, re-admitted at generation %d, sequence %d (Dispatch's %d); want it left at done, generation 2, re-admitted at no sequence: nothing proves the move that opened its todo",
						child, got.Phase, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.LastDispatchSeq)
				}
				return
			}
			if got.Phase != phase.Admitted || got.Generation != 3 || got.ReadmittedGeneration != 3 || got.ReadmittedSeq != tc.want {
				t.Fatalf("%s after its root's re-admission = %s at generation %d, re-admitted at generation %d, sequence %d (Dispatch's %d); want admitted at generation 3, re-admitted at 3, sequence %d",
					child, got.Phase, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.LastDispatchSeq, tc.want)
			}
		})
	}
}

func strandedChild(root, child, status string, seq int64) record.Issue {
	parent := root
	return record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "child",
		Tree: root, Parent: &parent, Phase: phase.Done, Generation: 2, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: seq}
}
