package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The cases here hold to one rule, the whole way from the fact to the told row: a take raises what
// the message it took carried (supervise's Delivery.Carried), never what the task holds when the
// turn starts. A send renders a task's news again from the record, so a later publication can carry
// an opening an earlier one did not, and the message the agent takes can be the earlier one: after
// a restart, or after the gate closed and opened again. A send that never reached the listener
// carried nothing, and a task retired before its turn ended gives its news back. Each case runs
// through the daemon's own parts, as the newsPathRig cases do.

const (
	// carriedOpened is the opening sentence of the rig's gate at version 4 of its spec.
	carriedOpened = "The design gate of LEGION-800 opened: a person approved version 4 of its spec document (artifact-800)"
	// pathChecks is the Verification document a rig's root registers beside its spec.
	pathChecks = "artifact-800-checks"
)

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

// closeAndReopen is a person requesting changes to version 4 of the root's spec, which closes the
// gate and tells every holder so, and then approving version 4 again, which opens it while the
// reviewer is still owed news, so the reviewer is sent no opened message and its row owes the
// opening.
func (r *newsPathRig) closeAndReopen() {
	r.t.Helper()
	r.dispatchEvent(intake.DispatchArtifactChangesRequested, 4)
	r.dispatchEvent(intake.DispatchArtifactApproved, 4)
	r.run(ofKind(record.OutboxKindRoleMessage))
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
	stored, err := snapshotClaims(r.ctx, st, "legion")
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	deps := r.sup.deps
	r.sup.stop()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", r.t.TempDir(), quietLogger())
	deps.Conns = fake.NewConns()
	sup.deps = deps
	tasksOf(sup).heldThrough(sup)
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
	testwait.Returns(r.t, string(held.Token)+"'s machine's decisions in flight to end", machine.Wait)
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

// An earlier daemon published the reviewer its news task, the change list of version 4 and no
// opening, and stopped before the agent took it. The gate then closed and opened again while the
// reviewer was still owed that news, so its row owes the opening and no opened message went. The
// booted daemon publishes nothing again: the earlier publication still waits on the holder's
// subject (supervise's publicationStands). The agent's take of that message raises what it
// carried, the version it told, and leaves the opening owed.
func TestARestartsConfirmationOfATaskSentWithoutTheOpeningLeavesTheOpeningOwed(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, _ := r.reviewerBetweenTurns(pathRoot)
	r.queueNewsTask(pathRoot)
	first := r.delivered(reviewer)
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || len(news.Openings) != 0 {
		t.Fatalf("the reviewer's news task carries %+v, want the item of version 4 and no opening", news)
	}

	r.closeAndReopen()
	r.wantTold("at the reopening", pathRoot, record.AudienceHolder, 3, true)

	r.restartDaemon()
	restored, _ := r.reconnect(pathRoot, claim.RoleReviewer, false)
	before := len(r.sent(restored))
	r.hello(restored)
	if again := r.sentAfter(restored, before); len(again) != 0 {
		t.Fatalf("the booted daemon published %+v, want nothing: the earlier daemon's message still waits for the agent", again)
	}
	if held := restored.Claim().Pending; held == nil || held.ID != first.ID || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the booted daemon's reviewer holds %+v, want the task %s the earlier daemon published, untaken", held, first.ID)
	}

	r.startTurn(restored)
	r.wantTold("after the take of a task published without the opening", pathRoot, record.AudienceHolder, 4, true)
}

// The gate closes and opens again while the reviewer, between turns, is owed version 4, so the news
// task the reconcile then queues is published carrying the opening. Before the agent takes it the
// gate closes and opens again: the reviewer is told the close, and the reopening owes it a new
// opening, which no message tells. The take raises what the message it took carried: the version
// it told is raised, and the new opening stays owed. The reviewer is then told the reopening by a
// task of its own, which the sweep's reconcile queues once the reviewer holds no task, and that
// task's take clears it.
func TestAConfirmationOfAnOpeningACloseAndReopeningReplacedLeavesTheReopeningOwedAndItIsTold(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	r.closeAndReopen()
	r.wantTold("at the first reopening", pathRoot, record.AudienceHolder, 3, true)
	before := len(r.sent(reviewer))
	r.queueNewsTask(pathRoot)
	sent := r.delivered(reviewer)
	if prompted := r.sentAfter(reviewer, before); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID ||
		!strings.Contains(prompted[0].Message, carriedOpened) {
		t.Fatalf("the reviewer's publishes of its news task = %+v, want the news task leading with the opening", prompted)
	}

	r.closeAndReopen()
	r.wantTold("at the second reopening", pathRoot, record.AudienceHolder, 3, true)
	r.startTurn(reviewer)
	r.wantTold("after the take of the task that carried the first opening", pathRoot, record.AudienceHolder, 4, true)

	endTurn(r.ctx, t, reviewer, token)
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	before = len(r.sent(reviewer))
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the reopening", len(got))
	}
	told := r.delivered(reviewer)
	prompted := r.sentAfter(reviewer, before)
	if len(prompted) != 1 || prompted[0].DeliveryID != told.ID || strings.Count(prompted[0].Message, carriedOpened) != 1 {
		t.Fatalf("the reviewer's publishes after the sweep = %+v, want one task telling the reopening", prompted)
	}
	r.startTurn(reviewer)
	r.wantTold("after the take of the task that told the reopening", pathRoot, record.AudienceHolder, 4, false)
}

