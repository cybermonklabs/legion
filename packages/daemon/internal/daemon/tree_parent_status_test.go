package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestParentWithoutOwnOpenTasksWritesNoStatusUntilLastChildAndChecksPass(t *testing.T) {
	t.Parallel()
	ticks := make(chan time.Time)
	clock := &replayClock{}
	workingPlan := doneByChecksIssueSpec{title: "Balance a running control panel", number: doneByChecksGadgetsPull, head: doneByChecksGadgetsHead}
	r, writes := newParentStatusRig(t, ticks, clock, workingPlan)
	parent := r.key
	workingParent := r.issues[1].key
	r.on(workingParent)
	r.walkPlanning()
	workingChild := fileParentStatusChild(r, workingParent, "Retain the isolated dial", "icebox")
	r.awaitApplied("the control parent's child is open", workingChild, func(event doneByChecksEvent) bool {
		return treeStatusChange(event) == "icebox"
	})
	r.walkImplementing(workingPlan.head)
	awaitParentBoardStatus(r, "testing")
	workingTester := r.worker(claim.RoleTester)
	r.taskOf(workingTester)
	r.on(parent)
	middle := fileParentStatusChild(r, parent, "An intermediate specification", "done")
	grandchild := fileParentStatusChild(r, middle, "Follow the upstream prototype", "backlog")
	r.walkPlanning()
	r.walkImplementing(stepRecordsHead)
	awaitParentBoardStatus(r, "testing")
	r.walkTesting(stepRecordsHead)
	r.walkReviewToMerging(doneByChecksPull, stepRecordsHead)
	// The same parent and grandchild are already present while the parent's own task writes retro.
	awaitParentBoardStatus(r, "retro")
	before := parentStatusWrites(r, parent, 0)
	if len(before) == 0 || before[len(before)-1].Status != "retro" {
		t.Fatalf("daemon status writes during the parent's own execution: %v, want retro last", before)
	}
	fence := before[len(before)-1].Seq
	awaitParentStatusRows(r)
	baseline := len(writes.writesOf())
	merged := r.mergeOf(parent, doneByChecksPull, doneByChecksMergeCommit)
	ownerRig := &ownerStepsRig{stepRecordsRig: r.stepRecordsRig}
	plan := ownerRig.storedPlan(parent, r.issueRow(parent).Generation)
	if plan == nil || len(plan.Tasks) != 1 || plan.Tasks[0].State != record.TaskDone {
		t.Fatalf("the waiting parent's one task is not done: %+v", plan)
	}
	read := r.awaitCloseRead(parent, "the merge while its grandchild is backlogged", merged, parentSubtree(middle, 1, 2))
	waited := r.storedWait(parent).ChildWaitSince
	if waited == nil {
		t.Fatal("the daemon did not record the wait on the grandchild")
	}
	awaitParentStatusRows(r)
	assertNoParentStatusWrite(r, fence)
	r.restart()
	read = r.awaitCloseRead(parent, "the restart", read.readAt, parentSubtree(middle, 1, 2))
	r.stopParentWaitOwner()
	r.assertParentWaitTicks(ticks, clock, *waited, fence, workingTester.token)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the recovery read to finish before the child event", func() bool {
		r.bringParentWaitEffectsDue(clock)
		return outboxRowsOfKind(t, r.st.Pool(), parent, record.OutboxKindCloseRead) == 0
	})
	cue := clock.Now()

	changed := func(event doneByChecksEvent) bool { return treeStatusChange(event) == "icebox" }
	r.person(http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]string{"status": "icebox"}, http.StatusOK, nil)
	r.awaitApplied("the grandchild's move to icebox", grandchild, changed)
	r.bringParentWaitEffectsDue(clock)
	read = r.awaitCloseRead(parent, "the grandchild's move to icebox", cue, parentSubtree(middle, 1, 2))
	assertNoParentStatusWrite(r, fence)
	assertParentWireWrites(r, writes, baseline, nil)

	changed = func(event doneByChecksEvent) bool { return treeStatusChange(event) == "done" }
	r.person(http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]string{"status": "done"}, http.StatusOK, nil)
	r.awaitApplied("the grandchild's close", grandchild, changed)
	r.bringParentWaitEffectsDue(clock)
	r.awaitCloseRead(parent, "the last descendant's close", read.readAt, parentSubtree(middle, 2, 2))
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to show the parent testing after its last descendant closed", func() bool {
		r.bringParentWaitEffectsDue(clock)
		status, err := r.dispatchStatus(parent)
		return err == nil && status == "testing"
	})
	assertParentWireWrites(r, writes, baseline, []string{"testing"})
	cue = clock.Now()
	r.awaitResultFact(r.record("pass", doneByChecksMergeCommit))
	r.bringParentWaitEffectsDue(clock)
	r.awaitCloseRead(parent, "the parent's required pass", cue, eachPasses(doneByChecksCheck))
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to show the checked parent as done", func() bool {
		r.bringParentWaitEffectsDue(clock)
		status, err := r.dispatchStatus(parent)
		return err == nil && status == record.DoneStatus
	})
	r.awaitIssue(parent, "the parent's required pass", inPhase(phase.Done))
	events := parentStatusWrites(r, parent, fence)
	if len(events) != 2 || events[0].Status != "testing" || events[1].Status != "done" {
		t.Fatalf("daemon status writes after the last descendant closed = %v, want testing and done", events)
	}
	assertParentWireWrites(r, writes, baseline, []string{"testing", "done"})
}

