package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The cases here hold to one rule, the whole way from the fact to the told row: a confirmation
// raises what the prompt of the turn it confirms carried, never what the task holds when the turn
// starts. A send that never reached the agent carried nothing, and a task retired before its
// turn's result said the turn ran gives its news back. Each case runs through the daemon's own
// parts, as the newsPathRig cases do.

// reviewerBetweenTurns moves key from testing into reviewing, has its reviewer take the phase task
// that move starts and end its turn on it, and answers the reviewer's machine, connection and
// token. The move queued the reconcile of the tree's news, which has not run: the phase start
// carried none of the news the reviewer is owed, since what changed is not recorded yet.
func (r *newsPathRig) reviewerBetweenTurns(key string) (*supervise.Machine, *fake.Conn, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, key, claim.RoleReviewer)
	r.complete(key)
	r.run(startOf(key, claim.RoleReviewer, false))
	reviewer, conn := r.connect(key, claim.RoleReviewer)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, r.t, reviewer, token)
	if held := reviewer.Claim().Pending; held != nil {
		r.t.Fatalf("the reviewer of %s holds %+v after its phase task's turn, want nothing: the case's own premise", key, held)
	}
	return reviewer, conn, token
}

// queueNewsTask runs the reconcile the move into reviewing queued, which records what changed and
// queues the news-only start of key's reviewer, and runs that start, which hands the reviewer its
// news task: sent at once to a reviewer between turns, or held behind a turn the reviewer is in.
func (r *newsPathRig) queueNewsTask(key string) {
	r.t.Helper()
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) == 0 {
		r.t.Fatal("no design_changes row ran, want the one the move into reviewing queued")
	}
	if got := r.run(startOf(key, claim.RoleReviewer, true)); len(got) != 1 {
		r.t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
}

// restartDaemon is the daemon stopped and booted again: a supervisor of its own, with the same
// dependencies and a connection directory of its own, restores every claim the store holds, as the
// boot does (supervisor.restore), and the outbox runs its rows against it from here on.
func (r *newsPathRig) restartDaemon() {
	r.t.Helper()
	st, ok := r.sup.deps.Store.(*store.Store)
	if !ok {
		r.t.Fatalf("the rig's claim store is %T, want the daemon's", r.sup.deps.Store)
	}
	stored, err := st.EveryClaimOfProject(r.ctx, "legion")
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	deps := r.sup.deps
	r.sup.stop()
	sup := newSupervisor(context.Background(), nil, "legion", r.t.TempDir(), quietLogger())
	deps.Conns = fake.NewConns()
	sup.deps = deps
	r.t.Cleanup(sup.stop)
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	r.sup, r.conns, r.runner.supervisor = sup, deps.Conns.(*fake.Conns), sup
}

// reconnect is the shim of key's role connecting to the booted daemon, its agent in a turn where
// streaming says so: the connection registers, and the machine and the connection are answered. A
// hello, posted by the caller, is what sends the task the claim holds.
func (r *newsPathRig) reconnect(key string, role claim.Role, streaming bool) (*supervise.Machine, *fake.Conn) {
	r.t.Helper()
	token := mustClaimToken(r.t, key, role)
	machine, found := r.sup.Machine(token)
	if !found {
		r.t.Fatalf("the booted daemon restored no claim of %s's %s", key, role)
	}
	conn := fake.NewConn()
	conn.SetStreaming(streaming)
	r.conns.Register(token, conn)
	return machine, conn
}

// hello is the shim of machine's claim saying hello on its connection, which sends what the claim
// holds; it waits for the send's outcome.
func (r *newsPathRig) hello(machine *supervise.Machine) {
	r.t.Helper()
	held := machine.Claim()
	if err := machine.Handle(r.ctx, supervise.StreamHello{Claim: held.Token, Generation: held.Generation}); err != nil {
		r.t.Fatalf("hello of %s: %v", held.Token, err)
	}
	machine.Wait()
}

// sweepNews is the entry sweep's backstop for news of the approved design, as its tick runs it
// (queueOwedDesignNews): a design_changes row for each tree owed news that no row will reconcile.
func (r *newsPathRig) sweepNews() {
	r.t.Helper()
	w := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(), dispatchProject: "LEGION",
		log: quietLogger()}
	if err := w.queueOwedDesignNews(r.ctx); err != nil {
		r.t.Fatalf("the sweep's queue of owed news: %v", err)
	}
}

