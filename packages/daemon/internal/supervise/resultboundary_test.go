package supervise

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARanOnlySuccessSupersedesAnOlderTakebackWithoutProvingAProviderReset(t *testing.T) {
	h, s, first, second := ownershipWorkingResults(t)
	c := h.store.load(h.token)
	c.Pending.ConfirmedAt = h.clock.Now()
	if _, err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
		t.Fatal(err)
	}
	h.m.mu.Lock()
	h.m.claim.Pending.ConfirmedAt = c.Pending.ConfirmedAt
	h.m.publish()
	h.m.unlock()
	first.Error, first.HTTPStatus = "overloaded", 529
	takebacks := 0
	s.delivery = func(d Delivery) error {
		if d.ConfirmedAt.IsZero() {
			takebacks++
			return checkRefusal()
		}
		return nil
	}
	if err := h.handle(first); err == nil || takebacks != 1 || s.reads != 1 {
		t.Fatalf("setup: A's takeback was not refused: takebacks=%d reads=%d err=%v", takebacks, s.reads, err)
	}
	s.delivery = nil
	h.advance(testProbe)
	h.must(second)
	c = h.store.load(h.token)
	if c.Pending == nil || !c.Pending.ConfirmedAt.Equal(epoch) || !c.Pending.Ran || c.ProviderErrorRun != 0 {
		t.Fatalf("setup: B did not store only Ran over the existing confirmation: %+v", c)
	}
	h.store.fail("PutClaim", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: told mark did not leave unread recovery: %v", err)
	}
	h.store.fail("PutClaim", nil)
	h.must(first)
	s.read = nil
	h.advance(2 * testProbe)
	c = h.store.load(h.token)
	if c.Pending == nil || !c.Pending.ConfirmedAt.Equal(epoch) || !c.Pending.Ran || c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("Ran-only success lost its authority or proved a provider reset: %+v", c)
	}
	if _, armed := h.m.timers[TimerPromptRetry]; armed {
		t.Fatal("the historical provider result armed a retry over B's successful turn")
	}
}

func TestAnOlderResultPreservesALaterAcknowledgedTurnsOutstandingResult(t *testing.T) {
	h, s, first := resultRecoveryHarness(t)
	first.SendID = h.prompts()[0].SendID
	first.AgentInvoked, first.Error, first.HTTPStatus = true, "overloaded", 529
	h.must(first)
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	h.advance(0)
	if h.m.rereadOwed != "" || !h.m.hasPromptResults() {
		t.Fatalf("setup: no rebuilt retained result: unread=%q retained=%t", h.m.rereadOwed, h.m.hasPromptResults())
	}
	latest := h.prompts()[2]
	if err := h.handle(PromptAcked{Claim: h.token, Generation: h.generation(), DeliveryID: latest.DeliveryID, SendID: latest.SendID}); err != nil && !errors.Is(err, errWritesWait) {
		t.Fatal(err)
	}
	if err := h.handleQuiet(StreamTurnStart{Claim: h.token, DeliveryID: latest.DeliveryID}); err != nil && !errors.Is(err, errWritesWait) {
		t.Fatal(err)
	}
	if len(h.outstanding()) != 1 || h.pending().ConfirmedAt.IsZero() {
		t.Fatal("setup: B's late acknowledgement and labelled start did not establish a result obligation")
	}
	s.full = nil
	h.advance(testProbe)
	if len(h.outstanding()) != 1 || h.pending().ConfirmedAt.IsZero() {
		t.Fatal("A's historical accounting removed B's outstanding result or confirmation")
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if c := h.store.load(h.token); c.Pending == nil {
		t.Fatal("B's task retired at its end before B's result arrived")
	}
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: latest.DeliveryID, SendID: latest.SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
	if c := h.store.load(h.token); c.Pending != nil {
		t.Fatalf("B's result did not release its ended task: %+v", c.Pending)
	}
}

func TestAnOlderNoTurnResultKeepsItsOriginalBranchAndNewerConfirmation(t *testing.T) {
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
	first := h.prompts()[0]
	h.advance(testRPC)
	h.observe(runtime.Alive)
	latest := h.prompts()[1]
	h.openUpdate(testRound, testReasons)
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	r := StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID,
		Outcome: runtime.OutcomeNoTurnRun, Error: agentRefusal}
	h.conn.SetStreaming(false)
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	if err := h.handle(r); err == nil || s.reads != 1 {
		t.Fatalf("setup: A's no-turn takeback was not refused: reads=%d err=%v", s.reads, err)
	}
	s.full = nil
	h.advance(testProbe)
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: latest.DeliveryID})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: latest.DeliveryID, SendID: latest.SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
	at := h.pending().ConfirmedAt
	h.store.fail("PutClaim", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: told mark did not leave unread recovery: %v", err)
	}
	h.store.fail("PutClaim", nil)
	h.must(r)
	s.read = nil
	h.advance(2 * testProbe)
	c := h.store.load(h.token)
	if c.Pending == nil || !c.Pending.ConfirmedAt.Equal(at) || !c.Pending.Ran || c.Pending.AnsweredFailures != 1 {
		t.Fatalf("A changed branch or took back B's confirmed result: %+v", c.Pending)
	}
	if h.m.busyTurn || h.m.answeredBusy != "" {
		t.Fatal("the historical failed answer created a busy-turn continuation")
	}
}

