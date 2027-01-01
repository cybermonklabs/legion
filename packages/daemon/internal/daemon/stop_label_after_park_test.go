package daemon

import (
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestALabelRemovalAfterAParkEndsTheWorkThatJoinedBeforeIt parks the labeled, handed-over gcStopped
// by cause, and the daemon reads the park as delivered; Dispatch's notices of the park on the rows
// below gcStopped are lost. The running root sjaLate is then put under gcStopped in Dispatch and in
// the records, and a person removes gcStopped's legion label. Dispatch commits the removal with a
// notice on each open issue beneath gcStopped, sjaLate among them. The running root lapBetween is put
// under gcStopped after the removal committed and before the daemon reads it, and the daemon reads
// the removal as delivered. Removing the label stops the local team on every open descendant (R36),
// also of an issue a park already took out of the workflow, and sjaLate was beneath gcStopped when
// the removal committed. So sjaLate must end stopped by gcStopped, out of the workflow, with one
// release of its working claim, one request to end its session and the stop fence of gcStopped at
// the removal's sequence, and lapBetween, which joined after the removal, runs on untouched. That
// holds whether sjaLate's own notice of the removal reaches the daemon before the removal, after it,
// or not at all: the delivered removal is the committed fact, a lost publication does not lose it,
// and the second of the two releases nothing and ends no session again (R53). The running root
// lapJoined is then put under gcStopped, a later title edit of gcStopped applies through the
// workflow's handlers, and the removal is delivered again: sjaLate must not be released again, and
// lapJoined, which joined after the removal, runs on untouched. A person's one write that removes
// the label and moves gcStopped to todo ends the same way, and gcStopped, without its label, stays
// out of the workflow.
func TestALabelRemovalAfterAParkEndsTheWorkThatJoinedBeforeIt(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalPark, gcLocalBacklog} {
		for _, notice := range []string{lapNoticeLost, lapNoticeAfter, lapNoticeBefore} {
			t.Run(cause.name+"/"+notice, func(t *testing.T) {
				t.Parallel()
				testALabelRemovalAfterAPark(t, cause, notice, false)
			})
		}
		t.Run(cause.name+"/the removal also moves it to todo, "+lapNoticeLost, func(t *testing.T) {
			t.Parallel()
			testALabelRemovalAfterAPark(t, cause, lapNoticeLost, true)
		})
	}
}

const (
	// lapBetween is a running root put under gcStopped after its label removal committed and before
	// the daemon read it; lapJoined is one put under gcStopped after the daemon read the removal.
	lapBetween = "LEGION-561"
	lapJoined  = "LEGION-559"

	lapNoticeLost   = "sjaLate's notice lost"
	lapNoticeAfter  = "sjaLate's notice delivered after the removal"
	lapNoticeBefore = "sjaLate's notice delivered before the removal"
)

func testALabelRemovalAfterAPark(t *testing.T, cause gcLocalCause, notice string, todo bool) {
	r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
	r.queue.lifecycleHandlers = r.admitted
	r.runningRoot(sjaLate, "", "Y4")
	r.runningRoot(lapBetween, "", "Y6")
	r.runningRoot(lapJoined, "", "Y9")
	if _, err := r.pool.Exec(t.Context(), `update issues set handed_over = true where key = $1`, gcStopped); err != nil {
		t.Fatalf("hand over %s: %v", gcStopped, err)
	}
	status := cause.status
	labelMove := func(actor dispatch.Actor, labeled bool, extra map[string]any) intake.IssueHint {
		r.board.mu.Lock()
		r.board.issues[gcStopped].labeled = labeled
		r.board.mu.Unlock()
		labels := []string{}
		if labeled {
			labels = []string{dispatch.LegionLabel}
		}
		payload := map[string]any{"key": gcStopped, "title": gcStopped, "status": status, "rank": "V",
			"labels": labels, "resolved_repo": gcRepo, "parent": gcParent}
		maps.Copy(payload, extra)
		return r.board.store(gcStopped, "issue.updated", actor, payload)
	}
	r.board.setStatus(gcStopped, cause.status)
	parked := map[string]any{"changed": []string{"status"}}
	if cause.statusRole != "" {
		parked["status_role"] = cause.statusRole
	}
	park := labelMove(cause.actor, true, parked)
	r.notices(cause.actor, "backlog", park.Revision, r.openBelow()...)
	r.read(park)

	r.joinAfterStop(sjaLate, gcStopped, true)
	removed := map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"}
	if todo {
		status = "todo"
		r.board.setStatus(gcStopped, status)
		removed["changed"] = []string{"labels", "status"}
	}
	removal := labelMove(gcPerson, false, removed)
	notices := r.notices(gcPerson, string(record.StopLabelRemoved), removal.Revision, append(r.openBelow(), sjaLate)...)
	r.joinAfterStop(lapBetween, gcStopped, true)
	own := notices[len(notices)-1]
	if notice == lapNoticeBefore {
		r.read(own)
	}
	r.read(removal)
	if notice == lapNoticeAfter {
		r.read(own)
	}

	stage := "after the park and the label removal"
	r.requireGrandchildStopped(stage)
	if got := readIssue(t, r.pool, gcStopped); got == nil || got.StoppedBy != gcStopped {
		t.Errorf("%s: %s is %+v, want it stopped by itself", stage, gcStopped, got)
	} else if actor := backlogStopActor(t, r.pool, gcStopped); actor != "user:"+gcPerson.ID {
		t.Errorf("%s: the stop of %s was made by %q, want the person who parked it or removed its label", stage, gcStopped, actor)
	} else if record.InWorkflow(*got) {
		t.Errorf("%s: %s, its label removed, is back in the workflow at %s/%s", stage, gcStopped, got.Phase, got.Status)
	}
	if seen := r.stopsSeen(sjaLate)[gcStopped]; seen.BySeq != removal.Revision {
		t.Errorf("%s: %s holds the stop fence of %s at %d, want the label removal's sequence %d",
			stage, sjaLate, gcStopped, seen.BySeq, removal.Revision)
	}
	r.requireRootStopped(stage, sjaLate)
	r.requireJoinedUntouched(stage, lapBetween)
	r.requireBystandersUntouched(stage)

	r.joinAfterStop(lapJoined, gcStopped, true)
	// The title edit changes no stop or resume, so the issue worker hands it to nobody: the delivered
	// event, decoded as the intake decodes it with its writer and its title, applies through the
	// workflow's handlers as an ordinary issue fact.
	edit := labelMove(gcPerson, false, map[string]any{"title": "Renamed", "changed": []string{"title"}})
	r.board.mu.Lock()
	raw := r.board.events[gcEventKey{issue: gcStopped, id: edit.Event}]
	r.board.mu.Unlock()
	edited, _, err := intake.DecodeDispatchEvent("LEGION", gcStopped, raw)
	if err != nil {
		t.Fatalf("decode the title edit of %s: %v", gcStopped, err)
	}
	if _, err := intake.ApplyFact(t.Context(), r.pool, "dispatch", intake.DispatchEventID(edit.Event), edited, r.admitted...); err != nil {
		t.Fatalf("apply the title edit of %s: %v", gcStopped, err)
	}
	r.settle()
	if got := readIssue(t, r.pool, gcStopped); got == nil || got.LastDispatchSeq != edit.Revision || got.Title != "Renamed" {
		t.Errorf("the title edit of %s left it as %+v, want it renamed at revision %d", gcStopped, got, edit.Revision)
	}
	r.read(removal)
	stage = "after a later title edit of " + gcStopped + " and the removal's second delivery"
	r.requireRootStopped(stage, sjaLate)
	r.requireJoinedUntouched(stage, lapBetween)
	r.requireJoinedUntouched(stage, lapJoined)
	r.requireBystandersUntouched(stage)
}

