package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAVerifyingOrphansRequestWaitsForItsOpenRunAndThenCarriesThePlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "backlog", 1)
	root.LingerUntil = new(fixedNow.Add(30 * time.Minute))
	putIssue(t, pool, root)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Verifying, "done", 1)
	child.HandedOver, child.OwnState = false, record.IssueVerifying
	putIssue(t, pool, child)
	mnwSnapshot(t, pool, mnwChild)
	records := record.NewStore()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		version := record.PlanVersion{Issue: mnwChild, Generation: 1, Version: 2, ArtifactID: "plan-" + mnwChild, Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: fixedNow.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: mnwChild, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Fix the widget.", State: record.TaskDone, Place: place},
			{Issue: mnwChild, Generation: 1, Task: "x", PlanVersion: 2, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: mnwChild, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: mnwChild, Generation: 1, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", mnwChild, err)
		}
		at := fixedNow.Add(-30 * time.Minute)
		token := agentToken(t, mnwChild, "impl-a")
		var err error
		if run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, mnwChild, 1, "a"), place, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: 4, Task: "Fix the widget."},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "a", Step: place.Position, Kind: place.Kind, Agent: string(token), Generation: 1, StartedAt: &at}
			}}); err != nil {
			t.Fatalf("start the run of a of %s: %v", mnwChild, err)
		}
	})
	rootBefore := mnwState(t, pool, mnwRoot)

	mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person"))

	if held := issue(t, pool, mnwChild); held.Generation != 1 || held.NextChange != 0 || held.Tree != mnwRoot || deref(held.Parent) != mnwRoot {
		t.Errorf("the request over the open run left %s at generation %d with change %d in tree %s under %q; want it at 1 with no change, in %s under it",
			mnwChild, held.Generation, held.NextChange, held.Tree, deref(held.Parent), mnwRoot)
	}
	if after := mnwState(t, pool, mnwRoot); after != rootBefore {
		t.Errorf("the request over the open run changed %s:\n before %s\n after  %s\nwant it as it stood", mnwRoot, rootBefore, after)
	}

	var told []string
	rows, err := pool.Query(context.Background(), `select payload->>'status', payload->>'reason' from outbox where issue = $1 and kind = $2 order by id`,
		mnwChild, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var status, reason string
		if err := rows.Scan(&status, &reason); err != nil {
			t.Fatal(err)
		}
		told = append(told, status+": "+reason)
	}
	rows.Close()
	if want := "done: " + workflow.ChangeWaitsForRunsWords(mnwChild); !slices.Contains(told, want) {
		t.Errorf("the status writes of %s = %q; want one that writes done back saying %q", mnwChild, told, want)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if _, _, err := records.EndRun(context.Background(), tx, run.Ref, ""); err != nil {
			t.Fatalf("end the run of a of %s: %v", mnwChild, err)
		}
	})
	mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+2, "person"))

	got := issue(t, pool, mnwChild)
	if got.Generation != 2 || got.NextChange != 2 || got.Tree != mnwChild || !claim.IsTreeRoot(got.Key, got.Tree) {
		t.Fatalf("%s after the run ended and the request came again stands at generation %d with change %d in tree %s; want its change at 2, a tree of its own",
			mnwChild, got.Generation, got.NextChange, got.Tree)
	}
	var carried *record.StoredPlan
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if carried, err = records.Plan(context.Background(), tx, mnwChild, 2); err != nil {
			t.Fatalf("read the plan of %s at 2: %v", mnwChild, err)
		}
	})
	x, ok := carried.TaskOf("x")
	if !ok || x.State != record.TaskWaiting {
		t.Errorf("the change of %s holds x %s (held %t), want the plan carried with x waiting", mnwChild, x.State, ok)
	}
}
