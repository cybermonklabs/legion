package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	carriedOpened = "The design gate of LEGION-800 opened: a person approved version 4 of its spec document (artifact-800)"
	pathChecks    = "artifact-800-checks"
)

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

func (r *newsPathRig) queueNewsTask(key string) {
	r.t.Helper()
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) == 0 {
		r.t.Fatal("no design_changes row ran, want the one the move into reviewing queued")
	}
	if got := r.run(startOf(key, claim.RoleReviewer, true)); len(got) != 1 {
		r.t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
}

func (r *newsPathRig) closeAndReopen() {
	r.t.Helper()
	r.dispatchEvent(intake.DispatchArtifactChangesRequested, 4)
	r.dispatchEvent(intake.DispatchArtifactApproved, 4)
	r.run(ofKind(record.OutboxKindRoleMessage))
}

func (r *newsPathRig) restartDaemon() {
	r.t.Helper()
	held := r.sup.deps.Store
	if gated, ok := held.(launchGatedStore); ok {
		held = gated.Store
	}
	st, ok := held.(*store.Store)
	if !ok {
		r.t.Fatalf("the rig's claim store is %T, want the daemon's", held)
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
	r.t.Cleanup(sup.stop)
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	r.sup, r.conns, r.runner.supervisor = sup, deps.Conns.(*fake.Conns), sup
}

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

func (r *newsPathRig) hello(machine *supervise.Machine) {
	r.t.Helper()
	held := machine.Claim()
	if err := machine.Handle(r.ctx, supervise.StreamHello{Claim: held.Token, Generation: held.Generation}); err != nil {
		r.t.Fatalf("hello of %s: %v", held.Token, err)
	}
	testwait.Returns(r.t, string(held.Token)+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *newsPathRig) sweepNews() {
	r.t.Helper()
	w := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(), dispatchProject: "LEGION",
		log: quietLogger()}
	if err := w.queueOwedDesignNews(r.ctx); err != nil {
		r.t.Fatalf("the sweep's queue of owed news: %v", err)
	}
}

func TestAnArchitectStartDoesNotNameAWithdrawnApprovalInAnOwedOpening(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		withdraw bool
	}{
		{name: "standing approval"},
		{name: "withdrawn approval", withdraw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsPathRig(t, 1, pathMember{key: pathRoot, at: phase.Admitted},
				pathMember{key: pathChild, parent: pathRoot, at: phase.Planning})
			r.told(pathRoot, record.AudienceArchitect, 1)
			given, restored := carryApprovalToRestoredVersion(t, r.pool, r.records, pathRoot, r.engine)
			r.wantTold("after the restored review reopened the gate", pathRoot, record.AudienceArchitect, 1, true)
			r.told(pathRoot, record.AudienceArchitect, 3)
			r.wantTold("after credit for the version alone", pathRoot, record.AudienceArchitect, 3, true)

			root := readIssue(t, r.pool, pathRoot)
			r.inTx(func(tx pgx.Tx) error {
				start, err := workflow.ArchitectStartOf(r.ctx, tx, r.records, r.engine.RepositoryRenames(), r.engine.GatedSteps(), *root)
				if err != nil {
					return err
				}
				task := workflow.ArchitectStartTask(start)
				row, err := workflow.StartRow(r.ctx, tx, r.records, pathRoot, record.SuperviseRequest{
					Op: "start", Tree: pathRoot, Role: claim.RoleArchitect, Generation: root.Generation, Entry: 1, Task: task,
				}, time.Now())
				if err != nil {
					return err
				}
				return r.records.Enqueue(r.ctx, tx, row)
			})
			if tc.withdraw {
				takeBackCarriedApproval(t, r.pool, r.records, pathRoot, r.engine, given, restored)
				r.wantTold("after the take-back", pathRoot, record.AudienceArchitect, 3, true)
			}

			if rows := r.run(startOf(pathRoot, claim.RoleArchitect, false)); len(rows) != 1 {
				t.Fatalf("the root architect's queued starts = %+v, want the one start of its entry", rows)
			}
			architect, conn := r.connect(pathRoot, claim.RoleArchitect)
			delivery := r.delivered(architect)
			prompts := conn.Prompts()
			if len(prompts) != 1 || prompts[0].DeliveryID != delivery.ID {
				t.Fatalf("the architect's prompts = %+v, want its start once", prompts)
			}
			body := prompts[0].Message
			if !strings.Contains(body, workflow.ArchitectGateOpenLabel) {
				t.Fatalf("the architect read %q, want its gate to stay open", body)
			}
			const openingApproval = "The design gate of LEGION-800 opened: a person approved version 3 of its spec document (artifact-1)"
			if !tc.withdraw {
				if !strings.Contains(body, openingApproval) {
					t.Errorf("the architect read %q, want the owed opening to tell the standing approval of version 3", body)
				}
				return
			}
			if strings.Contains(body, "a person approved version 3") || strings.Contains(body, "a person has approved") {
				t.Errorf("the architect read %q, want the withdrawn approval omitted from the open gate's start and owed opening", body)
			}
		})
	}
}

