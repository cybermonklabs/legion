package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAVerifyingRootsRequestWaitsForItsOpenRunAndThenCarriesThePlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Verifying, "done", 1)
	root.OwnState, root.LingerUntil = record.IssueVerifying, new(fixedNow.Add(30*time.Minute))
	putIssue(t, pool, root)
	mnwSnapshot(t, pool, mnwRoot)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	records := record.NewStore()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		version := record.PlanVersion{Issue: mnwRoot, Generation: 1, Version: 2, ArtifactID: "plan-" + mnwRoot, Source: record.PlanSourceOwner,
			GivenBy: architectToken(t, mnwRoot), GivenAt: fixedNow.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: mnwRoot, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Fix the widget.", State: record.TaskDone, Place: place},
			{Issue: mnwRoot, Generation: 1, Task: "x", PlanVersion: 2, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: mnwRoot, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: mnwRoot, Generation: 1, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
		}
		if err := records.DeletePlan(ctx, tx, mnwRoot, 1); err != nil {
			t.Fatalf("clear the seeded plan of %s: %v", mnwRoot, err)
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", mnwRoot, err)
		}
		at := fixedNow.Add(-30 * time.Minute)
		token := agentToken(t, mnwRoot, "impl-a")
		var err error
		if run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, mnwRoot, 1, "a"), place, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: 4, Task: "Fix the widget."},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "a", Step: place.Position, Kind: place.Kind, Agent: string(token), Generation: 1, StartedAt: &at}
			}}); err != nil {
			t.Fatalf("start the run of a of %s: %v", mnwRoot, err)
		}
	})
	before := mnwState(t, pool, mnwRoot)

	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))

	if after := mnwState(t, pool, mnwRoot); after != before {
		t.Errorf("the request over the open run changed %s:\n before %s\n after  %s\nwant it as it stood until the run ends", mnwRoot, before, after)
	}
	var told []string
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'status', ''), coalesce(payload->>'reason', '') from outbox where issue = $1 and kind = $2 order by id`,
		mnwRoot, string(record.OutboxKindDispatchStatus))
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
	if want := "done: " + workflow.ChangeWaitsForRunsWords(mnwRoot); !slices.Contains(told, want) {
		t.Errorf("the status writes of %s = %q; want one that writes done back saying %q", mnwRoot, told, want)
	}

	inTx(t, pool, func(tx pgx.Tx) {
		if _, _, err := records.EndRun(context.Background(), tx, run.Ref, ""); err != nil {
			t.Fatalf("end the run of a of %s: %v", mnwRoot, err)
		}
	})
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+2, "person"))

	got := issue(t, pool, mnwRoot)
	if got.Generation != 2 || got.NextChange != 2 || got.Tree != mnwRoot {
		t.Fatalf("%s after the run ended and the request came again stands at generation %d with change %d in tree %s; want its change at 2 in its own tree",
			mnwRoot, got.Generation, got.NextChange, got.Tree)
	}
	var carried *record.StoredPlan
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if carried, err = records.Plan(context.Background(), tx, mnwRoot, 2); err != nil {
			t.Fatalf("read the plan of %s at 2: %v", mnwRoot, err)
		}
	})
	x, ok := carried.TaskOf("x")
	a, _ := carried.TaskOf("a")
	if !ok || x.State != record.TaskWaiting && x.State != record.TaskRunning || a.State != record.TaskDone || !a.EndedUnmerged {
		t.Errorf("the change of %s holds a %s (carried unmerged %t) and x %s (held %t); want the version's plan carried: a done and marked, x waiting or started",
			mnwRoot, a.State, a.EndedUnmerged, x.State, ok)
	}
}
