package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The slot fact of INFRA-3570 (LEGION's ruling of 2026-12-19, asked for INFRA-6532): the
// controller's tick starts a kept request's change on a child in verifying in place, in a tree
// whose root neither runs nor lingers, since the judge's start of a change asks only whether the
// tree lingers (workflow's startChangeIfDue). That start runs no agent outside admission's slots:
// the change stands at admitted, and only the waiting line starts its first phase (record.Waiting's
// LineFirstPhase, workflow's StartFirstPhase), which offers none in a tree that is not live and
// takes a slot when its tree runs. These tests read it through main's own door of a kept request on
// such a child, the controller's todo without the label (strandedRequest).

// ksArtifact is the plan document of mnwChild.
const ksArtifact = "6c1e0a57-2f4b-4d8e-9a31-b5d7c2e8f406"

// ksVerifying records mnwRoot closed at generation 1 with its linger over and its tree's cleanup
// confirmed (mnwClosedRoot), so its tree neither runs nor lingers, and mnwChild under it,
// unlabelled, in verifying at generation 1 with mnwMerged as its merge. Its plan is the owner's
// version 1 of one task a (implementer, reviewer), done, and its checks are read once after its
// entry: check c-after has no result, so the close waits, a read counts, and no read again is due.
func ksVerifying(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	mnwClosedRoot(t, pool, false, false)
	child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Verifying, "testing", 1)
	child.HandedOver = false
	putIssue(t, pool, child)
	mnwSnapshot(t, pool, mnwChild)
	version := record.PlanVersion{Issue: mnwChild, Generation: 1, Version: 1, ArtifactID: ksArtifact, Source: record.PlanSourceOwner,
		GivenBy: architectClaim(t, mnwRoot), GivenAt: fixedNow.Add(-48 * time.Hour)}
	a := record.PlanTask{Issue: mnwChild, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Fix the widget.", State: record.TaskDone,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	steps := []record.PlanStep{
		{Issue: mnwChild, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: mnwChild, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		store := record.NewStore()
		if err := store.DeletePlan(context.Background(), tx, mnwChild, 1); err != nil {
			t.Fatalf("clear the plan of %s: %v", mnwChild, err)
		}
		if err := store.PutPlan(context.Background(), tx, version, []record.PlanTask{a}, steps); err != nil {
			t.Fatalf("record the plan of %s: %v", mnwChild, err)
		}
	})
	noResult := dispatch.CheckBlock{BlockID: "c-after", ArtifactID: "verification-" + mnwChild, When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: mnwMerged.SHA}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: mnwChild, VerificationArtifactID: "verification-" + mnwChild,
		Checks: []dispatch.CheckBlock{noResult}}}
	rcApply(t, pool, admission, "ks-entry-read", intake.CloseChecksRead{Issue: mnwChild, Generation: 1, ReadAt: fixedNow.Add(-time.Hour),
		Answer: &answer})
	if got := issue(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 || got.NextChange != 0 {
		t.Fatalf("%s after the read of its checks = %s at generation %d with change %d, want it waiting in verifying at generation 1",
			mnwChild, got.Phase, got.Generation, got.NextChange)
	}
}

// ksTree is whether mnwRoot's tree is live (record.TreeLive, RequestInPlace's test of a child's
// tree) and whether its root lingers (record.TreeLingers, the judge's start's test).
func ksTree(t *testing.T, pool *pgxpool.Pool, admission *Admission) (live, lingers bool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		store := record.NewStore()
		root, err := store.Issue(context.Background(), tx, mnwRoot)
		if err != nil || root == nil {
			t.Fatalf("read %s: %v (%v)", mnwRoot, root, err)
		}
		if live, err = record.TreeLive(context.Background(), store, tx, *root, admission.engine.GatedSteps()); err != nil {
			t.Fatalf("read whether the tree of %s is live: %v", mnwRoot, err)
		}
		lingers = root.Lingers()
	})
	return live, lingers
}