func TestARestartsConfirmationOfATaskSentWithoutTheOpeningLeavesTheOpeningOwed(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, _ := r.reviewerBetweenTurns(pathRoot)
	r.queueNewsTask(pathRoot)
	r.delivered(reviewer)
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || len(news.Openings) != 0 {
		t.Fatalf("the reviewer's news task carries %+v, want the item of version 4 and no opening", news)
	}

	r.closeAndReopen()
	r.wantTold("at the reopening", pathRoot, record.AudienceHolder, 3, true)

	r.restartDaemon()
	restored, conn := r.reconnect(pathRoot, claim.RoleReviewer, true)
	r.hello(restored)

	if held := restored.Claim().Pending; held == nil || held.ConfirmedAt.IsZero() {
		t.Fatalf("the booted daemon's reviewer holds %+v, want the task the earlier daemon sent confirmed by the turn the agent is in", held)
	}
	if prompted := conn.Prompts(); len(prompted) != 0 {
		t.Fatalf("the booted daemon prompted %+v, want nothing sent into the turn of the earlier prompt", prompted)
	}
	r.wantTold("after the restart's confirmation of a task sent without the opening", pathRoot, record.AudienceHolder, 4, true)
}

func TestALateTurnOfAFirstPromptLeavesTheOpeningItsResendRenderedOwed(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	clock := &heldClock{}
	const wait = 7 * time.Second
	r.sup.deps.Clock, r.sup.deps.Timeouts.RPC = clock, wait
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathRoot)
	r.queueNewsTask(pathRoot)
	first := r.delivered(reviewer)

	r.closeAndReopen()
	r.wantTold("at the reopening", pathRoot, record.AudienceHolder, 3, true)
	if fired := clock.fire(wait); fired != 1 {
		t.Fatalf("timers fired at the wait for the first prompt's turn = %d, want that one wait", fired)
	}
	if held := reviewer.Claim().Pending; held == nil || held.ID != first.ID || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the reviewer holds %+v after the wait ran out, want the task waiting under its id %s, unconfirmed", held, first.ID)
	}

	conn.SetStreaming(true)
	before := len(conn.Prompts())
	r.hello(reviewer)
	resent := promptsAfter(conn, before)
	if len(resent) != 1 || resent[0].DeliveryID != first.ID || !strings.Contains(resent[0].Message, carriedOpened) {
		t.Fatalf("the resend = %+v, want one prompt under %s rendered with the opening the reopening owes", resent, first.ID)
	}
	if state := reviewer.Claim().State; state != supervise.StateWorking {
		t.Fatalf("the reviewer is %s after the shim's answer, want working for the first prompt's turn", state)
	}

	if err := reviewer.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("the first prompt's turn starts: %v", err)
	}
	if held := reviewer.Claim().Pending; held == nil || held.ConfirmedAt.IsZero() {
		t.Fatalf("the reviewer holds %+v after the first prompt's turn started, want the task confirmed", held)
	}
	r.wantTold("after the first prompt's late turn", pathRoot, record.AudienceHolder, 3, true)

	conn.SetStreaming(false)
	endTurn(r.ctx, t, reviewer, token)
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	before = len(conn.Prompts())
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells version 4 and the opening", len(got))
	}
	next := r.delivered(reviewer)
	if prompted := promptsAfter(conn, before); len(prompted) != 1 || prompted[0].DeliveryID != next.ID ||
		strings.Count(prompted[0].Message, carriedOpened) != 1 || !strings.Contains(prompted[0].Message, "version 4, since version 3") {
		t.Fatalf("the reviewer's prompts after the sweep = %+v, want one task telling version 4 and the opening", prompted)
	}
	r.startTurn(reviewer)
	r.wantTold("after the confirmation of the task that told version 4 and the opening", pathRoot, record.AudienceHolder, 4, false)
}