// The reviewer's news task meets a transport error before its prompt reaches the agent. The daemon
// restarts, and the agent of the booted daemon is in a turn of its own, an Envoy message's, when
// its first turn start is read: that turn is not the task's, so it confirms nothing and raises
// nothing. The turn's end sends the task, and the turn its prompt starts confirms it.
func TestARestartNeverConfirmsANewsTaskWhoseSendFailedBeforeItsPrompt(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathRoot)
	conn.FailPrompt(errors.New("the worker stream closed before receiving the prompt"))
	r.queueNewsTask(pathRoot)
	reviewer.Wait()
	if held := reviewer.Claim().Pending; held == nil || !held.Prompted || !held.ConfirmedAt.IsZero() || !held.DeliveredAt.IsZero() {
		t.Fatalf("the reviewer holds %+v after the failed send, want an attempted task that is unconfirmed and undelivered", held)
	}

	conn.FailPrompt(nil)
	r.restartDaemon()
	restored, booted := r.reconnect(pathRoot, claim.RoleReviewer, true)
	if err := restored.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("a turn of the agent's own starts: %v", err)
	}
	if held := restored.Claim().Pending; held == nil || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the booted daemon's reviewer holds %+v after a turn of the agent's own, want the news task unconfirmed: no prompt of it reached the agent", held)
	}
	r.wantTold("after a turn of the agent's own", pathRoot, record.AudienceHolder, 3)

	booted.SetStreaming(false)
	if err := restored.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the agent's own turn ends: %v", err)
	}
	restored.Wait()
	sent := r.delivered(restored)
	if prompted := booted.Prompts(); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID ||
		!strings.Contains(prompted[0].Message, "version 4, since version 3, which your phase last took") {
		t.Fatalf("the booted daemon's prompts = %+v, want the news task, once", prompted)
	}
	r.startTurn(restored)
	r.wantTold("after the turn the news task's prompt started", pathRoot, record.AudienceHolder, 4)
}

// The reviewer's news task is confirmed by its turn, which raises what it told. While that turn
// runs, an operator gives the reviewer a task, which takes the confirmed task's place. The turn then
// ends in a provider error, whose result names a task the claim no longer holds, so the fence drops
// it as stale and nothing takes the news back there. The retirement gave it back: the reviewer is
// owed the news again, and once its operator's task is done, the sweep's reconcile sends it again.
func TestAConfirmedNewsTaskANewerTaskReplacedBeforeItsTurnsResultGivesItsNewsBack(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathRoot)
	r.queueNewsTask(pathRoot)
	news := r.delivered(reviewer)
	r.startTurn(reviewer)
	r.wantTold("after the news task's confirmation", pathRoot, record.AudienceHolder, 4)

	if err := reviewer.Handle(r.ctx, supervise.RequestDeliver{Claim: token, Task: "Say where the review stands."}); err != nil {
		t.Fatalf("the operator's task: %v", err)
	}
	if held := reviewer.Claim().Pending; held == nil || held.ID == news.ID {
		t.Fatalf("the reviewer holds %+v after the operator's task, want that task in the news task's place", held)
	}
	if err := reviewer.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the news task's turn ends: %v", err)
	}
	if err := reviewer.Handle(r.ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: news.ID, AgentInvoked: true,
		Error: "overloaded_error: Overloaded", HTTPStatus: 529}); err != nil {
		t.Fatalf("the news task's prompt reports its provider error: %v", err)
	}
	reviewer.Wait()
	r.wantTold("after the provider error the fence dropped", pathRoot, record.AudienceHolder, 3)

	r.delivered(reviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	before := len(conn.Prompts())
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that carries the news again", len(got))
	}
	again := r.delivered(reviewer)
	if prompted := promptsAfter(conn, before); len(prompted) != 1 || prompted[0].DeliveryID != again.ID ||
		!strings.Contains(prompted[0].Message, "version 4, since version 3, which your phase last took") {
		t.Fatalf("the reviewer's prompts after the sweep = %+v, want the news task again, once", prompted)
	}
	r.startTurn(reviewer)
	r.wantTold("after the confirmation of the news sent again", pathRoot, record.AudienceHolder, 4)
}

