package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestParentWithoutOwnOpenTasksWritesNoStatusUntilLastChildAndChecksPass(t *testing.T) {
	t.Parallel()
	ticks := make(chan time.Time)
	clock := &replayClock{}
	r := newParentStatusRig(t, ticks, clock)
	parent := r.key
	middle := fileParentStatusChild(r, parent, "An intermediate specification", "done")
	grandchild := fileParentStatusChild(r, middle, "Follow the upstream prototype", "backlog")
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	// The same parent and grandchild are already present while the parent's own task writes retro.
	awaitParentBoardStatus(r, "retro")
	before, err := parentStatusWrites(r, parent, 0)
	if err != nil || len(before) == 0 || treeStatusChange(before[len(before)-1]) != "retro" {
		t.Fatalf("no status history for the parent's own execution: %v", err)
	}
	fence := before[len(before)-1].Seq
	merged := r.mergeOf(parent, doneByChecksPull, doneByChecksMergeCommit)
	read := r.awaitCloseRead(parent, "the merge while its grandchild is backlogged", merged, parentSubtree(middle, 1, 2))
	waited := r.storedWait(parent).ChildWaitSince
	if waited == nil {
		t.Fatal("the daemon did not record the wait on the grandchild")
	}
	assertNoParentStatusWrite(r, fence)
	r.restart()
	read = r.awaitCloseRead(parent, "the restart", read.readAt, parentSubtree(middle, 1, 2))
	r.assertParentWaitTicks(ticks, clock, *waited, fence)

	changed := func(event doneByChecksEvent) bool { return treeStatusChange(event) == "icebox" }
	r.person(http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]string{"status": "icebox"}, http.StatusOK, nil)
	r.awaitApplied("the grandchild's move to icebox", grandchild, changed)
	read = r.awaitCloseRead(parent, "the grandchild's move to icebox", read.readAt, parentSubtree(middle, 1, 2))
	assertNoParentStatusWrite(r, fence)

	changed = func(event doneByChecksEvent) bool { return treeStatusChange(event) == "done" }
	r.person(http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]string{"status": "done"}, http.StatusOK, nil)
	r.awaitApplied("the grandchild's close", grandchild, changed)
	r.awaitCloseRead(parent, "the last descendant's close", read.readAt, parentSubtree(middle, 2, 2))
	assertNoParentStatusWrite(r, fence)
	closesOnPassOf(r, doneByChecksCheck, doneByChecksMergeCommit)
	assertSingleParentClose(r, fence)
}

func TestARepairedParentAtPhaseDoneIsWrittenDoneOnceItsLastChildCloses(t *testing.T) {
	t.Parallel()
	r := newParentStatusRig(t, make(chan time.Time), &replayClock{})
	parent := r.key
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	r.mergeOf(parent, doneByChecksPull, doneByChecksMergeCommit)
	closesOnPassOf(r, doneByChecksCheck, doneByChecksMergeCommit)

	child := fileParentStatusChild(r, parent, "Switch the downstream calculator", "backlog")
	var reopened createdIssue
	r.restartWith(func() {
		r.dispatch.stop()
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
		r.dispatch.start()
		r.person(http.MethodGet, "/api/v1/issues/"+parent, nil, http.StatusOK, &reopened)
	})
	awaitParentBoardStatus(r, "in_progress")
	r.awaitIssue(parent, "the repair and restart not opening another run", inPhase(phase.Done))
	failed := r.awaitResultFact(r.record("fail", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	read := r.awaitCloseRead(parent, "the failed check after repair", failed, parentCheckFailed)
	assertNoParentStatusWrite(r, reopened.LastSeq)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "done"}, http.StatusOK, nil)
	r.awaitApplied("the repaired parent's last child closed", child, func(event doneByChecksEvent) bool { return treeStatusChange(event) == "done" })
	r.awaitCloseRead(parent, "the child's close with a failed check", read.readAt, parentCheckFailed)
	assertNoParentStatusWrite(r, reopened.LastSeq)
	closesOnPassOf(r, doneByChecksCheck, r.standIn.commitOnMain(doneByChecksPassCommit))
	assertSingleParentClose(r, reopened.LastSeq)
	r.restart()
	assertSingleParentClose(r, reopened.LastSeq)
}

func newParentStatusRig(t *testing.T, ticks chan time.Time, clock *replayClock) *doneByChecksRig {
	t.Helper()
	return newDoneByChecksRigWith(t, doneByChecksOptions{
		issues: []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: doneByChecksVerification,
			number: doneByChecksPull, head: stepRecordsHead}},
		tune: func(o *overrides) {
			o.controllerTicks, o.clock = ticks, clock
		},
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

func parentStatusWrites(r *doneByChecksRig, key string, after int64) ([]doneByChecksEvent, error) {
	var events []struct {
		doneByChecksEvent
		Actor dispatch.Actor `json:"actor"`
	}
	if err := r.personRead("/api/v1/issues/"+key+"/events?limit=200", &events); err != nil {
		return nil, err
	}
	var writes []doneByChecksEvent
	for _, event := range events {
		if event.Seq > after && treeStatusChange(event.doneByChecksEvent) != "" &&
			event.Actor.Kind == "session" && event.Actor.ID == dispatch.DaemonSession(key) {
			writes = append(writes, event.doneByChecksEvent)
		}
	}
	return writes, nil
}

func assertNoParentStatusWrite(r *doneByChecksRig, after int64) {
	r.t.Helper()
	writes, err := parentStatusWrites(r, r.key, after)
	if err != nil || len(writes) != 0 {
		r.t.Fatalf("daemon status writes of %s while it waits: %v, want none (read error: %v)", r.key, writes, err)
	}
}

func assertSingleParentClose(r *doneByChecksRig, after int64) {
	r.t.Helper()
	writes, err := parentStatusWrites(r, r.key, after)
	if err != nil || len(writes) != 1 || treeStatusChange(writes[0]) != record.DoneStatus {
		r.t.Fatalf("daemon status writes of %s after its child closed: %v, want exactly done (read error: %v)", r.key, writes, err)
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

func (r *doneByChecksRig) assertParentWaitTicks(ticks chan<- time.Time, clock *replayClock, since time.Time, fence int64) {
	t := r.t
	t.Helper()
	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	notices := len(r.notices.acceptedOn(topic))
	spawns := len(r.rt.CallsOf("Spawn"))
	resumes := len(r.rt.CallsOf("Resume"))
	for _, hours := range []int{24, 48} {
		at := since.Add(time.Duration(hours) * time.Hour)
		clock.set(at)
		count := len(r.controllerNotices("tick"))
		ticks <- at
		testwait.Eventually(t, "the tick's report to name the parent waiting for a descendant", func() bool {
			got := r.controllerNotices("tick")
			return len(got) > count && strings.Contains(got[len(got)-1].Payload, r.key+" has waited for an open descendant since ")
		})
		if len(r.notices.acceptedOn(topic)) != notices || len(r.rt.CallsOf("Spawn")) != spawns ||
			len(r.rt.CallsOf("Resume")) != resumes {
			t.Fatalf("at %d hours, a tick sent a notice or started work while the parent waited", hours)
		}
		var live bool
		if err := r.st.Pool().QueryRow(t.Context(), "select exists(select from core_live_obligations where project=$1 and issue=$2)",
			r.cfg.Project, r.key).Scan(&live); err != nil || live {
			t.Fatalf("at %d hours, the waiting parent has an open obligation: %t, read error: %v", hours, live, err)
		}
		assertNoParentStatusWrite(r, fence)
	}
}
