package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The architect's ruling dispatch://INFRA-4730/comment/1c8109ec-81e6-452b-8ed0-e732e505e80d, on
// R20 of dispatch://INFRA-3320 ("The return raises the entry as a move back raises one, and the
// daemon checks the entry where each completion and each queued effect commits, so each one of the
// entry before the stop is refused: a stop, a close status and a cleanup among them"): every return
// raises the count of its issue's returns (record.Fence.Returns, raiseReturns), which every queued
// effect carries beside the run and the phase entry (record.OutboxRow.Returns), and an effect whose
// count is below its issue's does nothing where it commits (record.LateAt; the outbox's stopActs
// and podStands read it there, workflow's StopActs for a stop). One test for each return the phase
// entry alone left open, and one for each of the two it already raised: a person's stop of
// LEGION-208, then the return. Each effect the stop queued that acts — the suspend of each claim
// and the suspension of the pod — is late at the fence LEGION-208 stands at after the return, and
// a stop of a claim stops nothing there by the rule the outbox runs where the stop commits; each
// fenced row the return queued is not late. Control: with raiseReturns writing nothing, each test
// but the parent's in awaiting_children (whose phase entry the return still raises, ruling (n) of
// dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024) fails on the stop's effects,
// and every test fails on the count.

// rcRow is one outbox row of the issue a case returns, its payload decoded as the outbox decodes
// it, with the count of returns its row carries (record.DecodeOutboxPayload).
type rcRow struct {
	id      int64
	payload record.OutboxPayload
}

// rcLastID is the id of the newest outbox row, 0 for none.
func rcLastID(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the newest outbox id: %v", err)
	}
	return id
}

