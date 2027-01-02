package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestADecisionToldInATurnWhoseConfirmationFailedIsToldAgain(t *testing.T) {
	t.Parallel()
	t.Run("readmitted after the window", func(t *testing.T) {
		t.Parallel()
		turn := toldInATurnWhoseConfirmationIsRefused(t)
		r := turn.rig
		turn.repairAfterTheWindow(t)

		r.readmit()
		var task string
		err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			task, _, err = r.engine.ParkedDecisionTask(r.ctx, tx, r.root)
			return err
		})
		if err != nil {
			t.Fatalf("compose the next start's task: %v", err)
		}
		if !strings.Contains(task, turn.ref) {
			t.Fatalf("the root's next start task %q does not name %s; the turn's confirmation write was refused, so nothing recorded "+
				"that the architect was told, and the decision must be told again rather than lost (kept now: %s)",
				task, turn.ref, keptRefs(keptDecisions(t, r.pool, r.records, heldTaskRoot)))
		}
	})

	t.Run("readmitted inside the window", func(t *testing.T) {
		t.Parallel()
		turn := toldInATurnWhoseConfirmationIsRefused(t)
		r := turn.rig

		r.readmit()
		first := r.enqueueStart()
		kept := keptDecisions(t, r.pool, r.records, heldTaskRoot)
		if len(kept) != 1 || kept[0].Ref != turn.ref || kept[0].HeldBy.Delivery != turn.sent {
			t.Fatalf("the root keeps %+v inside the window, want %s held by the unconfirmed task %s", kept, turn.ref, turn.sent)
		}
		if starts := startRequestsOf(t, r.pool, heldTaskRoot); len(starts) != 1 || strings.Contains(starts[0].Task, turn.ref) {
			t.Fatalf("the starts queued inside the window = %+v, want one that does not name %s, which the unconfirmed task holds", starts, turn.ref)
		}

		turn.repairAfterTheWindow(t)
		second := r.enqueueStart()
		starts := startRequestsOf(t, r.pool, heldTaskRoot)
		if len(starts) != 2 || !strings.Contains(starts[1].Task, turn.ref) {
			t.Fatalf("the starts of generation %d = %+v, want the second, composed once the repair retired the unconfirmed task, naming %s "+
				"(kept now: %s)", r.root.Generation, starts, turn.ref, keptRefs(keptDecisions(t, r.pool, r.records, heldTaskRoot)))
		}

		r.runRow(first)
		r.runRow(second)
		prompts := r.conn.Prompts()
		if len(prompts) != 2 || !strings.Contains(prompts[1].Message, turn.ref) {
			t.Fatalf("the architect was prompted %#v, want a second prompt, the generation's second start, naming %s", prompts, turn.ref)
		}
	})
}

type refusedConfirmationTurn struct {
	rig     *heldTaskRig
	clock   *heldClock
	machine *supervise.Machine
	ref     string
	sent    string
}