func TestAConfirmationOfAnOpeningACloseAndReopeningReplacedLeavesTheReopeningOwedAndItIsTold(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathRoot)
	ownTurn(r.ctx, t, reviewer, token)
	r.queueNewsTask(pathRoot)
	r.closeAndReopen()
	before := len(conn.Prompts())
	endTurn(r.ctx, t, reviewer, token)
	sent := r.delivered(reviewer)
	if prompted := promptsAfter(conn, before); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID ||
		!strings.Contains(prompted[0].Message, carriedOpened) {
		t.Fatalf("the reviewer's prompts at its turn's end = %+v, want the news task leading with the opening", prompted)
	}

	r.closeAndReopen()
	r.wantTold("at the second reopening", pathRoot, record.AudienceHolder, 3, true)
	r.startTurn(reviewer)
	r.wantTold("after the confirmation of the task that carried the first opening", pathRoot, record.AudienceHolder, 4, true)

	endTurn(r.ctx, t, reviewer, token)
	before = len(conn.Prompts())
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the reopening", len(got))
	}
	told := r.delivered(reviewer)
	prompted := promptsAfter(conn, before)
	if len(prompted) != 1 || prompted[0].DeliveryID != told.ID || strings.Count(prompted[0].Message, carriedOpened) != 1 {
		t.Fatalf("the reviewer's prompts after the sweep = %+v, want one task telling the reopening", prompted)
	}
	r.startTurn(reviewer)
	r.wantTold("after the confirmation of the task that told the reopening", pathRoot, record.AudienceHolder, 4, false)
}

func TestARestartNeverConfirmsANewsTaskWhoseSendFailedBeforeItsPrompt(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathRoot)
	conn.FailPrompt(errors.New("the worker stream closed before receiving the prompt"))
	r.queueNewsTask(pathRoot)
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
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
	r.wantTold("after a turn of the agent's own", pathRoot, record.AudienceHolder, 3, false)

	booted.SetStreaming(false)
	if err := restored.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the agent's own turn ends: %v", err)
	}
	testwait.Returns(t, "the restored reviewer's machine's decisions in flight to end", restored.Wait)
	sent := r.delivered(restored)
	if prompted := booted.Prompts(); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID ||
		!strings.Contains(prompted[0].Message, "version 4, since version 3, which your phase last took") {
		t.Fatalf("the booted daemon's prompts = %+v, want the news task, once", prompted)
	}
	r.startTurn(restored)
	r.wantTold("after the turn the news task's prompt started", pathRoot, record.AudienceHolder, 4, false)
}