func TestAParentArchitectsDeclaredChildWaitWakesItAtTheDeadline(t *testing.T) {
	t.Parallel()
	clock := &replayClock{}
	r, _ := newParentStatusRig(t, make(chan time.Time), clock)
	parent := r.key
	child := fileParentStatusChild(r, parent, "The open child", "backlog")
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merged := r.mergeOf(parent, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(parent, "the merge with an open child", merged, parentSubtree(child, 0, 1))
	architect := r.worker(claim.RoleArchitect)
	prepared := clock.Now().UTC().Truncate(time.Second)
	due := prepared.Add(24 * time.Hour)
	waitingOn := "the child " + child + " to close"
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: architect.token, SessionID: architect.session, Secret: architect.secret,
		WaitingOn: waitingOn, WakeAt: due.Format(time.RFC3339),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("the parent architect's declaration returned %d %s, want 200", status, body)
	}
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); err != nil || declared.Wait == nil || declared.Wait.ID == "" {
		t.Fatalf("the parent architect's declared wait = %+v, decode error %v", declared.Wait, err)
	}
	id := declared.Wait.ID
	architect.endTurn()
	clock.set(due.Add(-time.Second))
	if sentTimeTask(architect, id) {
		t.Fatal("the parent architect received its wait-time task before its deadline")
	}
	clock.set(due)
	updated, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now()
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2 and next_at = $3`, parent, id, due)
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("bring the single architect timer due: rows %d, err %v", updated.RowsAffected(), err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the parent architect to receive its wait-time task", func() bool {
		r.bringParentWaitEffectsDue(clock)
		return sentTimeTask(architect, id)
	})
}

func TestARepairedParentAtPhaseDoneIsWrittenDoneOnceItsLastChildCloses(t *testing.T) {
	t.Parallel()
	r, writes := newParentStatusRig(t, make(chan time.Time), &replayClock{})
	parent := r.key
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	r.mergeOf(parent, doneByChecksPull, doneByChecksMergeCommit)
	closesOnPassOf(r, doneByChecksCheck, doneByChecksMergeCommit)
	awaitParentStatusRows(r)
	baseline := len(writes.writesOf())
	generation := r.d.state().Issues[parent].Generation

	child := fileParentStatusChild(r, parent, "Switch the downstream calculator", "backlog")
	var reopened createdIssue
	r.restartWith(func() {
		r.dispatch.stop()
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
		r.dispatch.start()
		r.person(http.MethodGet, "/api/v1/issues/"+parent, nil, http.StatusOK, &reopened)
	})
	awaitParentBoardStatus(r, "in_progress")
	r.awaitIssue(parent, "repair not opening another run", func(issue api.Issue) error {
		if issue.Phase != phase.Done || issue.Generation != generation || issue.Status != "in_progress" {
			return fmt.Errorf("parent after repair: %s generation %d at %s", issue.Phase, issue.Generation, issue.Status)
		}
		return nil
	})
	failed := r.awaitResultFact(r.record("fail", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(parent, "the failed check after repair", failed, parentCheckFailed)
	assertNoParentStatusWrite(r, reopened.LastSeq)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "done"}, http.StatusOK, nil)
	closed := r.awaitApplied("the repaired parent's last child closed", child, func(event doneByChecksEvent) bool { return treeStatusChange(event) == "done" })
	r.awaitCloseRead(parent, "the child's close with a failed check", closed, func(read doneByChecksRead) error {
		if err := parentSubtree(child, 1, 1)(read); err != nil {
			return err
		}
		return parentCheckFailed(read)
	})
	assertNoParentStatusWrite(r, reopened.LastSeq)
	assertParentWireWrites(r, writes, baseline, nil)
	closesOnPassOf(r, doneByChecksCheck, r.standIn.commitOnMain(doneByChecksPassCommit))
	assertSingleParentClose(r, reopened.LastSeq)
	r.restart()
	assertSingleParentClose(r, reopened.LastSeq)
	(&ownerStepsRig{stepRecordsRig: r.stepRecordsRig}).waitBoots(3)
	assertParentWireWrites(r, writes, baseline, []string{"done"})
}

func TestALeafClosesWhenItsStatusRowsFirstRunAfterItsRecordIsDone(t *testing.T) {
	t.Parallel()
	r, proxy := newParentStatusRig(t, make(chan time.Time), &replayClock{})
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	awaitParentBoardStatus(r, "retro")
	awaitParentStatusRows(r)
	baseline := len(proxy.writesOf())
	r.heldOutbox.hold(r.key, record.OutboxKindDispatchStatus)
	merged := r.mergeOf(r.key, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(r.key, "the leaf's merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	passed := r.awaitResultFact(r.record("pass", doneByChecksMergeCommit))
	r.awaitCloseRead(r.key, "the leaf's check passed", passed, eachPasses(doneByChecksCheck))
	r.awaitIssue(r.key, "the leaf's record closed before its status rows ran", inPhase(phase.Done))
	if shown, err := r.dispatchStatus(r.key); err != nil || shown != "retro" {
		t.Fatalf("Dispatch before releasing the status rows = %q, %v; want retro", shown, err)
	}
	r.heldOutbox.releaseKind(r.key, record.OutboxKindDispatchStatus)
	awaitParentStatusRows(r)
	if shown, err := r.dispatchStatus(r.key); err != nil || shown != "done" {
		t.Fatalf("Dispatch after the leaf's close and status rows = %q, %v; want done", shown, err)
	}
	assertParentWireWrites(r, proxy, baseline, []string{"testing", "done"})
}

func TestAWaitingParentsNextChangeWritesTodoFromItsShownStatus(t *testing.T) {
	t.Parallel()
	r, proxy := newParentStatusRig(t, make(chan time.Time), &replayClock{})
	child := fileParentStatusChild(r, r.key, "Retain the intermediate child", "done")
	fileParentStatusChild(r, child, "Retain the independent descendant work", "backlog")
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	awaitParentBoardStatus(r, "retro")
	awaitParentStatusRows(r)
	baseline := len(proxy.writesOf())
	merged, status, body := r.mergeAndComplete(doneByChecksPull, doneByChecksMergeCommit)
	if status != http.StatusOK {
		t.Fatalf("merger completion = %d %s, want 200", status, body)
	}
	r.awaitCloseRead(r.key, "the parent waiting for its descendant", merged, parentSubtree(child, 1, 2))
	generation := r.issueRow(r.key).Generation
	failed := r.awaitResultFact(r.record("fail", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(r.key, "the parent's failed check", failed, parentCheckFailed)
	r.awaitIssue(r.key, "the parent's next change started", func(issue api.Issue) error {
		if issue.Generation != generation+1 {
			return fmt.Errorf("generation = %d, want %d", issue.Generation, generation+1)
		}
		return nil
	})
	awaitParentStatusRows(r)
	writes := proxy.writesOf()[baseline:]
	for _, write := range writes {
		if write.status == "todo" && write.answered == http.StatusOK {
			return
		}
	}
	t.Fatalf("the waiting parent's next change sent %v, want an accepted todo write from retro", writes)
}

func newParentStatusRig(t *testing.T, ticks chan time.Time, clock *replayClock, other ...doneByChecksIssueSpec) (*doneByChecksRig, *doneByChecksProxy) {
	t.Helper()
	var proxy *doneByChecksProxy
	r := newDoneByChecksRigWith(t, doneByChecksOptions{
		issues: append([]doneByChecksIssueSpec{{title: doneByChecksTitle, verification: doneByChecksVerification,
			number: doneByChecksPull, head: stepRecordsHead}}, other...),
		tune: func(o *overrides) {
			o.controllerTicks, o.clock, o.outboxSweep = ticks, clock, 50*time.Millisecond
		},
		dispatchURL: func(base string) string {
			proxy = newDoneByChecksProxy(t, base)
			proxy.watch(doneByChecksIssue, markedForwarded)
			return proxy.url
		},
	})
	return r, proxy
}

func assertParentWireWrites(r *doneByChecksRig, proxy *doneByChecksProxy, after int, want []string) {
	t := r.t
	t.Helper()
	awaitParentStatusRows(r)
	writes := proxy.writesOf()[after:]
	if len(writes) != len(want) {
		t.Fatalf("%s sent status requests %v, want %v", r.key, writes, want)
	}
	for i, write := range writes {
		if write.status != want[i] || write.answered != http.StatusOK {
			t.Fatalf("%s status requests = %v, want accepted %v", r.key, writes, want)
		}
	}
}

// The proxy counts a write only after Dispatch answered it, so a read of Dispatch can see the
// status before the count does; the daemon finishes the row only after that answer reached it.
func awaitParentStatusRows(r *doneByChecksRig) {
	r.t.Helper()
	testwait.Eventually(r.t, "the parent's status outbox to finish", func() bool {
		return outboxRowsOfKind(r.t, r.st.Pool(), r.key, record.OutboxKindDispatchStatus) == 0
	})
}

func fileParentStatusChild(r *doneByChecksRig, parent, title, status string) string {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title, "parent": parent}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": status}, http.StatusOK, nil)
	return child.Key
}

func awaitParentBoardStatus(r *doneByChecksRig, want string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "Dispatch to show "+r.key+" "+want, func() bool {
		got, err := r.dispatchStatus(r.key)
		return err == nil && got == want
	})
}

func treeStatusChange(event doneByChecksEvent) string {
	if event.Type != "issue.updated" && event.Type != "issue.closed" {
		return ""
	}
	var payload struct {
		Status  string   `json:"status"`
		Changed []string `json:"changed"`
	}
	if json.Unmarshal(event.Payload, &payload) == nil {
		if event.Type == "issue.closed" {
			return payload.Status
		}
		for _, field := range payload.Changed {
			if field == "status" {
				return payload.Status
			}
		}
	}
	return ""
}

func parentStatusWrites(r *doneByChecksRig, key string, after int64) []intake.DispatchIssue {
	r.t.Helper()
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil))
	facts := issueFactsOf(loggedEventsAfter(r.t, client, key, after))
	return slices.DeleteFunc(facts, func(fact intake.DispatchIssue) bool {
		return !fact.DaemonActor || !fact.StatusChanged
	})
}

func assertNoParentStatusWrite(r *doneByChecksRig, after int64) {
	r.t.Helper()
	if writes := parentStatusWrites(r, r.key, after); len(writes) != 0 {
		r.t.Fatalf("daemon status writes of %s while it waits: first at sequence %d, status %s; want none", r.key, writes[0].Seq, writes[0].Status)
	}
}

func assertSingleParentClose(r *doneByChecksRig, after int64) {
	r.t.Helper()
	writes := parentStatusWrites(r, r.key, after)
	if len(writes) != 1 || writes[0].Status != record.DoneStatus {
		r.t.Fatalf("daemon status writes of %s after its child closed: %v, want exactly done", r.key, writes)
	}
}

func parentCheckFailed(read doneByChecksRead) error {
	check, found := read.check(doneByChecksCheck)
	if !found || check.PassStands.Reason != dispatch.PassStandsReasonFail {
		return fmt.Errorf("check after repair = %+v, want a recorded fail", check.PassStands)
	}
	return nil
}

func parentSubtree(child string, done, total int) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		got, found := read.child(child)
		if !found || got.SubtreeDone != done || got.SubtreeTotal != total {
			return fmt.Errorf("read child %s subtree %+v, want %d done of %d", child, got, done, total)
		}
		return nil
	}
}

func (r *doneByChecksRig) stopParentWaitOwner() {
	t := r.t
	t.Helper()
	owner := r.worker(claim.RoleArchitect)
	before := r.d.claim(owner.token)
	ready := terminalEventID(supervise.Claim{Token: owner.token, Generation: before.Generation}, supervise.StateReady)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the owner's ready event and existing notices to settle", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(t.Context(), `select
			exists(select from processed_events where source = $1 and event_id = $2) and not exists(
				select from outbox where issue = $3 and (kind = 'notice' or
				(kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect')))`,
			terminalSource, ready, r.key).Scan(&applied); err != nil {
			t.Fatalf("read the owner's ready event and outbox: %v", err)
		}
		return applied
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
		ClaimToken: owner.token, SessionID: owner.session, Secret: owner.secret, Generation: before.Generation,
		Reason: "the parent waits for its child",
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("owner exit = %d %s, want 204", status, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the owner's exit to stop its process", func() bool {
		got := r.d.claim(owner.token)
		return got.State == string(supervise.StateSuspended) && got.SuspendedBy == string(supervise.SuspendedByExit) && got.Locator == nil
	})
	owner.closeConn()
	owner.exited.Store(true)
	r.notices.refuseUnheldRoles()
}

