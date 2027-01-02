package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
)

func TestAChildWaitReusesStoredEntryTextByStepType(t *testing.T) {
	t.Parallel()
	const reason = "Check the deployment manifest change and keep its rollback instructions."
	for _, tc := range []struct {
		name   string
		role   claim.Role
		typ    plan.Type
		at     phase.Phase
		suffix string
		reuse  bool
	}{
		{name: "deployment testing", role: "checker", typ: plan.TypeTesting, at: phase.Step, reuse: true},
		{name: "deployment review", role: "checker", typ: plan.TypeReview, at: phase.Step, suffix: reviewround.CommitSentence(stepCommitW)},
		{name: "built-in reviewer", role: claim.RoleReviewer, typ: plan.TypeReview, at: phase.Reviewing, suffix: reviewround.RoundSentence(stepCommitW)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, tc.at)
			seedPlanSteps(t, pool, root.Key, root.Generation, record.NameAgents(nil, nil, nil, []record.PlanStep{
				{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
				{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 2, Role: string(tc.role), Type: tc.typ},
			}))
			seedAt(t, pool, root, tc.at)
			stored := reason + tc.suffix
			run := seedEntry(t, pool, root.Key, tc.role, record.RunEntry{Entry: 3, Task: stored}, stepClock)
			if run.Mark != record.RunOpen || plan.Type(run.Kept.Type) != tc.typ || run.Entry.Task != stored {
				t.Fatalf("the seeded run = %+v, want an open %s run holding %q", run, tc.typ, stored)
			}
			if given, ok := run.GivenFor(root.Generation); ok {
				t.Fatalf("the seeded run was given %q, want no composed task for generation %d", given, root.Generation)
			}

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				if moved, err := engine.StopForChildren(ctx, tx, *issue, nil, nil); err != nil || moved {
					t.Fatalf("the stop with no open child moved %t, error %v; want no move and no error", moved, err)
				}
				moved, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: "LEGION-209", Status: "todo"}}, nil)
				if err == nil && !moved {
					t.Fatal("the open child did not hold the parent's work")
				}
				return err
			})

			waiting := storedIssue(t, pool, root.Key)
			if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != tc.at {
				t.Fatalf("the parent stands in %s holding %+v, want awaiting_children holding %s", waiting.Phase, waiting.ChildrenWait, tc.at)
			}
			held := waiting.ChildrenWait.Task
			if tc.reuse {
				if held != stored {
					t.Fatalf("the held task = %q, want exactly its stored entry text %q", held, stored)
				}
				return
			}
			if held == "" || strings.Contains(held, reason) {
				t.Fatalf("the held task = %q, want a fresh resume task instead of its stored entry text %q", held, stored)
			}
			if strings.Contains(held, reviewround.CommitLabel) {
				t.Fatalf("the held resume task = %q, want no round suffix before the return decorates it", held)
			}
		})
	}
}