func toldInATurnWhoseConfirmationIsRefused(t *testing.T) refusedConfirmationTurn {
	t.Helper()
	clock := &heldClock{at: time.Now()}
	r := newHeldTaskRig(t, func(r *heldTaskRig) { r.sup.deps.Clock = clock })
	ref := "dispatch://" + heldTaskRoot + "/ask/ask-told"
	keepDecision(t, r.pool, r.records, heldTaskRoot, ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	r.runRow(r.enqueueStart())
	prompts := r.conn.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, ref) {
		t.Fatalf("the architect was prompted %#v, want the start's task naming %s", prompts, ref)
	}

	for _, statement := range []string{
		`create function refuse_the_tell() returns trigger language plpgsql as $$
			begin raise exception 'the confirmation''s write did not commit'; end $$`,
		`create trigger refuse_the_tell before delete on parked_decisions for each row execute function refuse_the_tell()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("make the confirmation's write fail: %v", err)
		}
	}
	machine, _ := r.sup.Machine(r.token)
	sent := machine.Claim().Pending.ID
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: sent, AgentInvoked: true},
	} {
		_ = machine.Handle(r.ctx, ev)
		testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
	}
	for _, statement := range []string{
		"drop trigger refuse_the_tell on parked_decisions",
		"drop function refuse_the_tell()",
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("let the store take writes again: %v", err)
		}
	}
	return refusedConfirmationTurn{rig: r, clock: clock, machine: machine, ref: ref, sent: sent}
}

func (turn refusedConfirmationTurn) repairAfterTheWindow(t *testing.T) {
	t.Helper()
	r := turn.rig
	turn.clock.advance(r.sup.deps.Timeouts.Probe)
	if err := turn.machine.Handle(r.ctx, aliveObservation(turn.machine)); err != nil {
		t.Fatalf("observe the architect's process after the window: %v", err)
	}
	testwait.Returns(t, "the architect's machine's decisions in flight to end", turn.machine.Wait)
}

func TestASyntheticTurnStartDoesNotTellTheArchitectOfTheRetriedApproval(t *testing.T) {
	t.Parallel()
	r := newApprovalReceiptRig(t, "")
	dedupe := acceptedReceiptPrompt(t, r.first)
	dedupe.AgentFrame(shimwire.AgentStart{})

	retry := r.retry()
	forward, replies := dedupe.DaemonFrame(retry)
	if forward || len(replies) < 2 {
		t.Fatalf("retry of %s forwarded = %t, replies = %#v, want the shim to replay the acknowledged turn", retry.DeliveryID, forward, replies)
	}
	deliver := r.workerFrames()
	for _, reply := range replies[1:] {
		deliver(reply)
	}
	if held := r.pending(); held == nil || held.ID != retry.DeliveryID || held.ConfirmedAt.IsZero() {
		t.Fatalf("the replay left %+v pending, want the retry's phase confirmation", held)
	}

	r.withdraw()
	r.wantCorrections("after the shim replayed the start of an unrelated turn")
}

func TestAnInvokedPromptResultCorrectsTheApprovalInTheOriginalSendAfterItsRetryChanges(t *testing.T) {
	t.Parallel()
	for _, replayed := range []bool{false, true} {
		name := "original result"
		if replayed {
			name = "replayed result"
		}
		t.Run(name, func(t *testing.T) {
			const other = "dispatch://" + heldTaskRoot + "/ask/standing-answer"
			r := newApprovalReceiptRig(t, other)
			dedupe := acceptedReceiptPrompt(t, r.first)
			result := shimwire.PromptResult{ID: r.first.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted}
			if replayed {
				dedupe.AgentFrame(shimwire.AgentStart{})
				dedupe.AgentFrame(shimwire.AgentEnd{})
				dedupe.AgentFrame(result)
			}

			r.withdraw()
			r.wantCorrections("after withdrawal with no evidence of receipt")
			retry := r.retry()
			if strings.Contains(retry.Message, r.ref) || !strings.Contains(retry.Message, other) {
				t.Fatalf("the retry says %q, want %s to stay and the withdrawn %s to be absent", retry.Message, other, r.ref)
			}
			if held := r.storedDelivery(); held == nil || held.ID != retry.DeliveryID || strings.Contains(string(held.Kept), r.ref) {
				t.Fatalf("stored delivery after the retry = %+v, want %s without the withdrawn approval", held, retry.DeliveryID)
			}
			forward, replies := dedupe.DaemonFrame(retry)
			if forward || len(replies) == 0 {
				t.Fatalf("retry of %s forwarded = %t, replies = %#v, want the shim to keep the original prompt", retry.DeliveryID, forward, replies)
			}
			deliver := r.workerFrames()
			if replayed {
				retold, ok := replies[len(replies)-1].(shimwire.PromptResult)
				if !ok || retold.ID != retry.ID || !retold.AgentInvoked {
					t.Fatalf("retry replies = %#v, want the original invoked result replayed under %s", replies, retry.ID)
				}
				for _, reply := range replies[1 : len(replies)-1] {
					deliver(reply)
				}
				result = retold
			} else {
				dedupe.AgentFrame(shimwire.AgentStart{})
				deliver(shimwire.AgentStart{})
				end := shimwire.AgentEnd{TurnEnd: 1}
				dedupe.AgentFrame(end)
				deliver(end)
				dedupe.AgentFrame(result)
			}
			r.wantCorrections("before the invoked result reaches the supervisor")
			deliver(result)
			r.wantCorrections("after the original prompt's invoked result reaches the supervisor", r.asker.Session)
		})
	}
}

func TestKeptPromptSnapshotStoresALargeImmutablePayload(t *testing.T) {
	t.Parallel()
	r := newHeldTaskRig(t)
	machine, found := r.sup.Machine(r.token)
	if !found {
		t.Fatal("the architect is missing")
	}
	original := machine.Claim()
	send := runtime.NewSend("outbox:317")
	at := time.Now()
	ids := rand.New(rand.NewPCG(317, 1))
	var kept record.KeptDecisions
	for range 512 {
		kept.Decisions = append(kept.Decisions, record.DecisionMark{
			Ref:   fmt.Sprintf("dispatch://%s/ask/%016x%016x", r.root.Key, ids.Uint64(), ids.Uint64()),
			Issue: r.root.Key, At: at, Decision: record.DecisionAskAnswered, Actor: "user:alice",
		})
	}
	payload, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	receipts := recordingOwnerTold(r.trees, r.records)
	if err := receipts.SaveKeptPrompt(r.ctx, original, send, payload, true); err != nil {
		t.Fatalf("save %d bytes of kept decisions before sending: %v", len(payload), err)
	}
	other := original
	other.Session = "ses-replacement"
	if err := receipts.SaveKeptPrompt(r.ctx, other, send, []byte(`{}`), false); err != nil {
		t.Fatalf("repeat the same send with a different session and payload: %v", err)
	}
	var rows int
	var intact bool
	if err := r.pool.QueryRow(r.ctx, `select count(*),
		coalesce(bool_and(kept = $4::jsonb and session = $5 and first_send), false) from kept_prompt_sends
		where claim_token = $1 and generation = $2 and send_id = $3`,
		original.Token, original.Generation, send.ID, string(payload), original.Session).Scan(&rows, &intact); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || !intact {
		t.Fatalf("the repeated save left %d rows with original payload and reader intact = %t", rows, intact)
	}

	if err := receipts.ReadKeptPrompt(r.ctx, other, original.Generation, send, true, at); err != nil {
		t.Fatalf("record the late receipt for the original session: %v", err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		key := fmt.Sprintf("kept-start:%s:%s:%s", original.Token, send.Delivery, original.Session)
		session, err := record.KeptToldSession(ctx, tx, key)
		if err == nil && session != original.Session {
			t.Errorf("the late receipt records %q, want %q", session, original.Session)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := receipts.SaveKeptPrompt(r.ctx, other, send, []byte(`{}`), false); err != nil {
		t.Fatalf("repeat the save after the receipt: %v", err)
	}
	var pending int
	if err := r.pool.QueryRow(r.ctx, `select count(*), count(kept) from kept_prompt_sends
		where claim_token = $1 and generation = $2 and send_id = $3`,
		original.Token, original.Generation, send.ID).Scan(&rows, &pending); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || pending != 0 {
		t.Fatalf("repeating a received send left %d rows with %d payloads, want one send identity with the payload released", rows, pending)
	}
}

type approvalReceiptRig struct {
	*heldTaskRig
	machine         *supervise.Machine
	asker           supervise.Claim
	first           shimwire.Prompt
	ref             string
	given, restored record.EventMark
}

func newApprovalReceiptRig(t *testing.T, other string) *approvalReceiptRig {
	t.Helper()
	r := newHeldTaskRig(t, func(r *heldTaskRig) {
		r.sup.deps.Store = recordingOwnerTold(r.trees, r.records)
	})
	given, restored := carryApprovalToRestoredVersion(t, r.pool, r.records, r.root.Key, r.engine)
	ref := "dispatch://" + r.root.Key + "/spec"
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: r.root.Key, Ref: ref,
			Decision: record.DecisionDesignApproved, Actor: "user:alice", Artifact: carriedApprovalDocument, Version: 3,
			At: restored.At, Seq: restored.Seq})
	}); err != nil {
		t.Fatal(err)
	}
	if other != "" {
		keepDecision(t, r.pool, r.records, r.root.Key, other, restored.At)
	}

	r.conn.FailPrompt(runtime.ErrPromptWritten)
	r.runRow(r.enqueueStart())
	prompts := r.conn.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, ref) ||
		(other != "" && !strings.Contains(prompts[0].Message, other)) {
		t.Fatalf("prompts = %+v, want one start naming %s and any standing decision %q", prompts, ref, other)
	}
	first := prompts[0]
	machine, found := r.sup.Machine(r.token)
	if !found {
		t.Fatal("the architect is missing")
	}
	asker := machine.Claim()
	if p := asker.Pending; asker.Session == "" || p == nil || p.ID != first.DeliveryID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the written prompt with a lost answer left session %q with pending %+v, want %s unconfirmed", asker.Session, p, first.DeliveryID)
	}
	return &approvalReceiptRig{heldTaskRig: r, machine: machine, asker: asker, ref: ref, given: given, restored: restored,
		first: shimwire.Prompt{ID: first.SendID, DeliveryID: first.DeliveryID, Message: first.Message}}
}

func acceptedReceiptPrompt(t *testing.T, prompt shimwire.Prompt) *shimwire.Dedupe {
	t.Helper()
	dedupe := new(shimwire.Dedupe)
	if forward, replies := dedupe.DaemonFrame(prompt); !forward || len(replies) != 0 {
		t.Fatalf("first prompt forwarded = %t, replies = %#v, want delivery to the agent", forward, replies)
	}
	dedupe.AgentFrame(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	return dedupe
}

func (r *approvalReceiptRig) retry() shimwire.Prompt {
	r.t.Helper()
	r.conn.FailPrompt(nil)
	r.apply(supervise.StreamHello{Claim: r.token, Generation: r.asker.Generation})
	prompts := r.conn.Prompts()
	if len(prompts) != 2 || prompts[1].DeliveryID != r.first.DeliveryID || prompts[1].SendID == r.first.ID {
		r.t.Fatalf("prompts = %+v, want a retry of %s with a new send ID", prompts, r.first.DeliveryID)
	}
	retry := prompts[1]
	return shimwire.Prompt{ID: retry.SendID, DeliveryID: retry.DeliveryID, Message: retry.Message}
}

func (r *approvalReceiptRig) workerFrames() func(shimwire.Frame) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	r.t.Cleanup(cancel)
	listener, err := stream.Listen(ctx, "unix://"+testtmp.Socket(r.t, "receipt.sock"), func(boot string) (claim.Token, uint64, bool, bool, error) {
		return r.token, r.asker.Generation, false, boot == "approval-receipt", nil
	}, stream.Options{RPCTimeout: time.Second, Log: quietLogger()})
	if err != nil {
		r.t.Fatal(err)
	}
	sh := dialShim(r.t, listener.Addr(), "approval-receipt")
	if hello := testwait.Receive(r.t, "the worker stream hello", listener.Events()); hello == nil {
		r.t.Fatal("the worker stream closed before hello")
	}
	return func(frame shimwire.Frame) {
		r.t.Helper()
		sh.send(frame)
		fromWire := testwait.Receive(r.t, frame.FrameType()+" to reach the supervisor", listener.Events())
		ev, err := superviseEvent(fromWire)
		if err != nil {
			r.t.Fatal(err)
		}
		r.apply(ev)
	}
}

func (r *approvalReceiptRig) apply(ev supervise.Event) {
	r.t.Helper()
	if err := r.machine.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for the architect: %v", ev, err)
	}
	testwait.Returns(r.t, "the architect to finish persisting the task event", r.machine.Wait)
}

func (r *approvalReceiptRig) withdraw() {
	r.t.Helper()
	takeBackCarriedApproval(r.t, r.pool, r.records, r.root.Key, r.engine, r.given, r.restored)
}

func (r *approvalReceiptRig) wantCorrections(when string, want ...string) {
	r.t.Helper()
	var got []string
	if err := r.pool.QueryRow(r.ctx, `select coalesce(array_agg(payload->>'session'), '{}'::text[])
		from outbox where issue = $1 and kind = $2 and payload->>'body' like '%no longer stands%'`,
		r.root.Key, record.OutboxKindRoleMessage).Scan(&got); err != nil {
		r.t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("correction recipients %s = %v, want %v", when, got, want)
	}
}