// These effects were queued on the advanced workflow clock. The transport still schedules
// by wall time. Advance its immediate rows, not the core point, a retry, or a leased row.
func (r *doneByChecksRig) bringParentWaitEffectsDue(clock *replayClock) {
	r.t.Helper()
	const due = `update outbox set next_at = now()
		where attempts = 0 and lease_token = '' and next_at > now() and next_at <= $3
		and ((issue = $1 and kind = any($4::text[])) or (issue = $2 and kind = $5))`
	kinds := []string{string(record.OutboxKindNotice), string(record.OutboxKindSupervise),
		string(record.OutboxKindCloseRead), string(record.OutboxKindCloseWaitPublish), string(record.OutboxKindDispatchStatus)}
	if _, err := r.st.Pool().Exec(r.t.Context(), due, r.key, r.cfg.Project, clock.Now(), kinds, string(record.OutboxKindControllerNotice)); err != nil {
		r.t.Fatalf("advance the transport of immediate parent wait effects: %v", err)
	}
}

func sendParentWaitTick(t *testing.T, ticks chan<- time.Time, at time.Time) {
	t.Helper()
	cutoff := time.NewTimer(stepRecordsWait)
	defer cutoff.Stop()
	select {
	case ticks <- at:
	case <-cutoff.C:
		t.Fatalf("the controller did not receive the tick at %s", at)
	}
}