// moveStopped stores a move of gcStopped by actor to status, labeled or not, with the extra payload fields.
func moveStopped(r *gcRig, actor dispatch.Actor, status string, labeled bool, extra map[string]any) intake.IssueHint {
	r.board.mu.Lock()
	r.board.issues[gcStopped].labeled, r.board.issues[gcStopped].status = labeled, status
	r.board.mu.Unlock()
	labels := []string{}
	if labeled {
		labels = []string{dispatch.LegionLabel}
	}
	payload := map[string]any{"key": gcStopped, "title": gcStopped, "status": status, "rank": "V",
		"labels": labels, "resolved_repo": gcRepo, "parent": gcParent}
	maps.Copy(payload, extra)
	return r.board.store(gcStopped, "issue.updated", actor, payload)
}

// parkedRig is the rig around the labeled, handed-over gcStopped, whose queue applies facts with every
// lifecycle handler production runs.
func parkedRig(t *testing.T) *gcRig {
	r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
	r.queue.lifecycleHandlers = r.admitted
	if _, err := r.pool.Exec(t.Context(), `update issues set handed_over = true where key = $1`, gcStopped); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestAControllersRemovalAndTodoSparesWorkThatJoinedAfterTheLabelCameBack is INFRA-7328 review case 1: a person
// parks gcStopped, which a task of its parent binds; the controller removes its label and moves it to todo in one
// write; a person puts the label back and a running root joins beneath it; only then does the daemon read the
// removal. The snapshot shows the label again, so the issue worker walks no subtree for the stop, and the stop
// must not end the root, which joined after the removal.
func TestAControllersRemovalAndTodoSparesWorkThatJoinedAfterTheLabelCameBack(t *testing.T) {
	t.Parallel()
	const joined = "LEGION-570"
	r := parkedRig(t)
	r.runningRoot(joined, "", "Y4")
	r.read(moveStopped(r, gcPerson, "backlog", true, map[string]any{"changed": []string{"status"}}))
	r.board.mu.Lock()
	r.board.issues[gcStopped].taskParent = true
	r.board.mu.Unlock()
	removal := moveStopped(r, dispatch.Actor{Kind: "session", ID: "ses-controller"}, "todo", false, map[string]any{
		"changed": []string{"labels", "status"}, "legion_label_change": "removed", "status_role": "controller"})
	moveStopped(r, gcPerson, "todo", true, map[string]any{"changed": []string{"labels"}, "legion_label_change": "added"})
	r.joinAfterStop(joined, gcStopped, true)
	r.read(removal)
	r.requireJoinedUntouched("after the removal, with the label back", joined)
}

// TestALabelRemovalAfterAParkSparesWorkThatLeftBeforeIt is INFRA-7328 review case 2: a running root joins beneath
// the parked gcStopped and leaves it again in Dispatch before the label removal, while the records still place it
// beneath. The removal did not reach it, so it runs on untouched.
func TestALabelRemovalAfterAParkSparesWorkThatLeftBeforeIt(t *testing.T) {
	t.Parallel()
	const left = "LEGION-574"
	r := parkedRig(t)
	r.runningRoot(left, "", "Y7")
	r.read(moveStopped(r, gcPerson, "backlog", true, map[string]any{"changed": []string{"status"}}))
	r.joinAfterStop(left, gcStopped, true)
	r.board.reparent(left, "")
	r.read(moveStopped(r, gcPerson, "backlog", false, map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"}))
	r.requireJoinedUntouched("after the removal", left)
}
