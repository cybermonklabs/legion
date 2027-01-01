package daemon

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestVerifiedCloseFencesTheOriginalLaunchAfterTodo(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRigOn(t, false, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
	r.patch(map[string]string{"repo": "acme/widgets"})
	st, sup := r.w.bootStore, r.w.outbox.supervisor
	sup.deps.TaskClaim = st.HasTaskClaim
	r.reconcile("to take the original task")
	r.reconcile("to start its worker")
	_, slot := r.read()
	old, found, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
	if err != nil || !found || old.ProcessLocator == nil {
		t.Fatalf("original launch = %+v, found %t, error %v", old, found, err)
	}
	machine, unpin, found, err := sup.MachineOf(r.ctx, old.Claim)
	if err != nil || !found {
		t.Fatalf("original claim found %t, error %v", found, err)
	}
	defer unpin()
	sup.deps.Conns.(*fake.Conns).Register(old.Claim, fake.NewConn())
	process := issueRig{t: t, ctx: r.ctx}
	process.sayReady(old.Claim, machine)
	r.reconcile("to deliver the original task")
	testwait.Returns(t, "the original worker to receive its task", machine.Wait)
	session := machine.Claim().Session
	if eligible, err := r.client.TaskLaunchEligible(r.ctx, old.TaskLaunch, session, old.TaskLaunchProof); err != nil || !eligible {
		t.Fatalf("original launch before close: eligible %t, error %v", eligible, err)
	}
	db, err := pgx.Connect(r.ctx, r.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(r.ctx)
	if _, err := db.Exec(r.ctx, `with closed as (
		insert into events(issue_key, seq, type, actor, payload, notify)
		select key, last_seq + 1, 'issue.closed', jsonb_build_object('kind', 'session', 'id', $2::text),
			jsonb_build_object('key', key, 'status', 'done', 'closed_at', now(),
				'close', jsonb_build_object('disposition', 'verified', 'request_id', gen_random_uuid())), false
		from issues where key = $1 returning seq
	) update issues set status = 'done', closed_at = now(), last_seq = closed.seq from closed where key = $1`,
		r.issue, dispatch.DaemonSession(r.issue)); err != nil {
		t.Fatal(err)
	}
	r.move("todo")
	r.move("in_progress")
	if eligible, err := r.client.TaskLaunchEligible(r.ctx, old.TaskLaunch, session, old.TaskLaunchProof); eligible || !dispatch.ReportConflict(err) {
		t.Fatalf("original launch after verified close and Todo: eligible %t, error %v", eligible, err)
	}
}
