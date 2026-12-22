package daemon

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestParentRuleDaemonCheck is the daemon half of v-parent-rule. It runs a reopened child's
// next change in the same three-level tree and proves who writes each ancestor's status.
func TestParentRuleDaemonCheck(t *testing.T) {
	t.Parallel()
	var a, b parentRuleCheckAncestor
	r := newDoneByChecksRigWith(t, doneByChecksOptions{
		issues: []doneByChecksIssueSpec{{title: "A reports the widgets", verification: doneByChecksVerification,
			number: doneByChecksPull, head: stepRecordsHead}},
		parentStatusRule: true,
		tune:             func(o *overrides) { o.controllerTicks = make(chan time.Time) },
		dispatchURL: func(base string) string {
			b.proxy = newDoneByChecksProxy(t, base)
			a.proxy = newDoneByChecksProxy(t, b.proxy.url)
			a.proxy.watch(doneByChecksIssue, markedForwarded)
			return a.proxy.url
		},
	})
	a.key = r.key
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	parentRuleCheckMerge(r, doneByChecksPull, doneByChecksMergeCommit)
	awaitParentBoardStatus(r, "testing")

	b.key = r.childFiled(doneByChecksIssueSpec{title: "B reports the axles", verification: doneByChecksVerification,
		number: nextChangeWriteChildPull, head: nextChangeWriteChildHead})
	b.parent = a.key
	b.proxy.watch(b.key, markedForwarded)
	r.on(b.key)
	r.walkToMerging(nextChangeWriteChildPull, nextChangeWriteChildHead)
	parentRuleCheckMerge(r, nextChangeWriteChildPull, nextChangeWriteChildMerge)
	awaitParentBoardStatus(r, "testing")

	// B must already belong to A's tree when C is admitted, or admission can attach C to A.
	bRow := r.issueRow(b.key)
	if bRow.Tree != a.key || bRow.Parent == nil || *bRow.Parent != a.key {
		t.Fatalf("B = %+v, want a recorded child of A (%s) before C is filed", bRow, a.key)
	}
	c := r.childFiled(doneByChecksIssueSpec{title: "C reports the pins", verification: doneByChecksVerification,
		number: doneByChecksPinsPull, head: doneByChecksPinsHead})
	r.on(c)
	cRow := r.issueRow(c)
	if cRow.Tree != a.key || cRow.Parent == nil || *cRow.Parent != b.key {
		t.Fatalf("C = %+v, want parent B (%s) and tree A (%s)", cRow, b.key, a.key)
	}
	r.walkToMerging(doneByChecksPinsPull, doneByChecksPinsHead)
	parentRuleCheckMerge(r, doneByChecksPinsPull, doneByChecksPinsMerge)
	awaitParentBoardStatus(r, "testing")

	for _, key := range []string{c, b.key, a.key} {
		r.on(key)
		awaitParentStatusRows(r)
		var before, closed createdIssue
		r.person(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &before)
		r.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, http.StatusOK, &closed)
		r.awaitApplied("the initial close", key, func(event doneByChecksEvent) bool {
			return before.LastSeq < event.Seq && event.Seq <= closed.LastSeq && treeStatusChange(event) == "done"
		})
		r.awaitIssue(key, "the initial close", inPhase(phase.Done))
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "A's closed tree to finish cleanup", func() bool {
		var confirmed bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from tree_lifecycles
			where project = $1 and tree = $2 and cleanup_confirmed_at is not null)`, r.project, a.key).Scan(&confirmed); err != nil {
			t.Fatalf("read A's tree cleanup: %v", err)
		}
		return confirmed
	})
	a.capture(r)
	b.capture(r)
	closedC := parentRuleCheckBoard(r, c, b.key, "done")
	generationC := r.issueRow(c).Generation

	requestNoLingerChild(t, r, c, []string{b.key, a.key})
	parentRuleCheckBoard(r, c, b.key, "todo")
	cWrites := parentRuleCheckWrites(r, c, closedC.LastSeq)
	if len(cWrites) == 0 || treeStatusChange(cWrites[0].doneByChecksEvent) != "todo" || cWrites[0].Actor.Kind != "user" || cWrites[0].Actor.ID != "step-records" {
		t.Fatalf("C's first status write after its close = %+v, want the person's todo", cWrites)
	}
	bReopen, aReopen := b.assert(r, false), a.assert(r, false)
	bRead := r.awaitCloseReadApplied(b.key, "B reopened while C is open", r.awaitProcessed("dispatch", bReopen.factID()),
		parentRuleCheckWaiting(c, 0, 1))
	aRead := r.awaitCloseReadApplied(a.key, "A reopened while B and C are open", r.awaitProcessed("dispatch", aReopen.factID()),
		parentRuleCheckWaiting(b.key, 0, 2))
	b.assert(r, false)
	a.assert(r, false)

	r.on(c)
	r.awaitIssue(c, "write 7 starts C's next change in the original tree", func(issue api.Issue) error {
		row := r.issueRow(c)
		if issue.Phase != phase.Planning || row.Generation != generationC+1 || row.NextChange != row.Generation ||
			row.Tree != a.key || row.Parent == nil || *row.Parent != b.key {
			return fmt.Errorf("C stands at %s, generation %d, next change %d, tree %s, parent %v; want planning, change %d, tree %s, parent %s",
				issue.Phase, row.Generation, row.NextChange, row.Tree, row.Parent, generationC+1, a.key, b.key)
		}
		return nil
	})
	r.walkPlanning()
	r.standIn.open(doneByChecksSecondPull, claim.IssueBranch(c), doneByChecksSecondHead)
	r.awaitProcessed("github", r.publishPull(doneByChecksSecondPull, "opened"))
	r.walkImplementing(doneByChecksSecondHead)
	r.walkTesting(doneByChecksSecondHead)
	r.walkReview(doneByChecksSecondPull, doneByChecksSecondHead)
	architect := r.worker(claim.RoleArchitect)
	if lastLaunch(t, r.rt, architect.token).BootToken != architect.bootToken {
		r.relaunched(architect)
	}
	r.walkSignOff()
	r.walkRetro(doneByChecksSecondHead)
	parentRuleCheckMerge(r, doneByChecksSecondPull, doneByChecksSecondMerge)
	b.assert(r, false)
	a.assert(r, false)
	cDone := parentRuleCheckPass(r, doneByChecksSecondMerge, closedC.LastSeq)
	parentRuleCheckBoard(r, c, b.key, "done")
	r.awaitCloseReadApplied(b.key, "C closed and B has no pass", bRead.recordedAt, parentRuleCheckWaiting(c, 1, 1))
	aRead = r.awaitCloseReadApplied(a.key, "C closed and A has no pass", aRead.recordedAt, parentRuleCheckWaiting(b.key, 1, 2))
	b.assert(r, false)
	a.assert(r, false)

	r.on(b.key)
	bDone := parentRuleCheckPass(r, nextChangeWriteChildMerge, b.seq)
	if audited := b.assert(r, true); cDone.ID >= bDone.ID || audited.ID != bDone.ID {
		t.Fatalf("close events C=%d, B=%d (audited %d), want C before B", cDone.ID, bDone.ID, audited.ID)
	}
	r.awaitCloseReadApplied(a.key, "B closed and A has no pass", aRead.recordedAt,
		parentRuleCheckWaiting(b.key, 2, 2))
	a.assert(r, false)

	r.on(a.key)
	aDone := parentRuleCheckPass(r, doneByChecksMergeCommit, a.seq)
	if audited := a.assert(r, true); bDone.ID >= aDone.ID || audited.ID != aDone.ID {
		t.Fatalf("close events B=%d, A=%d (audited %d), want B before A", bDone.ID, aDone.ID, audited.ID)
	}
	b.assert(r, true)
}

func parentRuleCheckMerge(r *doneByChecksRig, number int, commit string) {
	r.t.Helper()
	at, status, body := r.mergeAndComplete(number, commit)
	if status != http.StatusOK {
		r.t.Fatalf("merge completion of #%d = %d %s, want 200", number, status, body)
	}
	r.awaitCloseReadApplied(r.key, "the merge without a pass", at, noResultAtMerge(doneByChecksCheck, commit))
	r.awaitIssue(r.key, "the merge without a pass", inVerifying)
}

func parentRuleCheckWaiting(child string, done, total int) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		if err := parentSubtree(child, done, total)(read); err != nil {
			return err
		}
		block, found := read.check(doneByChecksCheck)
		if !found || block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonNoResult {
			return fmt.Errorf("%s: check = %+v, want no result", read.issue, block.PassStands)
		}
		return nil
	}
}

func parentRuleCheckPass(r *doneByChecksRig, commit string, after int64) doneByChecksEvent {
	r.t.Helper()
	check := fmt.Sprintf("dispatch://%s/artifact/verification-md#b-%s", r.key, doneByChecksCheck)
	result := r.recordCheck(check, "pass", commit)
	r.awaitCloseReadApplied(r.key, "its own pass", r.awaitResultFact(result), eachPasses(doneByChecksCheck))
	awaitParentBoardStatus(r, "done")
	passed, found, err := r.eventOf(r.key, resultRecorded(result))
	if err != nil || !found {
		r.t.Fatalf("%s: no Dispatch event for result %s: %v", r.key, result, err)
	}
	for _, event := range parentRuleCheckWrites(r, r.key, after) {
		if treeStatusChange(event.doneByChecksEvent) == "done" {
			if event.ID <= passed.ID || event.Actor.Kind != "session" || event.Actor.ID != dispatch.DaemonSession(r.key) {
				r.t.Fatalf("%s closed at %+v, want the daemon after result event %d", r.key, event, passed.ID)
			}
			return event.doneByChecksEvent
		}
	}
	r.t.Fatalf("%s has no close event after sequence %d", r.key, after)
	return doneByChecksEvent{}
}

type parentRuleCheckAncestor struct {
	key, parent string
	proxy       *doneByChecksProxy
	wire        int
	seq         int64
	generation  uint64
}

func (p *parentRuleCheckAncestor) capture(r *doneByChecksRig) {
	r.t.Helper()
	p.seq = parentRuleCheckBoard(r, p.key, p.parent, "done").LastSeq
	p.generation = r.issueRow(p.key).Generation
	p.requireCompletedPlan(r)
	p.drain(r)
	p.wire = len(p.proxy.writesOf())
	if p.wire == 0 {
		r.t.Fatalf("the wire recorder saw no status requests while %s ran its first plan", p.key)
	}
}

func (p parentRuleCheckAncestor) assert(r *doneByChecksRig, closed bool) doneByChecksEvent {
	r.t.Helper()
	p.drain(r)
	p.requireCompletedPlan(r)
	writes := p.proxy.writesOf()[p.wire:]
	events := parentRuleCheckWrites(r, p.key, p.seq)
	if len(events) == 0 || treeStatusChange(events[0].doneByChecksEvent) != "in_progress" ||
		events[0].Actor.Kind != "system" || events[0].Actor.ID != "parent-status-rule" {
		r.t.Fatalf("%s status history = %+v, want a Dispatch system reopen first", p.key, events)
	}
	if !closed {
		if len(events) != 1 || len(writes) != 0 {
			r.t.Fatalf("%s while waiting: status events %+v, daemon requests %v; want only the system reopen and no daemon requests", p.key, events, writes)
		}
		parentRuleCheckBoard(r, p.key, p.parent, "in_progress")
		return events[0].doneByChecksEvent
	}
	if len(events) != 2 || treeStatusChange(events[1].doneByChecksEvent) != "done" ||
		events[1].Actor.Kind != "session" || events[1].Actor.ID != dispatch.DaemonSession(p.key) {
		r.t.Fatalf("%s status history = %+v, want the system reopen and one daemon done", p.key, events)
	}
	accepted := 0
	for _, write := range writes {
		if write.method != http.MethodPatch || write.path != "/api/v1/issues/"+p.key || write.status != "done" {
			r.t.Fatalf("%s daemon requests = %v, want only done PATCH requests", p.key, writes)
		}
		if write.answered == http.StatusOK {
			accepted++
		}
	}
	if accepted != 1 {
		r.t.Fatalf("%s daemon requests = %v, want one accepted done PATCH", p.key, writes)
	}
	parentRuleCheckBoard(r, p.key, p.parent, "done")
	return events[1].doneByChecksEvent
}

func (p parentRuleCheckAncestor) requireCompletedPlan(r *doneByChecksRig) {
	r.t.Helper()
	issue := r.d.state().Issues[p.key]
	if issue.Phase != phase.Done || issue.Generation != p.generation || len(issue.Tasks) == 0 {
		r.t.Fatalf("%s stands at %s generation %d with %d tasks, want done at generation %d with a completed plan",
			p.key, issue.Phase, issue.Generation, len(issue.Tasks), p.generation)
	}
	for _, task := range issue.Tasks {
		if task.State != string(record.TaskDone) {
			r.t.Fatalf("%s task %s = %s, want done", p.key, task.ID, task.State)
		}
	}
}

func (p parentRuleCheckAncestor) drain(r *doneByChecksRig) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, p.key+"'s status outbox to drain", func() bool {
		return outboxRowsOfKind(r.t, r.st.Pool(), p.key, record.OutboxKindDispatchStatus) == 0
	})
}

func parentRuleCheckBoard(r *doneByChecksRig, key, parent, status string) createdIssue {
	r.t.Helper()
	var got struct {
		createdIssue
		Parent string `json:"parent"`
		Status string `json:"status"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &got)
	if got.Key != key || got.Parent != parent || got.Status != status || got.LastSeq == 0 {
		r.t.Fatalf("Dispatch: %s has key %q, parent %q, status %q, sequence %d; want parent %q and status %q",
			key, got.Key, got.Parent, got.Status, got.LastSeq, parent, status)
	}
	return got.createdIssue
}

type parentRuleCheckEvent struct {
	doneByChecksEvent
	Actor dispatch.Actor `json:"actor"`
}

func parentRuleCheckWrites(r *doneByChecksRig, key string, after int64) []parentRuleCheckEvent {
	r.t.Helper()
	var writes []parentRuleCheckEvent
	const limit = 200
	for {
		var events []parentRuleCheckEvent
		r.person(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=%d", key, after, limit), nil, http.StatusOK, &events)
		for _, event := range events {
			after = event.Seq
			if treeStatusChange(event.doneByChecksEvent) != "" {
				writes = append(writes, event)
			}
		}
		if len(events) < limit {
			return writes
		}
	}
}