// rcRowsOf is every outbox row of key above after and, where upTo is not 0, at or below it, step
// records aside, each read with the count of returns its column holds.
func rcRowsOf(t *testing.T, pool *pgxpool.Pool, key string, after, upTo int64) []rcRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, kind, issue, payload, returns from outbox
		where issue = $1 and id > $2 and ($3 = 0 or id <= $3) and kind <> $4 order by id`, key, after, upTo, string(record.OutboxKindStepRecord))
	if err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	defer rows.Close()
	var out []rcRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.Returns); err != nil {
			t.Fatalf("scan an outbox row of %s: %v", key, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode outbox row %d: %v", row.ID, err)
		}
		out = append(out, rcRow{id: row.ID, payload: payload})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	return out
}

// rcActs says whether payload stops or takes away something of its issue's run: a supervise
// request that stops a claim, the pod's suspension, an issue's release, or a retention end.
func rcActs(payload record.OutboxPayload) bool {
	switch value := payload.(type) {
	case record.SuperviseRequest:
		return value.Stops()
	case record.IssueSuspend, record.IssueRelease, record.RetentionEnd:
		return true
	}
	return false
}

// rcFence is key's fence as the store holds it now (record.ReadFence).
func rcFence(t *testing.T, pool *pgxpool.Pool, key string) record.Fence {
	t.Helper()
	var fence record.Fence
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		fence, err = record.ReadFence(t.Context(), tx, record.NewStore(), key, false)
		return err
	})
	return fence
}

// rcStop applies a person's backlog on key, and answers the fence key stood at before it and the
// ids that bound the rows it queued: above called, at or below stopped.
func rcStop(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (before record.Fence, called, stopped int64) {
	t.Helper()
	before, called = rcFence(t, pool, key), rcLastID(t, pool)
	applyFacts(t, pool, engine)("rc-stop", rcReading(key, 2, "backlog"))
	return before, called, rcLastID(t, pool)
}

// rcReading is Dispatch showing key, the labelled root these cases record, at status, at seq.
func rcReading(key string, seq int64, status string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated", Status: status, Title: "parent",
		Rank: "U", HandedOver: true}
}

// rcAssertLate holds the return of key after a stop that queued the rows above called and up to
// stopped, from before, the fence key stood at before the stop: every effect of the stop that acts
// is late at the fence key stands at now (record.LateAt), and a stop of a claim stops nothing there
// (StopActs, the rule the outbox's stopActs applies where the stop commits); every fenced row the
// return queued is not late; the count of returns stands one above before's, at the same run; and
// the phase entry moved only where entryRaised says the return raises it.
func rcAssertLate(t *testing.T, pool *pgxpool.Pool, key string, before record.Fence, called, stopped int64, entryRaised bool) {
	t.Helper()
	fence := rcFence(t, pool, key)
	acts := 0
	for _, row := range rcRowsOf(t, pool, key, called, stopped) {
		if !rcActs(row.payload) {
			continue
		}
		acts++
		queued, _ := record.FenceOf(row.payload)
		if !record.LateAt(fence, row.payload) {
			t.Errorf("%s stands at %+v after its return, and the stop's %T row %d, queued at %+v, is not late there: it would act on the work the return brought back",
				key, fence, row.payload, row.id, queued)
		}
		if stop, ok := row.payload.(record.SuperviseRequest); ok && StopActs(row.id, stop, 0, &fence) {
			t.Errorf("the stop's suspend of the %s (row %d, queued at %+v) still stops its claim at %+v, the fence %s stands at after its return",
				stop.Role, row.id, queued, fence, key)
		}
	}
	if acts == 0 {
		t.Fatalf("premise: the person's stop of %s queued no stop of a claim, pod suspension, release or retention end", key)
	}
	for _, row := range rcRowsOf(t, pool, key, stopped, 0) {
		if record.LateAt(fence, row.payload) {
			queued, _ := record.FenceOf(row.payload)
			t.Errorf("the return's own %T row %d, queued at %+v, is late at %+v: every row a return queues carries the count it raised",
				row.payload, row.id, queued, fence)
		}
	}
	if fence.Generation != before.Generation || fence.Returns != before.Returns+1 {
		t.Errorf("%s stands at %+v after its return, want run %d with %d returns: every return raises the count of its issue's returns",
			key, fence, before.Generation, before.Returns+1)
	}
	if raised := fence.Entry != before.Entry; raised != entryRaised {
		t.Errorf("%s stands at entry %d after its return from entry %d: raised %t, want %t", key, fence.Entry, before.Entry, raised, entryRaised)
	}
}

// A root still in the line, which has made no first start, returns to the line: its promotion,
// not the return, starts its architect (queuedRoot), so the return raises no phase entry.
func TestTheReturnOfARootStillInTheLineLeavesItsStopsEffectsLate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.Admitted, 42, func(issue *record.Issue) { issue.HandedOver, issue.HoldsGate = true, true })

	before, called, stopped := rcStop(t, pool, engine, cwParent)
	var queued bool
	onStored(t, pool, engine, cwParent, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		back := issue
		back.Status = "todo"
		var err error
		queued, err = engine.queuedRoot(ctx, tx, back)
		return err
	})
	if !queued {
		t.Fatalf("premise: %s would not stand in the line once back at todo", cwParent)
	}
	applyFacts(t, pool, engine)("rc-return", rcReading(cwParent, 3, "todo"))

	if got := storedIssue(t, pool, cwParent); got.Phase != phase.Admitted || got.Status != "todo" {
		t.Fatalf("the returned root stands in %s at %s, want admitted at todo, in the line", got.Phase, got.Status)
	}
	rcAssertLate(t, pool, cwParent, before, called, stopped, false)
}

// A root waiting on a person comes back waiting: the resume of the person's answer, not the return,
// raises its next entry (ResumeAwaitedRoot), so the return raises none.
func TestTheReturnOfARootWaitingOnAPersonLeavesItsStopsEffectsLate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.AwaitingPerson, 42, func(issue *record.Issue) {
		issue.HandedOver, issue.HoldsGate, issue.Status = true, true, "in_progress"
		issue.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 1}}
	})
	rwSeedRows(t, pool)

	before, called, stopped := rcStop(t, pool, engine, cwParent)
	applyFacts(t, pool, engine)("rc-return", rcReading(cwParent, 3, "in_progress"))

	if got := storedIssue(t, pool, cwParent); got.Phase != phase.AwaitingPerson || got.Awaiting == nil {
		t.Fatalf("the returned root stands in %s waiting on %+v, want awaiting_person on its question", got.Phase, got.Awaiting)
	}
	rcAssertLate(t, pool, cwParent, before, called, stopped, false)
}

// An issue in merging whose merge landed while it was out of work has no worker to start
// (runOwner, PhaseFinished): the return takes the merge into verifying, and a passing read of its
// checks queues its close (the project runs no production check here), and the return raises no
// entry, since the merger's row is one the entry sweep weighs.
func TestTheReturnOfAMergedIssueInMergingLeavesItsStopsEffectsLate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3,
		ReviewAppLogin: testReviewApp, Repositories: testRepositories, Clock: func() time.Time { return now }}, nil)
	cwSeedParent(t, pool, cwParent, phase.Merging, 42, func(issue *record.Issue) { issue.HandedOver, issue.HoldsGate = true, true })
	rwSeedRows(t, pool)

	before, called, stopped := rcStop(t, pool, engine, cwParent)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: cwParent, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + cwParent, HeadSHA: "head", MergeSHA: "c0de", Failing: []string{}})
	apply := applyFacts(t, pool, engine)
	apply("rc-return", rcReading(cwParent, 3, "in_progress"))
	returned := storedIssue(t, pool, cwParent)
	apply("rc-read", intake.CloseChecksRead{Issue: cwParent, Generation: returned.Generation, ReadAt: now.Add(time.Minute),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: cwParent}}})

	got := storedIssue(t, pool, cwParent)
	if got.Phase != phase.Verifying || got.PendingClose == nil {
		t.Fatalf("the returned merged issue stands in %s with close %+v, want verifying with its close queued", got.Phase, got.PendingClose)
	}
	rcAssertLate(t, pool, cwParent, before, called, stopped, false)
}

// A held issue that Dispatch shows back in work at a status other than todo comes back held: it
// revives the claims beside the held phase's, and the hold's own end starts that phase's worker,
// so the return raises no entry.
func TestTheReturnOfAHeldIssueAtAStatusOtherThanTodoLeavesItsStopsEffectsLate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	hold := &record.Hold{From: phase.Testing, Reason: record.HoldEscalated}
	cwSeedParent(t, pool, cwParent, phase.Held, 42, func(issue *record.Issue) {
		issue.HandedOver, issue.HoldsGate, issue.Hold, issue.Status = true, true, hold, "in_progress"
	})
	rwSeedRows(t, pool)

	before, called, stopped := rcStop(t, pool, engine, cwParent)
	applyFacts(t, pool, engine)("rc-return", rcReading(cwParent, 3, "in_progress"))

	if got := storedIssue(t, pool, cwParent); got.Phase != phase.Held || got.Hold == nil || *got.Hold != *hold {
		t.Fatalf("the returned issue stands in %s held %+v, want held from testing as it was", got.Phase, got.Hold)
	}
	rcAssertLate(t, pool, cwParent, before, called, stopped, false)
}

// A member the first boot brings back whose open Dispatch child holds the start of the phase it
// stands in waits in awaiting_children holding that start (ReturnMemberToWork): no claim of it
// starts, and the return raises no entry.
func TestTheReturnOfAMemberHeldForItsChildrenLeavesItsStopsEffectsLate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.Implementing, 42, func(issue *record.Issue) { issue.HandedOver, issue.HoldsGate = true, true })
	rwSeedRows(t, pool)

	before, called, stopped := rcStop(t, pool, engine, cwParent)
	mirrorChild(t, pool, cwChild, cwParent, "todo", 3)
	var held bool
	onStored(t, pool, engine, cwParent, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		var err error
		held, err = engine.ReturnMemberToWork(ctx, tx, issue, rcReading(cwParent, issue.LastDispatchSeq, "in_progress"))
		return err
	})

	got := storedIssue(t, pool, cwParent)
	if !held || got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("the member brought back = held %t, phase %s, held start %+v; want awaiting_children holding implementing", held, got.Phase, got.ChildrenWait)
	}
	rcAssertLate(t, pool, cwParent, before, called, stopped, false)
}

// A parent a stop left in awaiting_children comes back holding the start its wait holds, and its
// return raises the entry of the worker of that start as well (raiseReturnEntry, ruling (n)).
func TestTheReturnOfAParentInAwaitingChildrenLeavesItsStopsEffectsLate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Implementing)
	rwSeedRows(t, pool)
	mirrorChild(t, pool, cwChild, cwParent, "todo", 1)

	before, called, stopped := rcStop(t, pool, engine, cwParent)
	applyFacts(t, pool, engine)("rc-return", rcReading(cwParent, 3, "todo"))

	if got := storedIssue(t, pool, cwParent); got.Phase != phase.AwaitingChildren || !sameChildrenWait(got.ChildrenWait, waiting.ChildrenWait) {
		t.Fatalf("the returned parent stands in %s holding %+v, want awaiting_children holding %+v", got.Phase, got.ChildrenWait, waiting.ChildrenWait)
	}
	rcAssertLate(t, pool, cwParent, before, called, stopped, true)
}

// An issue in accepting has no worker to start: the acceptance is the architect's, and the return
// raises the phase entry of no role, the implementer's no more than the architect's, since neither
// enters a phase there. The architect's and the implementer's rows stand as they were, and no start
// the return queues hands any role a task or an entry.
func TestTheReturnOfAnIssueInAcceptingLeavesItsStopsEffectsLate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.Accepting, 42, func(issue *record.Issue) { issue.HandedOver, issue.HoldsGate = true, true })
	rwSeedRows(t, pool)

	before, called, stopped := rcStop(t, pool, engine, cwParent)
	applyFacts(t, pool, engine)("rc-return", rcReading(cwParent, 3, "todo"))

	if at := issueAt(t, pool, cwParent); at != phase.Accepting {
		t.Fatalf("the returned issue stands in %s, want accepting", at)
	}
	rcAssertLate(t, pool, cwParent, before, called, stopped, false)
	for _, row := range []struct {
		role  claim.Role
		entry int64
		task  string
	}{
		{claim.RoleImplementer, rwImplementerEntry, rwImplementerTask},
		{claim.RoleArchitect, rwArchitectEntry, "design it"},
	} {
		if got := phaseRowOf(t, pool, row.role); got.Entry != row.entry || got.EntryTask != row.task {
			t.Errorf("the %s's row after the return = entry %d, task %q; want entry %d and its task as they were", row.role, got.Entry, got.EntryTask, row.entry)
		}
	}
	for _, start := range superviseRowsOf(t, pool, cwParent, "start") {
		if start.Task != "" || start.Entry != 0 {
			t.Errorf("the return queued a start of the %s with entry %d and task %q, want none that hands work: no worker is started", start.Role, start.Entry, start.Task)
		}
	}
}