func TestAWaitedOutAnsweredCheckpointStillOwesItsRefusedTakeback(t *testing.T) {
	waitedOutAnsweredTakeback(t, false)
}

func TestAnOrdinaryDuplicateKeepsAWaitedOutAnswersUnfinishedTakeback(t *testing.T) {
	waitedOutAnsweredTakeback(t, true)
}

func waitedOutAnsweredTakeback(t *testing.T, duplicate bool) {
	t.Helper()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
	sent := h.prompts()[0]
	h.advance(testRPC)
	h.must(StreamTurnStart{Claim: h.token})
	if !h.m.waitedOutOf(sent.DeliveryID) || h.pending().ConfirmedAt.IsZero() {
		t.Fatal("setup: the late turn did not confirm the waited-out prompt")
	}
	h.openUpdate(testRound, testReasons)
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	r := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		Outcome: runtime.OutcomeAgentBusy, Error: busyWords}
	s.delivery = func(Delivery) error { return checkRefusal() }
	if err := h.handle(r); err == nil || s.reads != 1 {
		t.Fatalf("setup: the takeback after the answer was not refused: reads=%d err=%v", s.reads, err)
	}
	c := h.store.load(h.token)
	if c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || !slices.ContainsFunc(c.Pending.IssuedSends, func(send IssuedSend) bool {
		return send.Request == sent.SendID && send.Answered
	}) {
		t.Fatalf("setup: the keyed answer did not commit ahead of its refused takeback: %+v", c.Pending)
	}
	s.delivery = nil
	h.advance(testProbe)
	if duplicate {
		h.must(r)
	}
	h.store.fail("PutClaim", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: told mark did not leave unread recovery: %v", err)
	}
	h.store.fail("PutClaim", nil)
	h.must(r)
	s.read = nil
	h.advance(2 * testProbe)
	c = h.store.load(h.token)
	if c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran || c.Pending.AnsweredFailures != 0 {
		t.Fatalf("the stored answer skipped its owed takeback: %+v", c.Pending)
	}
}

