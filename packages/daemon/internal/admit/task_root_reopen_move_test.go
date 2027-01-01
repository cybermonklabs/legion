package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestATaskRootReopenRecordsTheMoveItsEventProves(t *testing.T) {
	t.Parallel()
	const root = "LEGION-REOPEN-MOVE"
	for _, tc := range []struct {
		name  string
		moved bool
		named int64
		want  int64
	}{
		{name: "the person's move back to todo at 18 reopens the root", moved: true, want: 18},
		{name: "an edit at 18 that names the move back to todo at 16 reopens the root", named: 16, want: 16},
		{name: "an event at 18 that proves no move back to todo stands for the reopen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			var mu sync.Mutex
			var rereads []string
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Clock: func() time.Time { return fixedNow }, RereadIssue: func(key string) {
					mu.Lock()
					defer mu.Unlock()
					rereads = append(rereads, key)
				}}, log, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, log)
			admission.now = func() time.Time { return fixedNow }
			stored := record.Issue{
				Key: root, Tree: root, Project: testProject, Title: "reopen", Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done,
				Generation: 3, Status: "done", DispatchStatus: "done", LastDispatchSeq: 15, ClosedOnChecksAt: new(fixedNow),
			}
			putIssue(t, pool, stored)

			reopen := intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 18, Type: "issue.updated", Status: "todo", Title: "reopen", Rank: "A",
				HandedOver: true, PersonActor: "alice", StatusChanged: tc.moved, TodoMoveSeq: tc.named}
			if _, err := applyRankedFact(t, intake.WithTaskRootReopen(context.Background(), root, 18), pool, "dispatch", "reopen", reopen, engine, admission); err != nil {
				t.Fatalf("apply the reopen at 18 of %s: %v", root, err)
			}

			got := issue(t, pool, root)
			if tc.want != 0 {
				if got.Generation != 4 || got.ReadmittedGeneration != 4 || got.ReadmittedSeq != tc.want {
					t.Fatalf("%s after its reopen at 18 = generation %d, re-admitted at generation %d, sequence %d; want generation 4 re-admitted at %d, the move back to todo that opened it",
						root, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, tc.want)
				}
				return
			}
			if got.Generation != 3 || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 || got.LastDispatchSeq != 15 {
				t.Fatalf("%s after an event at 18 that proves no move = generation %d, re-admitted at generation %d, sequence %d, Dispatch's %d; want it as it stood at generation 3 and 15",
					root, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.LastDispatchSeq)
			}
			mu.Lock()
			asked := slices.Contains(rereads, root)
			mu.Unlock()
			if !asked {
				t.Fatalf("the re-reads asked = %v; want %s read again, so its event log proves its move", rereads, root)
			}
		})
	}
}