// The reviewer's news task is sent, and Oh My Pi takes its prompt and runs its turn to its end,
// but the reviewer's machine is handed that turn's start and end before the send's
// acknowledgement: the stream's frames reach it on the stream's queue, and the acknowledgement on
// the send's own goroutine, in whatever order the two are scheduled. The turn's start is taken for
// the task's while the send is in flight, which confirms it, and its end retires nothing while
// that send has had no answer. The prompt's result, decided after the acknowledgement or before
// it, says the turn ran, which makes the credit of the news final: the reviewer took version 4
// once, and the sweep queues no reconcile to tell it again. A task retired at that end has its
// result dropped as stale and gives the news back, and the reviewer is told version 4 twice.
// A pause held over that turn also waits: a stop before the result would delete the delivery's
// only credit for version 4. The result folds the credit into the told row before the pause
// stops the claim and the delivery is retired.
func TestANewsTaskWhoseTurnEndsBeforeItsSendIsAcknowledgedIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		resultFirst bool
		pause       bool
	}{
		{name: "the acknowledgement, then the result"},
		{name: "the result, then the acknowledgement", resultFirst: true},
		{name: "a held pause, then the result before the acknowledgement", resultFirst: true, pause: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
			// The case holds the news task's send at the door while its turn starts and ends, so
			// the send's own deadline is a hang guard here and no part of what the case reads.
			r.sup.deps.Timeouts.RPC = testwait.Remaining(t)
			flag := &orderPause{}
			if tc.pause {
				st := r.sup.deps.Store.(*store.Store)
				pods, err := st.PodRecordsOf("LEGION")
				if err != nil {
					t.Fatal(err)
				}
				pauses := &projectPause{
					store: st, records: projectRecords{Store: r.records, project: "LEGION"},
					pods: pods, project: "LEGION", token: "legion", now: time.Now,
					log: quietLogger(), workflow: &workflowRuntime{},
				}
				r.sup.deps.Paused = flag.Paused
				r.sup.deps.PauseStopped = pauses.stopped
			}
			r.told(pathRoot, record.AudienceHolder, 3)
			r.told(pathRoot, record.AudienceArchitect, 4)
			reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
			gated := newGatedPrompt()
			r.conns.Register(token, gated)
			r.queueNewsTask(pathRoot)
			news := testwait.Receive(t, "the send of the reviewer's news task", gated.entered)

			if err := reviewer.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("the news task's turn starts: %v", err)
			}
			if held := reviewer.Claim().Pending; held == nil || held.ID != news || held.ConfirmedAt.IsZero() {
				t.Fatalf("the reviewer holds %+v after its turn started, want the news task %s confirmed: its send is in flight", held, news)
			}
			if tc.pause {
				id := openLegionPause(t, r.pool, time.Now())
				flag.id.Store(id)
				err := reviewer.Handle(r.ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByReleased, Pause: id})
				if !errors.Is(err, supervise.ErrSuspendHeld) {
					t.Fatalf("pause stop during the news task's turn = %v, want it held", err)
				}
			}
			if err := reviewer.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
				t.Fatalf("the news task's turn ends: %v", err)
			}
			if tc.pause && reviewer.Claim().State != supervise.StateIdle {
				t.Fatalf("reviewer state after turn end = %s, want idle until the result decides the task", reviewer.Claim().State)
			}
			acknowledge := func() {
				gated.release <- struct{}{}
				reviewer.Wait()
			}
			result := func() {
				if err := reviewer.Handle(r.ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: news, AgentInvoked: true}); err != nil {
					t.Fatalf("the news task's prompt reports that its turn ran: %v", err)
				}
			}
			if tc.resultFirst {
				result()
				acknowledge()
			} else {
				acknowledge()
				result()
			}
			reviewer.Wait()
			if held := reviewer.Claim().Pending; held != nil {
				t.Fatalf("the reviewer holds %+v after its news task's result and acknowledgement, want nothing", held)
			}
			if tc.pause {
				if state := reviewer.Claim().State; state != supervise.StateSuspended {
					t.Fatalf("reviewer state after the result = %s, want suspended by the held pause stop", state)
				}
				var pending bool
				if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from pending_task_deliveries where claim_token = $1)`, token).Scan(&pending); err != nil {
					t.Fatalf("read the reviewer's pending delivery: %v", err)
				}
				if pending {
					t.Fatal("the store still holds the delivery, so the told version might only be its temporary credit")
				}
				endLegionPause(t, r.pool, flag.id.Load(), time.Now())
				flag.id.Store(0)
			}
			r.wantTold("after the news task's result and acknowledgement", pathRoot, record.AudienceHolder, 4)
			r.sweepNews()
			if rows := r.held(ofKind(record.OutboxKindDesignChanges)); len(rows) != 0 {
				t.Fatalf("the sweep queued %d reconciles of the tree's news, want none: the reviewer took version 4 once", len(rows))
			}
		})
	}
}