// The reviewer's news task meets a listener that does not answer, so its publish stores nothing for
// the agent. The daemon restarts and publishes the task, and the agent of the booted daemon then
// starts a turn of its own, an Envoy message's, with no card of the task: that turn took nothing,
// so it confirms nothing and raises nothing. The agent's take of the task confirms it. The task
// keeps its id across the restart, and its publication carried the news the delivery's row keeps
// (supervise's Delivery.Carried), so that take raises it.
func TestARestartNeverConfirmsANewsTaskWhoseSendFailedBeforeItsPrompt(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	tasks := tasksOf(r.sup)
	tasks.answerWith(func(rigTask) (string, error) { return "", errors.New("the listener did not answer") })
	r.queueNewsTask(pathRoot)
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	if held := reviewer.Claim().Pending; held == nil || !held.ConfirmedAt.IsZero() || !held.DeliveredAt.IsZero() || held.EventID != "" {
		t.Fatalf("the reviewer holds %+v after the failed send, want a task that is unconfirmed, unread and stored for nobody", held)
	}

	tasks.answerWith(nil)
	r.restartDaemon()
	restored, _ := r.reconnect(pathRoot, claim.RoleReviewer, false)
	before := len(r.sent(restored))
	r.hello(restored)
	sent := r.delivered(restored)
	if prompted := r.sentAfter(restored, before); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID ||
		!strings.Contains(prompted[0].Message, "version 4, since version 3, which your phase last took") {
		t.Fatalf("the booted daemon's publishes = %+v, want the news task, once", prompted)
	}
	if err := restored.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("a turn of the agent's own starts: %v", err)
	}
	if held := restored.Claim().Pending; held == nil || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the booted daemon's reviewer holds %+v after a turn of the agent's own, want the news task unconfirmed: that turn took no card of it", held)
	}
	r.wantTold("after a turn of the agent's own", pathRoot, record.AudienceHolder, 3, false)
	if err := restored.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the agent's own turn ends: %v", err)
	}
	testwait.Returns(t, "the restored reviewer's machine's decisions in flight to end", restored.Wait)

	r.startTurn(restored)
	r.wantTold("after the take of the news task", pathRoot, record.AudienceHolder, 4, false)
}

// An unpublished tester news task is not taken by a different turn after daemon restart.
// Its own card must credit the news it carried.
func TestARestartOfTheTesterCreditsUnpublishedNewsOnlyWhenItTakesItsOwnCard(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	token := mustClaimToken(t, pathRoot, claim.RoleTester)
	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleTester, false))
	tester, _ := r.connect(pathRoot, claim.RoleTester)
	r.delivered(tester)
	r.startTurn(tester)
	endTurn(r.ctx, t, tester, token)
	tasks := tasksOf(r.sup)
	tasks.answerWith(func(rigTask) (string, error) { return "", errors.New("the listener did not store the task") })
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) == 0 {
		t.Fatal("the move to testing did not queue design changes")
	}
	if got := r.run(startOf(pathRoot, claim.RoleTester, true)); len(got) != 1 {
		t.Fatalf("ran %d tester news-only starts, want one", len(got))
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", tester.Wait)
	if p := tester.Claim().Pending; p == nil || !p.ConfirmedAt.IsZero() || p.EventID != "" {
		t.Fatalf("pending %+v after the failed publish, want the unpublished news task", p)
	}
	before := len(r.sent(tester))
	tasks.answerWith(nil)
	r.restartDaemon()
	restored, _ := r.reconnect(pathRoot, claim.RoleTester, false)
	if err := restored.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatal(err)
	}
	r.hello(restored)
	r.wantTold("after a turn of the agent's own", pathRoot, record.AudienceHolder, 3, false)
	if err := restored.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the restored tester's machine's decisions in flight to end", restored.Wait)
	delivered := r.delivered(restored)
	if sent := r.sentAfter(restored, before); len(sent) != 1 || sent[0].DeliveryID != delivered.ID ||
		!strings.Contains(sent[0].Message, "version 4, since version 3, which your phase last took") {
		t.Fatalf("published %+v after restart, want the news task once", sent)
	}
	r.startTurn(restored)
	r.wantTold("after the take of the news task", pathRoot, record.AudienceHolder, 4, false)
}