func TestANonResultTakebackMustBeInterruptedBeforeStopAfterCooldown(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State = StateWorking
	if _, err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	latest := h.prompts()[2]
	r.SendID, r.AgentInvoked, r.Error, r.Status = h.prompts()[0].SendID, true, "", shimwire.PromptStatusCompleted
	h.must(r)
	h.advance(0)
	if c := h.store.load(h.token); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || !h.m.hasPromptResults() {
		t.Fatalf("setup: the clean confirmation is not stored with retained continuation: %+v", c)
	}
	if err := h.handleQuiet(StreamLateRefusal{Claim: h.token, DeliveryID: latest.DeliveryID, SendID: latest.SendID,
		Outcome: runtime.OutcomeAgentBusy, Error: busyWords}); err != nil && !errors.Is(err, errWritesWait) {
		t.Fatal(err)
	}
	if !h.pending().ConfirmedAt.IsZero() || h.store.load(h.token).Pending.ConfirmedAt.IsZero() || h.m.owedWrite == nil {
		t.Fatal("setup: the non-result takeback is not speculative over stored confirmation")
	}
	h.clock.setNow(h.m.writesWaitUntil.Add(time.Nanosecond))
	stops, attempts := len(h.calls("Stop")), 0
	s.full = func(Claim, Delivery) error { attempts++; return checkRefusal() }
	s.delivery = func(Delivery) error { attempts++; return checkRefusal() }
	if err := h.handle(RequestEnd{Claim: h.token, CutsTurn: true, ProjectRelease: true}); err == nil {
		t.Fatal("the refused interruption answered success")
	}
	if attempts == 0 || len(h.calls("Stop")) != stops {
		t.Fatalf("Stop preceded the required interruption after cooldown: attempts=%d stops=%d->%d", attempts, stops, len(h.calls("Stop")))
	}
}

func TestATurnEndIsCapturedBeforePreflightCanCreateALaterBusyTurn(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
	h.must(r)
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	h.advance(0)
	h.clock.setNow(h.m.writesWaitUntil.Add(time.Second))
	checkpoints := 0
	s.full = func(Claim, Delivery) error {
		checkpoints++
		h.clock.setNow(h.clock.Now().Add(time.Second))
		return nil
	}
	s.putClaim = func(c Claim) error {
		if c.State == StateWorking {
			return checkRefusal()
		}
		return nil
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil && !errors.Is(err, errWritesWait) && writeFailureOf(err) != WriteRefused {
		t.Fatal(err)
	}
	if checkpoints == 0 {
		t.Fatal("setup: the end did not meet a preflight result checkpoint")
	}
	s.full, s.putClaim = nil, nil
	h.advance(2 * testProbe)
	if c := h.store.load(h.token); c.State == StateWorking || len(h.prompts()) != 4 {
		t.Fatalf("preflight lost the end and manufactured an unfinished busy turn: state=%s prompts=%d", c.State, len(h.prompts()))
	}
}

func TestUnreadTurnEndLoggingCountsOnlyUnmatchedEnds(t *testing.T) {
	for _, matched := range []bool{false, true} {
		t.Run(fmt.Sprintf("matched=%t", matched), func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			if matched {
				r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
				h.must(r)
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.advance(0)
			lines := h.records.of(RereadLine)
			if len(lines) != 1 {
				t.Fatalf("reread lines=%d, want 1", len(lines))
			}
			want := "1"
			if matched {
				want = "0"
			}
			if dropped, ok := lines[0].attr("dropped"); !ok || dropped.String() != want {
				t.Fatalf("unread end dropped=%v (%t), want %s", dropped, ok, want)
			}
		})
	}
}

func TestADeletedDeliveryClaimOnlyLostReplyIsNotCountedAgain(t *testing.T) {
	deletedDeliveryLostReply(t, false)
}

func TestADeletedDeliveryKeepsItsInitialCombinedLostReplyAccounting(t *testing.T) {
	deletedDeliveryLostReply(t, true)
}

func deletedDeliveryLostReply(t *testing.T, initialLost bool) {
	t.Helper()
	h, s, r := resultRecoveryHarness(t)
	id := updateTaskID(testRound)
	h.m.mu.Lock()
	h.m.claim.Pending.ID = id
	for i := range h.m.issued {
		h.m.issued[i].delivery = id
	}
	h.m.publish()
	d := h.m.forStore(*h.m.claim.Pending)
	h.m.unlock()
	if err := h.store.PutDelivery(h.ctx, h.token, d); err != nil {
		t.Fatal(err)
	}
	r.DeliveryID, r.AgentInvoked, r.Error, r.HTTPStatus = id, true, "overloaded", 529
	initialCommitted := false
	s.full = func(c Claim, d Delivery) error {
		if !initialLost {
			return checkRefusal()
		}
		if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
			t.Fatal(err)
		}
		initialCommitted = true
		return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom)
	}
	h.must(r)
	h.advance(0)
	if initialLost && (!initialCommitted || h.store.load(h.token).ProviderErrorRun != 1) {
		t.Fatal("setup: the initial combined accounting did not commit with a lost reply")
	}
	s.full = nil
	h.store.fail("RetireDelivery", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(RequestEnd{Claim: h.token, ProjectRelease: true}); err == nil {
		t.Fatal("setup: the operator's retirement was not refused")
	}
	h.store.fail("RetireDelivery", nil)
	c := h.store.load(h.token)
	c.State, c.Locator = StateQueued, nil
	h.store.leaveWorkflow(c.Issue)
	if _, err := h.store.RetireDelivery(h.ctx, StoredClaim(c), id); err != nil {
		t.Fatal(err)
	}
	s.read = nil
	committed, refusals := false, 0
	s.putClaim = func(c Claim) error {
		if committed {
			refusals++
			return checkRefusal()
		}
		if c.ProviderErrorRun != 1 {
			t.Fatalf("first claim-only checkpoint run=%d, want 1", c.ProviderErrorRun)
		}
		if _, err := s.memStore.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		committed = true
		return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom)
	}
	h.advance(testProbe)
	h.advance(testProbe)
	if !committed || refusals == 0 {
		t.Fatalf("setup: claim-only lost reply/refusal not exercised: committed=%t refusals=%d", committed, refusals)
	}
	s.putClaim = nil
	h.advance(2 * testProbe)
	c = h.store.load(h.token)
	if c.ProviderErrorRun != 1 || c.Pending != nil || !c.Over || len(h.prompts()) != 3 {
		t.Fatalf("deleted-delivery replay repeated accounting or recreated work: %+v", c)
	}
}

