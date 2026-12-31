package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A root architect that an operator (legion claims stop) or the controller (agents/stop) stopped
// is not started again by a message to its role or its session. The control is the same root
// architect whose session the daemon ended without a stop: the message starts that one, so the
// check sees a start when one comes.
func TestAMessageDoesNotStartARootArchitectThatWasStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    nativeStopEnd
		report string
		starts bool
	}{
		{name: "the operator's stop, then a role message", end: nativeStopBy(supervise.AskedByOperator), report: intake.ListenerWakeRole},
		{name: "the operator's stop, then a message to its session", end: nativeStopBy(supervise.AskedByOperator), report: intake.ListenerWakeAgent},
		{name: "the controller's stop, then a role message", end: nativeStopBy(supervise.AskedByController), report: intake.ListenerWakeRole},
		{name: "the daemon's stop after a second frozen pod, then a role message", end: frozenAgainStop, report: intake.ListenerWakeRole},
		{name: "control: the daemon ended its session, then a role message", end: nativeStopDaemonEnd, report: intake.ListenerWakeRole, starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, m, ended := nativeStopRootArchitect(t, tc.end)
			nativeStopReport(t, r, ended, tc.report)
			nativeStopWantStarts(t, r, m, ended, tc.starts, "a message")
		})
	}
}

// A person's answer to the ask a stopped root architect's root waits on (the admission pass's
// ResumeAwaitedRoot) does not start that architect again. The control is the same root architect
// whose session the daemon ended without a stop.
func TestAPersonsAnswerDoesNotStartARootArchitectThatWasStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    nativeStopEnd
		starts bool
	}{
		{name: "the operator's stop", end: nativeStopBy(supervise.AskedByOperator)},
		{name: "the controller's stop", end: nativeStopBy(supervise.AskedByController)},
		{name: "the daemon's stop after a second frozen pod", end: frozenAgainStop},
		{name: "control: the daemon ended its session", end: nativeStopDaemonEnd, starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, m, ended := nativeStopRootArchitect(t, tc.end)
			engine := nativeStopEngine(t, r)
			answered := r.clock.Now()
			waiting := record.Awaiting{Ask: "ask-native-stop", Since: record.EventMark{Seq: 5}, AnsweredAt: &answered,
				AnsweredBy: record.AnsweredByAsk}
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				root, err := r.records.Issue(ctx, tx, ended.Issue)
				if err != nil || root == nil {
					t.Fatalf("read the root %s: %v", ended.Issue, err)
				}
				return engine.ResumeAwaitedRoot(ctx, tx, *root, waiting)
			}); err != nil {
				t.Fatalf("resume the answered root %s: %v", ended.Issue, err)
			}
			nativeStopWantStarts(t, r, m, ended, tc.starts, "a person's answer (ResumeAwaitedRoot)")
		})
	}
}