func TestAConfirmedNewsTaskANewerTaskReplacedBeforeItsTurnsResultGivesItsNewsBack(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathRoot)
	r.queueNewsTask(pathRoot)
	news := r.delivered(reviewer)
	r.startTurn(reviewer)
	r.wantTold("after the news task's confirmation", pathRoot, record.AudienceHolder, 4, false)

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
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	r.wantTold("after the provider error the fence dropped", pathRoot, record.AudienceHolder, 3, false)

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
	r.wantTold("after the confirmation of the news sent again", pathRoot, record.AudienceHolder, 4, false)
}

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
			r.sup.deps.Timeouts.RPC = testwait.Remaining(t)
			flag := &orderPause{}
			if tc.pause {
				r.sup.deps.Paused = flag.Paused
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
				err := reviewer.Handle(r.ctx, supervise.RequestEnd{Claim: token})
				if !errors.Is(err, supervise.ErrInTurn) {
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
				select {
				case gated.release <- struct{}{}:
				case <-testwait.Context(t).Done():
					t.Fatal("the reviewer's news task's send took no acknowledgement before testwait.Context ended")
				}
				testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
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
			testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
			if held := reviewer.Claim().Pending; held != nil {
				t.Fatalf("the reviewer holds %+v after its news task's result and acknowledgement, want nothing", held)
			}
			if tc.pause {
				if err := reviewer.Handle(r.ctx, supervise.RequestEnd{Claim: token}); err != nil {
					t.Fatalf("the pause's end asked again after the result: %v", err)
				}
				if state := reviewer.Claim().State; state != supervise.StateQueued {
					t.Fatalf("reviewer state after the pause's end = %s, want queued with its session kept", state)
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
			r.wantTold("after the news task's result and acknowledgement", pathRoot, record.AudienceHolder, 4, false)
			if looks := r.run(ofKind(record.OutboxKindDesignChanges)); len(looks) != 1 {
				t.Fatalf("%d looks at the news follow the task that the reviewer took, want one", len(looks))
			}
			if again := r.held(startOf(pathRoot, claim.RoleReviewer, true)); len(again) != 0 {
				t.Fatalf("that look queued %d starts of news, want none: the reviewer took version 4", len(again))
			}
			r.sweepNews()
			if rows := r.held(ofKind(record.OutboxKindDesignChanges)); len(rows) != 0 {
				t.Fatalf("the sweep queued %d reconciles of the tree's news, want none: the reviewer took version 4 once", len(rows))
			}
		})
	}
}

func (r *newsPathRig) checksEvent(kind intake.DispatchArtifactKind, version int) {
	r.t.Helper()
	r.marks++
	fact := intake.DispatchArtifact{Key: r.root, ArtifactID: pathChecks, Kind: kind, Version: version, Mark: record.EventMark{Seq: r.marks}}
	if kind == intake.DispatchArtifactApproved {
		fact.Actor = dispatch.Actor{Kind: "user", ID: "alice"}
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("checks-%s-%d-%d", kind, version, r.marks), fact, r.engine, r.admission)
}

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

	reviewer, conn, token := r.reviewerBetweenTurns(pathChild)
	ownTurn(r.ctx, t, reviewer, token)
	r.queueNewsTask(pathChild)
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || news.Items[0].To != 4 || len(news.Openings) != 0 {
		t.Fatalf("the news task carries %+v, want spec 4 and no opening", news)
	}

	r.checksEvent(intake.DispatchArtifactVersion, 2)
	r.checksEvent(intake.DispatchArtifactApproved, 2)
	r.run(ofKind(record.OutboxKindRoleMessage))
	r.wantTold("at the opening", pathChild, record.AudienceHolder, 3, true)

	r.checksEvent(intake.DispatchArtifactVersion, 3)
	r.run(ofKind(record.OutboxKindRoleMessage))
	before := len(conn.Prompts())
	endTurn(r.ctx, t, reviewer, token)
	sent := r.delivered(reviewer)
	if prompted := promptsAfter(conn, before); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID || strings.Contains(prompted[0].Message, "opened") {
		t.Fatalf("the reviewer's prompts while the gate is closed = %+v, want the news task, saying nothing of an opening", prompted)
	}
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	if took, _ := r.toldOf(pathChild, record.AudienceHolder).Took(record.DesignStepSpec); took != 4 {
		t.Fatalf("the reviewer took spec %d after the news task's confirmation, want 4", took)
	}

	r.checksEvent(intake.DispatchArtifactApproved, 3)
	r.run(ofKind(record.OutboxKindRoleMessage))
	if published := r.publishedTo(token); len(published) == 0 || !strings.HasPrefix(published[len(published)-1], "The design gate of LEGION-800 opened") {
		t.Fatalf("the reviewer's role messages = %q, want the opened message last", published)
	}

	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		if pair.ArtifactID == pathDoc && pair.To == 5 {
			return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
		}
		return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []documents.ArtifactSectionChange{{Heading: "Checks", Change: documents.ChangeChanged}}}, nil
	}
	mark, before := r.lastRowID(), len(conn.Prompts())
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.run(ofKind(record.OutboxKindDesignChanges))
	r.run(ofKind(record.OutboxKindRoleMessage))
	if addressed := r.seenSince(mark, addressedTo(pathChild, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer after a carried ask-only version = %+v, want none", addressed)
	}
	if prompted := promptsAfter(conn, before); len(prompted) != 0 {
		t.Fatalf("the reviewer's prompts after a carried ask-only version = %+v, want none", prompted)
	}
	r.wantTold("after the carried ask-only version", pathChild, record.AudienceHolder, 5, false)
}