func TestAnOverwrittenCombinedIncrementIsRecheckpointedWithoutRecounting(t *testing.T) {
	h, s, first, _ := ownershipWorkingResults(t)
	first.Error, first.HTTPStatus = "overloaded", 529
	committed := false
	s.full = func(c Claim, d Delivery) error {
		if !committed && c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 {
			if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
				t.Fatal(err)
			}
			committed = true
		}
		return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom)
	}
	if err := h.handle(first); err == nil || !committed {
		t.Fatalf("setup: the combined provider increment did not lose its committed reply: committed=%t err=%v", committed, err)
	}
	h.m.mu.Lock()
	d := *h.m.claim.Pending
	d.AnsweredFailures++
	err := h.m.putDelivery(h.ctx, d)
	h.m.unlock()
	if err != nil {
		t.Fatal(err)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: the repair did not leave unread recovery: %v", err)
	}
	h.must(first)
	s.full, s.read = nil, nil
	h.advance(2 * testProbe)
	c := h.store.load(h.token)
	if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("overwritten combined uncertainty was replayed as a new increment: %+v", c)
	}
}

func TestAnOlderResultCannotAdoptANewerAcknowledgementAtAdmission(t *testing.T) {
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprintf("ack-before-admission=%t", before), func(t *testing.T) {
			h := readyHarness(t)
			h.openUpdate(testRound, testReasons)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			sent := h.wantPrompts(2)
			gate := newGatedConn()
			h.conns.Register(h.token, gate)
			t.Cleanup(func() { gate.release <- struct{}{} })
			if err := h.m.Handle(h.ctx, h.sweepEvent()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "B's in-flight send", gate.entered)
			s := &resultCheckpointStore{memStore: h.store}
			h.m.deps.Store = s
			h.store.fail("PutClaim", checkRefusal())
			if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
				t.Fatalf("setup: the told mark did not leave unread recovery: %v", err)
			}
			h.store.fail("PutClaim", nil)
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent[1].DeliveryID,
				SendID: sent[1].SendID, Outcome: runtime.OutcomeAgentBusy, Error: busyWords}); err != nil {
				t.Fatal(err)
			}
			h.clock.Advance(0)
			if h.m.rereadOwed != "" || !h.m.hasPromptResults() {
				t.Fatal("setup: the first reread did not leave its checkpointed continuation")
			}
			ack := func() {
				t.Helper()
				gate.release <- struct{}{}
				h.settle(h.m)
				if len(h.outstanding()) != 1 {
					t.Fatal("setup: B's acknowledgement did not establish its outstanding result")
				}
			}
			if before {
				ack()
			}
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent[0].DeliveryID, SendID: sent[0].SendID,
				AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}); err != nil {
				t.Fatal(err)
			}
			if !before {
				ack()
			}
			s.full = nil
			h.clock.setNow(h.m.writesWaitUntil)
			window, armed := h.m.timers[TimerWindowEnd]
			if !armed {
				t.Fatal("setup: retained recovery armed no continuation timer")
			}
			if err := h.handle(Timer{Claim: h.token, Kind: TimerWindowEnd, Generation: h.generation(), Seq: window.seq}); err != nil {
				t.Fatal(err)
			}
			if len(h.outstanding()) != 1 {
				t.Fatal("A's first admission adopted B's acknowledgement and removed B's result obligation")
			}
			if _, armed := h.m.timers[TimerTurn]; !armed {
				t.Fatal("A's historical result disarmed B's turn timer")
			}
			if _, armed := h.m.timers[TimerPromptRetry]; armed {
				t.Fatal("A's historical result armed its own retry over B")
			}
			c := h.store.load(h.token)
			if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("A's historical accounting was lost: %+v", c)
			}
		})
	}
}