// On an active issue whose root architect no stop holds, a message starts the architect whose
// session the daemon ended, and the end that took that session, carried out again after the
// message's start, does not end the new session before its first turn: the end is older than the
// start (workflow.StopActs).
func TestASessionAMessageStartedOnAnActiveIssueOutlastsAnEarlierEndThroughItsFirstTurn(t *testing.T) {
	t.Parallel()
	r, m, ended := nativeStopRootArchitect(t, nativeStopDaemonEnd)
	end := mustOutboxRow(t, ended.Issue, record.SuperviseRequest{Op: "end_session", Tree: ended.Tree, Role: claim.RoleArchitect,
		Generation: 1, Reason: "the daemon ends the idle session"}, r.clock.Now())
	enqueueOutbox(t, r.pool, r.records, end)
	if err := r.pool.QueryRow(t.Context(), `select id from outbox where issue = $1 and payload->>'op' = 'end_session'`, ended.Issue).Scan(&end.ID); err != nil {
		t.Fatalf("read the id of the end row of %s: %v", ended.Token, err)
	}
	nativeStopReport(t, r, ended, intake.ListenerWakeRole)
	starts := nativeStopArchitectStarts(t, r, ended.Issue)
	if len(starts) != 1 {
		t.Fatalf("the role message queued %d architect start rows for %s, want one", len(starts), ended.Token)
	}
	if end.ID <= 0 || end.ID >= starts[0].ID {
		t.Fatalf("UNKNOWN: the end row %d is not older than the message's start row %d", end.ID, starts[0].ID)
	}
	nativeStopWantStarts(t, r, m, ended, true, "a role message")
	stops := len(r.rt.fake().CallsOf("Stop"))
	if err := r.runner.execute(t.Context(), end); err != nil {
		t.Fatalf("carry out the earlier end of %s again: %v", ended.Token, err)
	}
	m.Wait()
	if got := m.Claim(); got.State == supervise.StateQueued || got.LastStartRow != starts[0].ID || len(r.rt.fake().CallsOf("Stop")) != stops {
		t.Fatalf("after the earlier end ran again, %s stands %s with last start row %d after %d stops, want the session the message started "+
			"still up on start row %d with no stop", ended.Token, got.State, got.LastStartRow, len(r.rt.fake().CallsOf("Stop"))-stops, starts[0].ID)
	}
	readyUpAs(t.Context(), t, m, ended.Token, ended.Session)
	if err := m.Handle(t.Context(), supervise.StreamTurnStart{Claim: ended.Token}); err != nil {
		t.Fatalf("the first turn of %s: %v", ended.Token, err)
	}
	m.Wait()
	if got := m.Claim(); got.State != supervise.StateWorking {
		t.Fatalf("at its first turn %s stands %s, want working", ended.Token, got.State)
	}
}

type nativeStopEnd func(t *testing.T, m *supervise.Machine, token claim.Token)

func nativeStopBy(by supervise.Asker) nativeStopEnd {
	return func(t *testing.T, m *supervise.Machine, token claim.Token) {
		t.Helper()
		if err := m.Handle(t.Context(), supervise.RequestStop{Claim: token, By: by, Asked: true}); err != nil {
			t.Fatalf("the native stop of %s: %v", token, err)
		}
	}
}

func frozenAgainStop(t *testing.T, m *supervise.Machine, token claim.Token) {
	t.Helper()
	if err := m.Handle(t.Context(), supervise.RequestStop{Claim: token, By: supervise.AskedByDaemon, Hold: frozenAgainHold}); err != nil {
		t.Fatalf("the daemon's stop of %s: %v", token, err)
	}
}

func nativeStopDaemonEnd(t *testing.T, m *supervise.Machine, token claim.Token) {
	t.Helper()
	if err := m.Handle(t.Context(), supervise.RequestEnd{Claim: token, Reason: "the daemon ends the idle session"}); err != nil {
		t.Fatalf("the daemon's end of %s: %v", token, err)
	}
}

// nativeStopRootArchitect seeds an idle root architect with a process and ends it with end.
func nativeStopRootArchitect(t *testing.T, end nativeStopEnd) (*priorityWakeRig, *supervise.Machine, supervise.Claim) {
	t.Helper()
	r := newPriorityWakeRig(t)
	c := r.seedRole(supervise.StateIdle, claim.RoleArchitect)
	if !claim.IsTreeRoot(c.Issue, c.Tree) || c.Locator == nil {
		t.Fatalf("the seeded architect %s of %s is not its tree's root architect with a process (locator %+v)", c.Token, c.Issue, c.Locator)
	}
	m, ok := r.sup.Machine(c.Token)
	if !ok {
		t.Fatalf("no machine supervises %s", c.Token)
	}
	end(t, m, c.Token)
	m.Wait()
	ended := m.Claim()
	if ended.State != supervise.StateQueued || ended.Session == "" || ended.Locator != nil || ended.ProjectReleased() {
		t.Fatalf("after the end %s is %s on session %q with locator %+v (release mark %t), want queued with its session kept, no process and no release mark",
			c.Token, ended.State, ended.Session, ended.Locator, ended.ProjectReleased())
	}
	return r, m, ended
}

