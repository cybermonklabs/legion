package daemon

import (
	"context"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// hourInSlotRelease passes the hour of the failed launches on the daemon's clock at the query with which an admission
// pass deletes the root's slot, once armed, so the hour passes while that pass runs. A pass that read the daemon's
// clock as it began and again as it ended would count that hour as its work (newRanOutRoot).
type hourInSlotRelease struct {
	clock  *hourClock
	armed  atomic.Pointer[slotReleaseArm]
	passed atomic.Bool
}

type slotReleaseArm struct {
	key   string
	until time.Time
}

func (h *hourInSlotRelease) arm(key string, until time.Time) {
	h.armed.Store(&slotReleaseArm{key: key, until: until})
}

func (h *hourInSlotRelease) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	arm := h.armed.Load()
	if arm == nil || !strings.HasPrefix(data.SQL, "delete from slots where issue = $1") || len(data.Args) == 0 || data.Args[0] != arm.key {
		return ctx
	}
	if h.armed.CompareAndSwap(arm, nil) && h.clock.passTo(arm.until) {
		h.passed.Store(true)
	}
	return ctx
}

func (*hourInSlotRelease) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// move drives Dispatch's issue.updated of a person moving the root to status at the root's next sequence, as
// handOver drives the person's hand-over. The board keeps the root's history from the hand-over at sequence 2 on,
// each move included: the issue worker reads that history up to the move before it settles the move, and without it
// answers "Dispatch history of the root is unavailable at revision 2" and retries the notification without end.
func (o *ranOutRoot) move(t *testing.T, status string) {
	t.Helper()
	r := o.r
	person := map[string]string{"kind": "user", "id": "human"}
	r.board.mu.Lock()
	if len(r.board.retained[o.key]) == 0 {
		r.board.keepEvent(o.key, 2, "issue.updated", person, o.issuePayload("todo", 2, "status", "labels"))
	}
	kept := r.board.retained[o.key]
	seq := kept[len(kept)-1].seq + 1
	issue := o.issuePayload(status, seq, "status")
	r.board.keepEvent(o.key, seq, "issue.updated", person, issue)
	held := r.board.issues[o.key]
	held.status, held.listedSeq, held.rank, held.seq = status, seq, "U", seq
	r.board.issues[o.key] = held
	r.board.mu.Unlock()
	r.publishDispatch("notifications.dispatch.issue."+o.key+".issue.updated", map[string]any{
		"issue_key": o.key, "artifact_id": nil, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": person, "notify": true, "created_at": issue["updated_at"], "payload": issue,
	})
}

// issuePayload is the root as an issue.updated event of Dispatch carries it, as handOver builds it.
func (o *ranOutRoot) issuePayload(status string, seq int64, changed ...string) map[string]any {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	issue := map[string]any{
		"key": o.key, "title": o.key, "number": 1, "project": o.r.cfg.Project, "parent": nil, "ancestors": []string{},
		"status": status, "changed": changed, "rank": "U", "labels": liveDispatchLabels(true),
		"claim": nil, "blocked_by": []string{}, "last_seq": seq, "resolved_repo": liveRepo, "closed_at": nil,
		"created_at": at, "updated_at": at,
	}
	maps.Copy(issue, p0StartOwnP2.fields())
	return issue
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
// launches it on a new budget. The hour of the failed launches passes inside the admission pass that releases the
// root's slot at the park.
func TestARanOutRootMovedToBacklogAndBackToTodoLaunchesItsArchitect(t *testing.T) {
	t.Parallel()
	o := newRanOutRoot(t)
	o.hourInRelease.arm(o.key, o.firstRefusal.Add(launchFailureHour))
	o.move(t, "backlog")
	testwait.Eventually(t, o.key+" to be parked", func() bool {
		issue := readIssue(t, o.r.d.storePool(), o.key)
		return issue != nil && issue.DispatchStatus == "backlog"
	})
	testwait.Eventually(t, "the hour of the failed launches to pass inside the admission pass that releases "+o.key+"'s slot",
		o.hourInRelease.passed.Load)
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