func TestATakebackBeforeResultAdmissionMustCommitBeforeStop(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State, c.Pending.ConfirmedAt, c.Pending.Ran = StateWorking, h.clock.Now(), false
	if _, err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
		t.Fatal(err)
	}
	r.SendID, r.AgentInvoked, r.Error, r.HTTPStatus = h.prompts()[0].SendID, true, "overloaded", 529
	latest := h.prompts()[2]
	h.m.mu.Lock()
	refusedDone := waitForResultMutex(t, h, PromptRefused{Claim: h.token, Generation: c.Generation,
		DeliveryID: latest.DeliveryID, SendID: latest.SendID, Err: busyRefusal()})
	done := waitForResultMutex(t, h, r)
	h.m.reread(h.ctx, "PutClaim")
	h.m.unlock()
	if err := testwait.Receive(t, "the refusal ahead of result admission", refusedDone); err != nil && !errors.Is(err, errWritesWait) {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the result admitted after speculative takeback", done); err != nil {
		t.Fatal(err)
	}
	if !h.pending().ConfirmedAt.IsZero() || h.store.load(h.token).Pending.ConfirmedAt.IsZero() || h.m.owedWrite == nil {
		t.Fatal("setup: the pre-origin refusal did not leave a speculative takeback")
	}
	h.clock.setNow(h.m.writesWaitUntil.Add(time.Nanosecond))
	stops, attempts := len(h.calls("Stop")), 0
	s.full = func(Claim, Delivery) error { attempts++; return checkRefusal() }
	s.delivery = func(Delivery) error { attempts++; return checkRefusal() }
	if err := h.handle(RequestEnd{Claim: h.token, CutsTurn: true, ProjectRelease: true}); err == nil {
		t.Fatal("the refused interruption answered success")
	}
	if attempts == 0 || len(h.calls("Stop")) != stops {
		t.Fatalf("Stop preceded the pre-origin takeback's durable interruption: attempts=%d stops=%d->%d", attempts, stops, len(h.calls("Stop")))
	}
}