func nativeStopEngine(t *testing.T, r *priorityWakeRig) *workflow.Engine {
	t.Helper()
	pods, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{}
	w.outboxWake.Store(r.runner)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Pods: pods, MessageMarked: w.messageMarked, Clock: r.clock.Now},
		quietLogger(), workflowtest.Core)
	return engine
}

func nativeStopReport(t *testing.T, r *priorityWakeRig, c supervise.Claim, kind string) {
	t.Helper()
	session, role := "", string(c.Token)
	if kind == intake.ListenerWakeAgent {
		session, role = c.Session, ""
	}
	if _, err := intake.ApplyFact(t.Context(), r.pool, "listener", "report-native-stop", intake.ListenerWake{
		Kind: kind, Session: session, Role: role, At: r.clock.Now(), Report: "report-native-stop",
	}, nativeStopEngine(t, r)); err != nil {
		t.Fatalf("apply the listener's report for %s: %v", c.Token, err)
	}
	fence := make(chan struct{})
	r.sup.drained(c.Token, fence)
	testwait.Receive(t, "supervision to drain the listener report", fence)
}

// nativeStopWantStarts runs every architect start row the act queued, lets the wake pacing turn,
// and wants no start row and no launch of the stopped claim, or for the control one of each.
func nativeStopWantStarts(t *testing.T, r *priorityWakeRig, m *supervise.Machine, ended supervise.Claim, wantStart bool, act string) {
	t.Helper()
	launched := nativeStopLaunchesOf(r, ended.Token)
	starts := nativeStopArchitectStarts(t, r, ended.Issue)
	for _, row := range starts {
		if err := r.runner.execute(t.Context(), row); err != nil {
			t.Fatalf("execute the start row %d of %s: %v", row.ID, ended.Token, err)
		}
	}
	for range 3 {
		if !r.clock.fireNext() {
			break
		}
	}
	m.Wait()
	after := m.Claim()
	relaunched := nativeStopLaunchesOf(r, ended.Token) - launched
	if !wantStart {
		if len(starts) != 0 || relaunched != 0 || after.State != supervise.StateQueued {
			t.Fatalf("after %s, %d architect start rows are queued for %s (rows %v), it was launched %d times and stands %s; "+
				"want no start row, no launch and the claim left queued: the claim was stopped (legion claims stop / agents/stop)",
				act, len(starts), ended.Token, nativeStopRowIDs(starts), relaunched, after.State)
		}
		return
	}
	if len(starts) != 1 || relaunched == 0 || after.State == supervise.StateQueued {
		t.Fatalf("control: after %s, %d architect start rows are queued for %s, it was launched %d times and stands %s; "+
			"want one start row and a launch: the check must see a start when one comes", act, len(starts), ended.Token, relaunched, after.State)
	}
}

func nativeStopArchitectStarts(t *testing.T, r *priorityWakeRig, issue string) []record.OutboxRow {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id, kind, issue, payload, created_at from outbox
		where kind = $1 and issue = $2 and payload->>'op' = 'start' and payload->>'role' = $3 order by id`,
		string(record.OutboxKindSupervise), issue, string(claim.RoleArchitect))
	if err != nil {
		t.Fatalf("read the architect start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var out []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		var created time.Time
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &created); err != nil {
			t.Fatalf("scan a start row of %s: %v", issue, err)
		}
		row.CreatedAt = created
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the architect start rows of %s: %v", issue, err)
	}
	return out
}

func nativeStopLaunchesOf(r *priorityWakeRig, token claim.Token) int {
	n := 0
	for _, launch := range r.rt.launches() {
		if launch.claim == token {
			n++
		}
	}
	return n
}

func nativeStopRowIDs(rows []record.OutboxRow) []int64 {
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}
