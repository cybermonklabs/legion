package daemon

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// move drives Dispatch's issue.updated of a person moving the root to status at the root's next sequence, as
// handOver drives the person's hand-over. The board keeps the move in the root's event log: the issue worker reads
// the root's history up to the move before it settles it, and without that log it answers "Dispatch history of the
// root is unavailable" and retries the notification without end.
func (o *ranOutRoot) move(t *testing.T, status string) {
	t.Helper()
	r := o.r
	r.board.mu.Lock()
	seq := r.board.lastSeq(o.key) + 1
	r.board.mu.Unlock()
	r.board.retainStatusChange(o.key, seq, status, "", false)
	r.board.sequence(o.key, "U", seq)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	issue := map[string]any{
		"key": o.key, "title": o.key, "number": 1, "project": r.cfg.Project, "parent": nil, "ancestors": []string{},
		"status": status, "changed": []string{"status"}, "rank": "U", "labels": liveDispatchLabels(true),
		"claim": nil, "blocked_by": []string{}, "last_seq": seq, "resolved_repo": liveRepo, "closed_at": nil,
		"created_at": at, "updated_at": at,
	}
	maps.Copy(issue, p0StartOwnP2.fields())
	r.publishDispatch("notifications.dispatch.issue."+o.key+".issue.updated", map[string]any{
		"issue_key": o.key, "artifact_id": nil, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at, "payload": issue,
	})
}

func (o *ranOutRoot) readClaim(t *testing.T) supervise.Claim {
	t.Helper()
	held, _, err := o.r.st.ReadClaim(context.Background(), o.architect)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// A re-admission brings a ran-out root architect back once. A start that carries a re-admission the claim took
// already is no new act of a person: it launches nothing, and the root's assignee is asked no further question.
func TestAStartThatCarriesAReadmissionTheRanOutClaimTookLaunchesNothing(t *testing.T) {
	t.Parallel()
	o := newRanOutRoot(t)
	readmitted := func(issue record.Issue) record.SuperviseRequest {
		return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
			Generation: issue.GenerationOf("start", claim.RoleArchitect), Readmission: &record.Readmission{Issue: issue.Key, Seq: 99}}
	}
	o.queue(t, readmitted)
	if !testwait.Holds(60*time.Second, 100*time.Millisecond, func() bool {
		o.passTheHour(t, 100*time.Millisecond)
		held := o.readClaim(t)
		return held.State == supervise.StateFailed && held.Generation > o.ended.Generation && held.Readmissions.Took(supervise.Readmission{Issue: o.key, Seq: 99})
	}) {
		held := o.readClaim(t)
		t.Fatalf("premise: after %s's re-admission start at sequence 99 its architect was launched %d times in all and its claim is %s at generation %d (ended at %d, re-admissions %v); "+
			"want it launched again, failed again at a later generation, with the re-admission taken", o.key, o.launches.Load(), held.State, held.Generation,
			o.ended.Generation, held.Readmissions)
	}
	o.passTheHour(t, 3*time.Second)
	again, launched, asked := o.readClaim(t), o.launches.Load(), len(ranOutQuestionsTo(o.questions))
	if !rootArchitectRanOut(again) || launched <= 3 {
		t.Fatalf("premise: after %s's re-admission its architect was launched %d times in all and its claim is %s (%q); want more than 3 launches and the claim failed with a budget spent",
			o.key, launched, again.State, again.Failure)
	}

	o.queue(t, readmitted)
	o.passTheHour(t, 5*time.Second)
	held := o.readClaim(t)
	if got := o.launches.Load(); got != launched || held.State != supervise.StateFailed || held.Generation != again.Generation {
		t.Errorf("a second start that carries %s's re-admission at sequence 99, which the claim took, launched its architect %d more times "+
			"and left its claim %s at generation %d; want no launch and the claim failed at generation %d", o.key, got-launched,
			held.State, held.Generation, again.Generation)
	}
	if now := len(ranOutQuestionsTo(o.questions)); now != asked {
		t.Errorf("a second start that carries %s's taken re-admission left Dispatch with %d questions about its ended claim, want the %d it held before",
			o.key, now, asked)
	}
}

// The question names a move of the root back to todo after a park as a way the architect starts again. The person
// parks the ran-out root in backlog, which starts nothing, and moves it back to todo: admission queues the root again
// and starts its architect with the re-admission (admission's LineQueuedRoot, then StartPromotedArchitect), which
// launches it on a new budget.
func TestARanOutRootMovedToBacklogAndBackToTodoLaunchesItsArchitect(t *testing.T) {
	t.Parallel()
	o := newRanOutRoot(t)
	o.move(t, "backlog")
	testwait.Eventually(t, o.key+" to be parked", func() bool {
		issue := readIssue(t, o.r.d.storePool(), o.key)
		return issue != nil && issue.DispatchStatus == "backlog"
	})
	o.passTheHour(t, 3*time.Second)
	if got := o.launches.Load(); got != 3 {
		t.Fatalf("the park of %s in backlog launched its ran-out architect %d times in all, want the 3 that ended its claim", o.key, got)
	}

	o.move(t, "todo")
	if !testwait.Holds(60*time.Second, 100*time.Millisecond, func() bool {
		o.passTheHour(t, 100*time.Millisecond)
		return o.launches.Load() > 3
	}) {
		issue := readIssue(t, o.r.d.storePool(), o.key)
		t.Fatalf("after %s moved back to todo (issue %+v) its ran-out architect was launched %d times in all, want a launch after the 3 that ended its claim",
			o.key, issue, o.launches.Load())
	}
	if held := o.readClaim(t); len(held.Readmissions) == 0 || held.Readmissions[o.key] == 0 {
		t.Errorf("the launch after %s moved back to todo left its claim with the re-admissions %v, want the root's re-admission taken", o.key, held.Readmissions)
	}
}