// ksTick is the controller's tick through the daemon's whole chain (Handlers): the workflow's
// status repair, whose judge of each issue in verifying (judgeEachOnChecks) reaches
// startChangeIfDue, and then admission's pass, which promotes from the waiting line.
func ksTick(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", id, intake.ControllerTick{},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
}

// ksAgents is what could put an agent to work on mnwChild: where it stands, the admission slot it
// holds, every supervise start of it the outbox holds (the rows the outbox runs to launch or wake
// an agent of an issue; no outbox runs in these tests, so a start queued stands), and its place in
// the waiting line or, where the line leaves it, the word the line holds it under.
type ksAgents struct {
	phase  phase.Phase
	slot   bool
	starts []record.SuperviseRequest
	inLine bool
	held   record.HeldReason
}

// ksAgentsOf reads ksAgents of mnwChild as the last fact left it. The line is judged as admission
// judges it (blockers.JudgeLine over record.ReadLineFacts), with none of the releases a pass runs
// first.
func ksAgentsOf(t *testing.T, pool *pgxpool.Pool) ksAgents {
	t.Helper()
	got := ksAgents{phase: issue(t, pool, mnwChild).Phase}
	for _, slot := range slots(t, pool) {
		if slot.Issue == mnwChild {
			got.slot = true
		}
	}
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox where issue = $1 and kind = $2 order by id`,
		mnwChild, string(record.OutboxKindSupervise))
	if err != nil {
		t.Fatalf("read the supervise rows of %s: %v", mnwChild, err)
	}
	defer rows.Close()
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a supervise row of %s: %v", mnwChild, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode supervise row %d of %s: %v", row.ID, mnwChild, err)
		}
		if start, ok := payload.(record.SuperviseRequest); ok && start.Op == "start" {
			got.starts = append(got.starts, start)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the supervise rows of %s: %v", mnwChild, err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.Issues(ctx, tx)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		held, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		_, _, line, heldRows, err := blockers.JudgeLine(ctx, tx, records, testProject, issues, held, facts, nil, time.Now())
		if err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
		for _, entry := range line {
			if entry.Issue.Key == mnwChild {
				got.inLine = true
			}
		}
		for _, row := range heldRows {
			if row.Issue == mnwChild {
				got.held = row.Reason
			}
		}
	})
	return got
}

// ksStartedNoAgent fails the test unless mnwChild's next change is open at generation 2, carrying
// the controller's request, in mnwRoot's tree that is still neither live nor lingering, and nothing
// can put an agent to work on it: it stands at admitted, holds no slot, the outbox holds no start of
// it, and the waiting line offers it nothing.
func ksStartedNoAgent(t *testing.T, pool *pgxpool.Pool, admission *Admission, when string) {
	t.Helper()
	got := issue(t, pool, mnwChild)
	requests := mnwRequests(t, pool, mnwChild)
	live, lingers := ksTree(t, pool, admission)
	agents := ksAgentsOf(t, pool)
	t.Logf("%s: %s in %s (%s, own state %s) at generation %d, change %d; requests %+v; tree live %t, lingers %t; slot %t, starts %+v, in line %t, held %q",
		when, mnwChild, got.Phase, got.Status, got.OwnState, got.Generation, got.NextChange, requests, live, lingers, agents.slot, agents.starts,
		agents.inLine, agents.held)
	if got.Generation != 2 || got.NextChange != 2 || got.Tree != mnwRoot {
		t.Fatalf("%s: %s = generation %d with change %d in tree %s, want its next change open at generation 2 in %s", when, mnwChild,
			got.Generation, got.NextChange, got.Tree, mnwRoot)
	}
	if len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 2 {
		t.Fatalf("%s: the requests of %s = %+v, want the controller's carried by generation 2", when, mnwChild, requests)
	}
	if live || lingers {
		t.Fatalf("%s: the tree of %s is live %t, lingers %t; want it neither", when, mnwRoot, live, lingers)
	}
	if agents.phase != phase.Admitted || agents.slot || len(agents.starts) != 0 || agents.inLine {
		t.Fatalf("%s: %s stands in %s, holds a slot %t, the outbox holds starts %+v, in the waiting line %t; want it at admitted with no slot, "+
			"no start and no place in the line while its tree is not live", when, mnwChild, agents.phase, agents.slot, agents.starts, agents.inLine)
	}
}

// The controller's tick starts a kept request's change on a child in verifying in place while the
// child's root neither runs nor lingers, and no agent works that change until admission gives it a
// slot. The tick's judge (judgeEachOnChecks, startChangeIfDue, StartNextChange) opens generation 2
// carrying the request, and leaves the child at admitted: the same tick's admission pass, and the
// pass of the next tick, hold no slot for it, queue no start of any role of it, and do not offer
// it a place in the waiting line, since a first phase is offered only in a tree that is live
// (record.Waiting). The control, which reads the same four things: once a person's todo re-admits
// the root and admission's promotion opens its tree, the next tick's pass gives the child a slot
// and starts its first phase, and the outbox holds the start of its phase worker, waiting for that
// slot (SuperviseRequest.NeedsSlot).
func TestAKeptChildChangeTheTickStartsInATreeThatIsNotLiveRunsNoAgentOutsideASlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	ksVerifying(t, pool, admission)
	if live, lingers := ksTree(t, pool, admission); live || lingers {
		t.Fatalf("the tree of %s is live %t, lingers %t; want it neither", mnwRoot, live, lingers)
	}
	todo := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
	todo.HandedOver = false
	mnwMoves(t, pool, admission, todo)
	if requests := mnwRequests(t, pool, mnwChild); len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 0 {
		t.Fatalf("the requests of %s after the controller's todo = %+v, want its one request kept, carried by no change", mnwChild, requests)
	}
	if got := issue(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 {
		t.Fatalf("%s after the controller's todo = %s at generation %d, want it kept in verifying at generation 1", mnwChild, got.Phase, got.Generation)
	}

	ksTick(t, pool, admission, "ks-tick-1")
	ksStartedNoAgent(t, pool, admission, "after the tick that starts the change")
	ksTick(t, pool, admission, "ks-tick-2")
	ksStartedNoAgent(t, pool, admission, "after the next tick")

	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
	tick(t, pool, admission, "ks-promotion")
	live, lingers := ksTree(t, pool, admission)
	t.Logf("the tree runs again: %s at generation %d; live %t, lingers %t", mnwRoot, issue(t, pool, mnwRoot).Generation, live, lingers)
	if !live || lingers {
		t.Fatalf("the tree of %s after its todo and the promotion is live %t, lingers %t; want it live", mnwRoot, live, lingers)
	}
	ksTick(t, pool, admission, "ks-tick-3")
	got := issue(t, pool, mnwChild)
	agents := ksAgentsOf(t, pool)
	t.Logf("after the tick once the tree runs: %s in %s (%s) at generation %d, change %d; slot %t, starts %+v, in line %t, held %q",
		mnwChild, got.Phase, got.Status, got.Generation, got.NextChange, agents.slot, agents.starts, agents.inLine, agents.held)
	if got.Generation != 2 || got.NextChange != 2 {
		t.Fatalf("%s once its tree runs = generation %d with change %d, want the change opened at generation 2", mnwChild, got.Generation, got.NextChange)
	}
	var worker bool
	for _, start := range agents.starts {
		if start.Phase == got.Phase && start.Task != "" && start.NeedsSlot {
			worker = true
		}
	}
	if got.Phase == phase.Admitted || !agents.slot || !worker {
		t.Fatalf("%s once its tree runs stands in %s, holds a slot %t, starts %+v; want its first phase started on a slot, its phase worker's start "+
			"waiting for that slot", mnwChild, got.Phase, agents.slot, agents.starts)
	}
}