func (r *doneByChecksRig) assertParentWaitTicks(ticks chan<- time.Time, clock *replayClock, since time.Time, fence int64, workingTester claim.Token) {
	t := r.t
	t.Helper()
	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	notices, refused := len(r.notices.acceptedOn(topic)), len(r.notices.refusedOn(topic))
	parentLaunches := func() int {
		count := 0
		for _, method := range []string{"Spawn", "Resume"} {
			for _, call := range r.rt.CallsOf(method) {
				if call.Spec.Issue == r.key {
					count++
				}
			}
		}
		return count
	}
	launches := parentLaunches()
	for _, hours := range []int{23, 24, 48} {
		at := since.Add(time.Duration(hours) * time.Hour)
		clock.set(at)
		count := len(r.controllerNotices("tick"))
		sendParentWaitTick(t, ticks, at)
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the controller to receive its periodic report", func() bool {
			r.bringParentWaitEffectsDue(clock)
			return len(r.controllerNotices("tick")) > count
		})
		report := r.controllerNotices("tick")[count].Payload
		if strings.Contains(report, r.key+" has waited for an open descendant since ") {
			t.Fatalf("at %d hours, the controller tick carries %s's descendant wait; want no parent-wait report: %s", hours, r.key, report)
		}
		if len(r.notices.acceptedOn(topic)) != notices || len(r.notices.refusedOn(topic)) != refused || parentLaunches() != launches {
			t.Fatalf("at %d hours, a tick sent a notice or started work while the parent waited", hours)
		}
		var queued bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select from outbox where issue = $1 and
			(kind = 'notice' or (kind = 'supervise' and payload->>'op' = 'start')))`, r.key).Scan(&queued); err != nil || queued {
			t.Fatalf("at %d hours, the waiting parent has a notice or a start in the outbox: %t, read error: %v", hours, queued, err)
		}
		if got := r.d.claim(r.token(claim.RoleArchitect)); got.State != string(supervise.StateSuspended) || got.Locator != nil {
			t.Fatalf("at %d hours, the waiting parent's owner is %s with locator %v", hours, got.State, got.Locator)
		}
		if got := r.d.claim(workingTester); got.State != string(supervise.StateWorking) {
			t.Fatalf("at %d hours, the other parent's tester is %q, want it still working", hours, got.State)
		}
		if status, err := r.dispatchStatus(r.key); err != nil || status != "retro" {
			t.Fatalf("at %d hours, Dispatch shows the waiting parent at %q, want retro: %v", hours, status, err)
		}
		var live bool
		if err := r.st.Pool().QueryRow(t.Context(), "select exists(select from core_live_obligations where project=$1 and issue=$2)",
			r.cfg.Project, r.key).Scan(&live); err != nil || live {
			t.Fatalf("at %d hours, the waiting parent has an open obligation: %t, read error: %v", hours, live, err)
		}
		assertNoParentStatusWrite(r, fence)
		t.Logf("at %d hours, %s stays retro with no owner process, obligation, notice or status write; the other parent's tester works", hours, r.key)
	}
}