// The reviewer's news task is taken in its turn, which raises what it carried. While that turn
// runs, an operator gives the reviewer a task, which takes the taken task's place. The turn then
// ends with its last answer stopped on the provider's failure: the task that turn took is no longer
// the claim's, so nothing takes the news back there. The retirement gave it back: the reviewer is
// owed the news again, and once its operator's task is done, the sweep's reconcile sends it again.
func TestAConfirmedNewsTaskANewerTaskReplacedBeforeItsTurnsResultGivesItsNewsBack(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	r.queueNewsTask(pathRoot)
	news := r.delivered(reviewer)
	r.startTurn(reviewer)
	r.wantTold("after the news task's take", pathRoot, record.AudienceHolder, 4, false)

	if err := reviewer.Handle(r.ctx, supervise.RequestDeliver{Claim: token, Task: "Say where the review stands."}); err != nil {
		t.Fatalf("the operator's task: %v", err)
	}
	if held := reviewer.Claim().Pending; held == nil || held.ID == news.ID {
		t.Fatalf("the reviewer holds %+v after the operator's task, want that task in the news task's place", held)
	}
	if err := reviewer.Handle(r.ctx, supervise.StreamAnswered{Claim: token, Model: workedProvider + "/" + workedModel,
		StopReason: "error", Generation: reviewer.Claim().Generation}); err != nil {
		t.Fatalf("the news task's turn answers with its provider error: %v", err)
	}
	if err := reviewer.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the news task's turn ends: %v", err)
	}
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	r.wantTold("after the provider error of a turn whose task was replaced", pathRoot, record.AudienceHolder, 3, false)

	r.delivered(reviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	before := len(r.sent(reviewer))
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that carries the news again", len(got))
	}
	again := r.delivered(reviewer)
	if prompted := r.sentAfter(reviewer, before); len(prompted) != 1 || prompted[0].DeliveryID != again.ID ||
		!strings.Contains(prompted[0].Message, "version 4, since version 3, which your phase last took") {
		t.Fatalf("the reviewer's publishes after the sweep = %+v, want the news task again, once", prompted)
	}
	r.startTurn(reviewer)
	r.wantTold("after the take of the news sent again", pathRoot, record.AudienceHolder, 4, false)
}