func TestARestartBetweenAReopeningAndTheTurnOfATaskThatCarriedTheEarlierOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	clock := &heldClock{at: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	const wait = 7 * time.Second
	r.sup.deps.Clock, r.sup.deps.Timeouts.RPC = clock, wait
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	ownTurn(r.ctx, t, reviewer, token)
	r.queueNewsTask(pathRoot)
	r.closeAndReopen()
	endTurn(r.ctx, t, reviewer, token)
	r.delivered(reviewer)
	if news := pendingNewsOf(t, reviewer); len(news.Openings) != 1 {
		t.Fatalf("the reviewer's news task carries %+v, want the opening", news)
	}

	r.closeAndReopen()
	r.restartDaemon()
	restored, conn := r.reconnect(pathRoot, claim.RoleReviewer, true)
	r.hello(restored)
	if held := restored.Claim().Pending; held == nil || held.ConfirmedAt.IsZero() {
		t.Fatalf("the booted daemon's reviewer holds %+v, want the task the earlier daemon sent confirmed", held)
	}
	r.wantTold("after the restart's confirmation of the task that carried the earlier opening", pathRoot, record.AudienceHolder, 4, true)

	conn.SetStreaming(false)
	if err := restored.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the turn of %s: %v", token, err)
	}
	if held := restored.Claim().Pending; held == nil || held.ConfirmedAt.IsZero() {
		t.Fatalf("after the turn ended the reviewer holds %+v, want the restart question's confirmation held while it waits for its result", held)
	}
	r.wantTold("while the restart question's confirmation waits for its result", pathRoot, record.AudienceHolder, 4, true)
	if prompted := conn.Prompts(); len(prompted) != 0 {
		t.Fatalf("the booted daemon prompted %+v before the bound passed, want nothing sent while the confirmation waits for its result", prompted)
	}

	due := clock.Now().Add(wait)
	clock.advance(wait)
	if fired := clock.fireAt(due); fired != 1 {
		t.Fatalf("timers fired at the bound of the confirmation in doubt = %d, want one", fired)
	}
	testwait.Returns(t, "the restored reviewer's machine's decisions in flight to end", restored.Wait)

	r.wantTold("after the bound took back the unresulted confirmation", pathRoot, record.AudienceHolder, 3, true)
	told := r.delivered(restored)
	if !told.ConfirmedAt.IsZero() {
		t.Fatalf("the resent task holds %+v, want it unconfirmed until its turn starts", told)
	}
	if prompted := conn.Prompts(); len(prompted) != 1 || prompted[0].DeliveryID != told.ID ||
		strings.Count(prompted[0].Message, carriedOpened) != 1 || !strings.Contains(prompted[0].Message, "version 4, since version 3") {
		t.Fatalf("the booted daemon's prompts = %+v, want one task telling the reopening and version 4", prompted)
	}
	r.startTurn(restored)
	r.wantTold("after the confirmation of the task sent again under its id", pathRoot, record.AudienceHolder, 3, true)

	endTurn(r.ctx, t, restored, token)
	testwait.Returns(t, "the restored reviewer's machine's decisions in flight to end", restored.Wait)
	before := len(conn.Prompts())
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the reopening", len(got))
	}
	next := r.delivered(restored)
	if prompted := promptsAfter(conn, before); len(prompted) != 1 || prompted[0].DeliveryID != next.ID ||
		strings.Count(prompted[0].Message, carriedOpened) != 1 {
		t.Fatalf("the reviewer's prompts after the sweep = %+v, want one task telling the reopening", prompted)
	}
	r.startTurn(restored)
	r.wantTold("after the confirmation of the task that told the reopening", pathRoot, record.AudienceHolder, 4, false)
}