// The reviewer's news task is published, and Oh My Pi takes its card and runs its turn — its model
// answering — before the publish's answer reaches the reviewer's machine: the listener stores the
// message and hands the session its card before the daemon reads its answer, and the stream's
// frames and that answer reach the machine on two paths, in whatever order they are scheduled. The
// machine keeps a card that names no publication it has been answered for (supervise's seenCard),
// and the answer that names it is read as that card's take, whether it comes inside the turn or
// after its end: the reviewer took version 4 once, and the sweep queues no reconcile to tell it
// again. A pause held over that turn also waits: a stop before the turn's end would delete the
// delivery's only credit for version 4. The turn's end folds the credit into the told row before
// the pause stops the claim and the delivery is retired.
func TestANewsTaskWhoseTurnEndsBeforeItsSendIsAcknowledgedIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// answerLast is whether the publish's answer reaches the machine only after the turn's end.
		answerLast bool
		pause      bool
	}{
		{name: "the publish's answer inside the turn"},
		{name: "the publish's answer after the turn's end", answerLast: true},
		{name: "a held pause, then the turn's end", pause: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
			// The case holds the publish's answer while the turn starts and ends, so the send's own
			// deadline is a hang guard here and no part of what the case reads.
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
			gated := tasksOf(r.sup).holdAnswersTo(token)
			r.queueNewsTask(pathRoot)
			task := testwait.Receive(t, "the publish of the reviewer's news task", gated.stored)
			answerPublish := func() {
				select {
				case gated.release <- struct{}{}:
				case <-testwait.Context(t).Done():
					t.Fatal("the reviewer's news task's publish answer was not released before testwait.Context ended")
				}
				testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
			}

			for _, ev := range []supervise.Event{
				supervise.StreamCardTaken{Claim: token, EventID: task.EventID},
				supervise.StreamTurnStart{Claim: token},
				workedAnswered(token, reviewer.Claim().Generation),
			} {
				if err := reviewer.Handle(r.ctx, ev); err != nil {
					t.Fatalf("handle %T of the news task's turn: %v", ev, err)
				}
			}
			if !tc.answerLast {
				answerPublish()
				if held := reviewer.Claim().Pending; held == nil || held.ID != task.DeliveryID || held.ConfirmedAt.IsZero() {
					t.Fatalf("the reviewer holds %+v once the publish was answered, want the news task %s confirmed by the card it took first", held, task.DeliveryID)
				}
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
			if tc.answerLast {
				answerPublish()
			}
			testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
			if held := reviewer.Claim().Pending; held != nil {
				t.Fatalf("the reviewer holds %+v after its news task's turn and publish answer, want nothing", held)
			}
			if tc.pause {
				if state := reviewer.Claim().State; state != supervise.StateSuspended {
					t.Fatalf("reviewer state after the turn's end = %s, want suspended by the held pause stop", state)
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
			r.wantTold("after the news task's turn and publish answer", pathRoot, record.AudienceHolder, 4, false)
			r.sweepNews()
			if rows := r.held(ofKind(record.OutboxKindDesignChanges)); len(rows) != 0 {
				t.Fatalf("the sweep queued %d reconciles of the tree's news, want none: the reviewer took version 4 once", len(rows))
			}
		})
	}
}

// checksEvent applies a Dispatch event of the root's Verification document (pathChecks) through
// the engine and then admission, as dispatchEvent applies one of its spec.
func (r *newsPathRig) checksEvent(kind intake.DispatchArtifactKind, version int) {
	r.t.Helper()
	r.marks++
	fact := intake.DispatchArtifact{Key: r.root, ArtifactID: pathChecks, Kind: kind, Version: version, Mark: record.EventMark{Seq: r.marks}}
	if kind == intake.DispatchArtifactApproved {
		fact.Actor = dispatch.Actor{Kind: "user", ID: "alice"}
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("checks-%s-%d-%d", kind, version, r.marks), fact, r.engine, r.admission)
}

// A child's reviewer is published a news task (spec 3 to 4, no opening). A Verification version
// closes the gate and its approval opens it while the reviewer is still owed spec 4, so its row
// owes the opening. Another Verification version closes the gate, which settles that opening, and
// the agent takes the news task, which says nothing of an opening: its take raises spec to 4. The
// Verification document is approved: the reviewer is owed nothing now, so it is sent the opened
// message, which settles the opening too. A version of the spec that changes ask blocks alone,
// which Dispatch carries approved, then sends the reviewer nothing: the reconcile raises what it
// took.
func TestAnOpenedMessageAndACloseSettleTheOpeningSoADecisionOnlyVersionSendsNothing(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: r.root, Step: record.DesignStepCriteria, ArtifactID: pathChecks,
			LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: r.marks}, EverOpened: true}); err != nil {
			return err
		}
		for _, told := range []struct {
			issue    string
			audience record.DesignAudience
			versions map[record.DesignStep]int
		}{
			{pathRoot, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 1}},
			{pathRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 1}},
			{pathChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3}},
		} {
			if err := r.records.RaiseTold(r.ctx, tx, told.issue, told.audience, "", raisedTo(told.versions), time.Now()); err != nil {
				return err
			}
		}
		return nil
	})

	// Step 1: the news task is published to the reviewer between turns.
	reviewer, _, token := r.reviewerBetweenTurns(pathChild)
	before := len(r.sent(reviewer))
	r.queueNewsTask(pathChild)
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || news.Items[0].To != 4 || len(news.Openings) != 0 {
		t.Fatalf("the news task carries %+v, want spec 4 and no opening", news)
	}
	sent := r.delivered(reviewer)
	if prompted := r.sentAfter(reviewer, before); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID || strings.Contains(prompted[0].Message, "opened") {
		t.Fatalf("the reviewer's publishes of its news task = %+v, want the news task, saying nothing of an opening", prompted)
	}

	// Step 2: a Verification version closes the gate, and its approval opens it.
	r.checksEvent(intake.DispatchArtifactVersion, 2)
	r.checksEvent(intake.DispatchArtifactApproved, 2)
	r.run(ofKind(record.OutboxKindRoleMessage))
	r.wantTold("at the opening", pathChild, record.AudienceHolder, 3, true)

	// Step 3: another Verification version closes the gate, and the agent takes the news task
	// while it is closed.
	r.checksEvent(intake.DispatchArtifactVersion, 3)
	r.run(ofKind(record.OutboxKindRoleMessage))
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	if took, _ := r.toldOf(pathChild, record.AudienceHolder).Took(record.DesignStepSpec); took != 4 {
		t.Fatalf("the reviewer took spec %d after the news task's confirmation, want 4", took)
	}

	// Step 4: the Verification document is approved, and the reviewer, owed nothing, is sent the
	// opened message.
	r.checksEvent(intake.DispatchArtifactApproved, 3)
	r.run(ofKind(record.OutboxKindRoleMessage))
	if published := r.publishedTo(token); len(published) == 0 || !strings.HasPrefix(published[len(published)-1], "The design gate of LEGION-800 opened") {
		t.Fatalf("the reviewer's role messages = %q, want the opened message last", published)
	}

	// Step 5: an ask-only version of the spec, which Dispatch carries approved, sends nothing.
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		if pair.ArtifactID == pathDoc && pair.To == 5 {
			return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
		}
		return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []dispatch.SectionChange{{Heading: "Checks", Change: dispatch.ChangeChanged}}}, nil
	}
	mark, before := r.lastRowID(), len(r.sent(reviewer))
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.run(ofKind(record.OutboxKindDesignChanges))
	r.run(ofKind(record.OutboxKindRoleMessage))
	if addressed := r.seenSince(mark, addressedTo(pathChild, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer after a carried ask-only version = %+v, want none", addressed)
	}
	if prompted := r.sentAfter(reviewer, before); len(prompted) != 0 {
		t.Fatalf("the reviewer's publishes after a carried ask-only version = %+v, want none", prompted)
	}
	r.wantTold("after the carried ask-only version", pathChild, record.AudienceHolder, 5, false)
}

// A restart and a close and reopening together. The reviewer's news task is published carrying
// the opening; before the agent takes it, the gate closes and opens again, and the daemon is
// restarted. The booted daemon publishes nothing again: the earlier publication still waits on the
// holder's subject (supervise's publicationStands). The agent's take of that message raises what it
// carried, version 4 and the earlier opening, and leaves the new opening owed. The next news task
// tells the reopening, and its take clears it.
func TestARestartBetweenAReopeningAndTheTurnOfATaskThatCarriedTheEarlierOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	r.closeAndReopen()
	r.queueNewsTask(pathRoot)
	first := r.delivered(reviewer)
	if news := pendingNewsOf(t, reviewer); len(news.Openings) != 1 {
		t.Fatalf("the reviewer's news task carries %+v, want the opening", news)
	}

	r.closeAndReopen()
	r.restartDaemon()
	restored, _ := r.reconnect(pathRoot, claim.RoleReviewer, false)
	before := len(r.sent(restored))
	r.hello(restored)
	if again := r.sentAfter(restored, before); len(again) != 0 {
		t.Fatalf("the booted daemon published %+v, want nothing: the earlier daemon's message still waits for the agent", again)
	}
	if held := restored.Claim().Pending; held == nil || held.ID != first.ID || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the booted daemon's reviewer holds %+v, want the task %s the earlier daemon published, untaken", held, first.ID)
	}
	r.startTurn(restored)
	r.wantTold("after the take of the task that carried the earlier opening", pathRoot, record.AudienceHolder, 4, true)

	endTurn(r.ctx, t, restored, token)
	testwait.Returns(t, "the restored reviewer's machine's decisions in flight to end", restored.Wait)
	before = len(r.sent(restored))
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the reopening", len(got))
	}
	next := r.delivered(restored)
	if prompted := r.sentAfter(restored, before); len(prompted) != 1 || prompted[0].DeliveryID != next.ID ||
		strings.Count(prompted[0].Message, carriedOpened) != 1 {
		t.Fatalf("the reviewer's publishes after the sweep = %+v, want one task telling the reopening", prompted)
	}
	r.startTurn(restored)
	r.wantTold("after the take of the task that told the reopening", pathRoot, record.AudienceHolder, 4, false)
}
