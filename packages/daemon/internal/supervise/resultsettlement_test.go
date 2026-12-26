package supervise

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type resultCheckpointStore struct {
	*memStore
	full        func(Claim, Delivery) error
	read        func() (bool, error)
	putClaim    func(Claim) error
	delivery    func(Delivery) error
	reads       int
	checkpoints int
}

func (s *resultCheckpointStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	s.checkpoints++
	if s.full != nil {
		if err := s.full(c, d); err != nil {
			return err
		}
	}
	return s.memStore.PutClaimAndDelivery(ctx, c, d)
}

func (s *resultCheckpointStore) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	if s.delivery != nil {
		if err := s.delivery(d); err != nil {
			return err
		}
	}
	return s.memStore.PutDelivery(ctx, token, d)
}

func (s *resultCheckpointStore) PutClaim(ctx context.Context, c Claim) error {
	if s.putClaim != nil {
		if err := s.putClaim(c); err != nil {
			return err
		}
	}
	return s.memStore.PutClaim(ctx, c)
}

func (s *resultCheckpointStore) ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error) {
	s.reads++
	if s.read != nil {
		found, err := s.read()
		if !found || err != nil {
			return Claim{}, found, err
		}
	}
	return s.memStore.ReadClaim(ctx, token)
}

func resultRecoveryHarness(t *testing.T) (*harness, *resultCheckpointStore, StreamPromptResult) {
	t.Helper()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	sent := h.wantPrompts(3)[2]
	h.wantBudgets(Budgets{PromptFailures: 2})
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	h.openUpdate(testRound, testReasons)
	h.store.fail("PutClaim", checkRefusal())
	if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil {
		t.Fatalf("the told mark was not refused: told=%t err=%v", told, err)
	}
	h.store.fail("PutClaim", nil)
	if h.m.rereadOwed == "" || s.reads != 0 {
		t.Fatalf("the told mark owes %q after %d synchronous reads", h.m.rereadOwed, s.reads)
	}
	return h, s, StreamPromptResult{Claim: testToken, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		Error: agentRefusal, Outcome: runtime.OutcomeNoTurnRun}
}

func wantResultCheckpoint(t *testing.T, h *harness, r StreamPromptResult, invoked bool) {
	t.Helper()
	c := h.store.load(h.token)
	if c.Pending == nil {
		t.Fatal("the accounting checkpoint lost the pending task")
	}
	i := slices.IndexFunc(c.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == r.SendID })
	if i < 0 || !c.Pending.IssuedSends[i].ResultApplied {
		t.Fatalf("the checkpoint holds sends %+v, want %s marked applied", c.Pending.IssuedSends, r.SendID)
	}
	if invoked {
		if c.Budgets.PromptFailures != 0 || c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
			t.Fatalf("provider checkpoint silent=%d run=%d retries=%d, want 0/1/1", c.Budgets.PromptFailures, c.ProviderErrorRun, c.Pending.ProviderErrorRetries)
		}
	} else if c.Budgets.PromptFailures != 0 || c.Pending.AnsweredFailures != 1 {
		t.Fatalf("no-turn checkpoint silent=%d answered=%d, want 0/1", c.Budgets.PromptFailures, c.Pending.AnsweredFailures)
	}
}

func TestTerminalResultBeforeDeferredRereadPreservesTheNextSilentBudget(t *testing.T) {
	for _, invoked := range []bool{false, true} {
		for _, before := range []bool{true, false} {
			t.Run(fmt.Sprintf("invoked=%t/before-first-read=%t", invoked, before), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				if invoked {
					r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
				}
				if !before {
					h.advance(0)
					h.advance(testProbe)
					if invoked {
						h.observe(runtime.Alive)
						r.SendID = h.wantPrompts(4)[3].SendID
						h.must(StreamTurnStart{Claim: h.token, DeliveryID: r.DeliveryID})
					}
				}
				if invoked && !before {
					h.mustQuiet(StreamTurnEnd{Claim: h.token})
				}
				h.must(r)
				h.advance(0)
				if s.reads != 1 || h.m.rereadOwed != "" {
					t.Fatalf("successful deferred reads=%d, owed=%q", s.reads, h.m.rereadOwed)
				}
				if before {
					wantResultCheckpoint(t, h, r, invoked)
				} else if c := h.store.load(h.token); c.Budgets.PromptFailures != 0 ||
					(!invoked && c.Pending.AnsweredFailures != 1) || (invoked && c.Pending.ProviderErrorRetries != 1) {
					t.Fatalf("ordinary post-recovery result lost its accounting: %+v / %+v", c.Budgets, c.Pending)
				}
				if before {
					h.advance(testProbe)
					if invoked {
						h.advance(promptRetryFirst)
					}
				}
				if invoked && !before {
					h.advance(promptRetryFirst)
				}
				h.observe(runtime.Alive)
				prompts := h.prompts()
				if len(prompts) < 4 || prompts[len(prompts)-1].SendID == r.SendID {
					t.Fatalf("no distinct next send after %s: %+v", r.SendID, prompts)
				}
				h.advance(testRPC)
				if c := h.claim(); c.Budgets.PromptFailures != 1 || c.Budgets.PromptRetires != 0 || c.State == StateFailed {
					t.Fatalf("one genuine later silence left %+v in %s, want one failure and no retirement", c.Budgets, c.State)
				}
			})
		}
	}
}

func TestTerminalResultsSurviveRepeatedFailedAndMissingDeferredReads(t *testing.T) {
	for _, invoked := range []bool{false, true} {
		for _, missing := range []bool{false, true} {
			t.Run(fmt.Sprintf("invoked=%t/missing=%t", invoked, missing), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				r.AgentInvoked = invoked
				if invoked {
					r.Error, r.HTTPStatus = "overloaded", 529
				}
				s.read = func() (bool, error) {
					if missing {
						return false, nil
					}
					return false, errBoom
				}
				h.must(r)
				h.must(r)
				h.advance(0)
				h.advance(2 * testProbe)
				if s.reads != 3 || s.checkpoints != 0 {
					t.Fatalf("failed reads=%d checkpoints=%d, want 3/0", s.reads, s.checkpoints)
				}
				s.read = nil
				h.advance(testProbe)
				wantResultCheckpoint(t, h, r, invoked)
				h.advance(testProbe)
				h.must(r)
				wantResultCheckpoint(t, h, r, invoked)
			})
		}
	}
}

func TestTerminalCheckpointOwedAndLostReplyRetryWithoutRemutation(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost-commit-reply=%t", committed), func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
			attempts := 0
			s.full = func(c Claim, d Delivery) error {
				attempts++
				if attempts == 1 {
					if committed {
						if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
							t.Fatal(err)
						}
					}
					return errBoom
				}
				return nil
			}
			h.must(r)
			h.advance(0)
			if h.claim().ProviderErrorRun != 1 || h.pending().ProviderErrorRetries != 1 {
				t.Fatal("an owed checkpoint did not retain its applied accounting")
			}
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, true)
			if _, armed := h.m.timers[TimerPromptRetry]; !armed {
				t.Fatal("checkpoint repair did not autonomously arm the provider retry")
			}
			h.advance(promptRetryFirst)
			if prompts := h.prompts(); len(prompts) != 4 || prompts[3].SendID == r.SendID {
				t.Fatalf("autonomous retry sent %+v, want a distinct fourth send", prompts)
			}
		})
	}
}

func TestTerminalProviderDuplicateIgnoresAnsweredAndKeepsRetryDeadline(t *testing.T) {
	for _, answered := range []bool{false, true} {
		t.Run(fmt.Sprintf("already-answered=%t", answered), func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
			if answered {
				i := h.m.issuedAt(r.DeliveryID, r.SendID)
				h.m.issued[i].Answered = true
				d := h.store.load(h.token)
				for i := range d.Pending.IssuedSends {
					d.Pending.IssuedSends[i].Answered = true
				}
				if err := h.store.PutDelivery(h.ctx, h.token, *d.Pending); err != nil {
					t.Fatal(err)
				}
			}
			h.must(r)
			h.must(r)
			h.advance(0)
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, true)
			due := h.m.timers[TimerPromptRetry].due
			h.must(r)
			if got := h.m.timers[TimerPromptRetry].due; !got.Equal(due) {
				t.Fatalf("duplicate moved retry from %s to %s", due, got)
			}
			wantResultCheckpoint(t, h, r, true)
		})
	}
}

func TestTerminalReceiptFencesItsOriginalPublishedIdentity(t *testing.T) {
	for _, change := range []string{"generation", "incarnation", "session", "delivery", "task-generation", "send"} {
		t.Run(change, func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			if change == "send" {
				r.SendID = "not-issued"
			}
			h.must(r)
			c := h.store.load(h.token)
			switch change {
			case "generation":
				c.Generation++
			case "incarnation":
				c.Locator.Incarnation += "-next"
			case "session":
				c.Session = "ses_other"
			case "delivery":
				c.Pending.ID = "other-task"
			case "task-generation":
				c.Pending.Generation++
			}
			if err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
				t.Fatal(err)
			}
			h.advance(0)
			h.advance(testProbe)
			if got := h.store.load(h.token); got.Budgets.PromptFailures != 2 || got.Pending.AnsweredFailures != 0 {
				t.Fatalf("stale receipt changed accounting: %+v pending=%+v", got.Budgets, got.Pending)
			}
		})
	}
}

func TestTerminalReceiptKeepsTheIdentityPublishedBeforeItsMutexWait(t *testing.T) {
	for _, change := range []string{"generation", "incarnation", "session"} {
		t.Run(change, func(t *testing.T) {
			h, _, result := resultRecoveryHarness(t)
			result.SendID = ""
			result.AgentInvoked, result.Error, result.HTTPStatus = true, "overloaded", 529
			h.m.mu.Lock()
			locked := true
			defer func() {
				if locked {
					h.m.mu.Unlock()
				}
			}()
			done := waitForResultMutex(t, h, result)
			switch change {
			case "generation":
				h.m.claim.Generation++
			case "incarnation":
				locator := *h.m.claim.Locator
				locator.Incarnation += "-next"
				h.m.claim.Locator = &locator
			case "session":
				h.m.claim.Session = "ses_next"
			}
			if err := h.store.PutClaimAndDelivery(h.ctx, h.m.stored(), h.m.forStore(*h.m.claim.Pending)); err != nil {
				t.Fatal(err)
			}
			h.m.publish()
			h.m.mu.Unlock()
			locked = false
			if err := testwait.Receive(t, "the result handler to release its decision", done); err != nil {
				t.Fatal(err)
			}
			h.advance(0)
			h.advance(testProbe)
			if c := h.store.load(h.token); c.ProviderErrorRun != 0 || c.Pending.ProviderErrorRetries != 0 {
				t.Fatalf("the old result was rebound after %s changed: run=%d retries=%d", change, c.ProviderErrorRun, c.Pending.ProviderErrorRetries)
			}
		})
	}
}

func TestTerminalCheckpointSurvivesARefusedCleanContinuation(t *testing.T) {
	h, _, r := resultRecoveryHarness(t)
	r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
	h.must(r)
	h.advance(0)
	h.store.fail("RetireDelivery", checkRefusal())
	h.advance(testProbe)
	if len(h.logs.lines(RefusedWriteLine)) < 2 {
		t.Fatal("the retirement continuation was not refused")
	}
	if d := h.store.load(h.token).Pending; d == nil || !d.Ran ||
		!slices.ContainsFunc(d.IssuedSends, func(s IssuedSend) bool { return s.Request == r.SendID && s.ResultApplied }) {
		t.Fatalf("the refused continuation lost its committed checkpoint: %+v", d)
	}
	h.store.fail("RetireDelivery", nil)
	h.advance(testProbe)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("autonomous clean continuation retained %+v", p)
	}
}

func TestTerminalSixthProviderNoticeWaitsForCheckpointAndRunsOnce(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
	c := h.store.load(h.token)
	c.ProviderErrorRun = 5
	if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	notices := 0
	h.m.deps.ProviderErrorRunReached = func(Claim, string) { notices++ }
	s.full = func(Claim, Delivery) error { return errBoom }
	h.must(r)
	h.advance(0)
	if notices != 0 {
		t.Fatalf("notice ran %d times before the checkpoint", notices)
	}
	s.full = nil
	h.advance(testProbe)
	h.must(r)
	h.advance(testProbe)
	if notices != 1 {
		t.Fatalf("sixth provider error sent %d notices, want one", notices)
	}
}

func TestAskedEndsOwnDeferredResultAccountingWithoutRunningItsContinuation(t *testing.T) {
	for _, action := range []string{"stop", "suspend", "close"} {
		for _, refusals := range []int{0, 2} {
			t.Run(fmt.Sprintf("%s/refusals=%d", action, refusals), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				if action == "close" {
					c := h.store.load(h.token)
					c.Tree, c.Issue, c.Role = "ROOT-1", "ROOT-1", claim.RoleArchitect
					if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
						t.Fatal(err)
					}
				}
				h.must(r)
				remaining := refusals
				s.full = func(Claim, Delivery) error {
					if remaining > 0 {
						remaining--
						return checkRefusal()
					}
					return nil
				}
				h.advance(0)
				for range refusals - 1 {
					h.advance(testProbe)
				}
				before := s.checkpoints
				var ev Event = RequestStop{Claim: h.token, By: SuspendedByOperator, Asked: true}
				if action == "suspend" {
					ev = RequestSuspend{Claim: h.token, By: SuspendedByOperator, Asked: true}
				}
				if action == "close" {
					ev = RequestOperatorClose{Claim: h.token}
				}
				if err := h.handle(ev); err != nil && !errors.Is(err, ErrSuspendHeld) {
					t.Fatal(err)
				}
				if s.checkpoints != before+1 {
					t.Fatalf("accepted action made %d checkpoints, want its one full write", s.checkpoints-before)
				}
				wantResultCheckpoint(t, h, r, false)
				h.advance(testProbe)
				h.wantPrompts(3)
				if action == "suspend" {
					h.wantState(StateSuspended)
				} else {
					h.wantState(StateRetired)
				}
			})
		}
	}
}

func TestAskedSuspensionRetriesItsResultAccountingAcrossRefusalAndResume(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("operator-write-refused=%t", refused), func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			h.must(r)
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			h.advance(0)
			s.full = func(Claim, Delivery) error {
				if refused {
					return checkRefusal()
				}
				return errBoom
			}
			if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Asked: true}); err == nil {
				t.Fatal("the operator checkpoint did not fail")
			}
			s.full = nil
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, false)
			if !refused {
				h.wantState(StateSuspended)
			}
			if !refused {
				h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
				h.connect()
				h.register()
				h.ready()
			}
			h.observe(runtime.Alive)
			h.advance(testRPC)
			if b := h.claim().Budgets; b.PromptRetires != 0 || b.PromptFailures > 1 {
				t.Fatalf("resume spent an old silence budget: %+v", b)
			}
		})
	}
}

func TestLegacyTerminalReceiptUsesOnlyItsInMemorySendCursor(t *testing.T) {
	for _, invoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("invoked=%t", invoked), func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			r.SendID, r.AgentInvoked = "", invoked
			if invoked {
				r.Error, r.HTTPStatus = "overloaded", 529
			}
			if !h.m.waitedOutOf(r.DeliveryID) {
				t.Fatal("setup: the legacy result must answer the delivery whose prior wait was already charged")
			}
			h.must(r)
			h.must(r)
			h.advance(0)
			h.advance(testProbe)
			c := h.store.load(h.token)
			if invoked {
				if c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
					t.Fatalf("legacy provider result counted %+v / %+v", c, c.Pending)
				}
			} else if c.Budgets.PromptFailures != 0 || c.Pending.AnsweredFailures != 0 || c.Pending.SendFailures != 0 {
				t.Fatalf("legacy no-turn accounting = %+v / %+v", c.Budgets, c.Pending)
			}
			if slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool { return s.ResultApplied }) {
				t.Fatal("an unkeyed result invented a durable send identity")
			}
			due := h.m.timers[TimerPromptRetry].due
			h.must(r)
			if got := h.m.timers[TimerPromptRetry].due; !got.Equal(due) {
				t.Fatalf("legacy duplicate moved retry from %s to %s", due, got)
			}
			priorSend := h.prompts()[len(h.prompts())-1].SendID
			if invoked {
				h.advance(promptRetryFirst)
			} else {
				h.observe(runtime.Alive)
			}
			if nextSend := h.prompts()[len(h.prompts())-1].SendID; nextSend == priorSend {
				t.Fatal("no distinct legacy send followed the completed receipt")
			}
			h.must(r)
			if invoked {
				if p := h.pending(); p.ProviderErrorRetries != 2 {
					t.Fatalf("a different legacy send retained retries=%d, want 2", p.ProviderErrorRetries)
				}
			} else if p := h.pending(); p.SendFailures != 1 {
				t.Fatalf("a different legacy send retained failures=%d, want 1", p.SendFailures)
			}
		})
	}
}

func TestRejectedAskedEndsSuppressNoTerminalContinuation(t *testing.T) {
	for _, action := range []string{"stop", "suspend", "close"} {
		t.Run(action, func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			r.AgentInvoked, r.Error, r.HTTPStatus = true, "invalid request", 400
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			h.must(r)
			h.advance(0)
			before, calls := s.checkpoints, len(h.rt.Calls())
			var ev Event = RequestStop{Claim: h.token, By: SuspendedByDaemon, Asked: true}
			if action == "suspend" {
				ev = RequestSuspend{Claim: h.token, By: SuspendSource("invalid"), Asked: true}
			}
			if action == "close" {
				ev = RequestOperatorClose{Claim: h.token}
			}
			if err := h.handle(ev); err == nil {
				t.Fatal("the ordinary operator validation was not refused")
			}
			if s.checkpoints != before || len(h.rt.Calls()) != calls {
				t.Fatal("refused operator validation first wrote or acted on the terminal result")
			}
			s.full = nil
			h.advance(testProbe)
			h.wantState(StateFailed)
			if c := h.store.load(h.token); c.FailureCause != CauseProviderError || c.ProviderErrorRun != 1 ||
				c.Pending == nil || c.Pending.ProviderErrorRetries != 0 {
				t.Fatalf("refused operator action suppressed or changed the permanent error: %+v", c)
			}
		})
	}
}

func TestDeletedOperatorTaskRepairsOnlyItsClaimAccountingAfterRepeatedRefusal(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	id := updateTaskID(testRound)
	h.m.mu.Lock()
	h.m.claim.Pending.ID = id
	for i := range h.m.issued {
		h.m.issued[i].delivery = id
	}
	h.m.publish()
	legacy := h.m.forStore(*h.m.claim.Pending)
	h.m.mu.Unlock()
	if err := h.store.PutDelivery(h.ctx, h.token, legacy); err != nil {
		t.Fatal(err)
	}
	r.DeliveryID = id
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	h.must(r)
	h.advance(0)
	s.full = nil
	h.store.fail("RetireDelivery", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator, Asked: true}); err == nil {
		t.Fatal("the operator's terminal checkpoint was not refused")
	}
	h.store.fail("RetireDelivery", nil)
	c := h.store.load(h.token)
	c.State, c.Locator, c.Budgets.PromptFailures = StateRetired, nil, 2
	if err := h.store.RetireDelivery(h.ctx, StoredClaim(c), id); err != nil {
		t.Fatal(err)
	}
	s.read = nil
	refusals := 2
	s.putClaim = func(Claim) error {
		if refusals > 0 {
			refusals--
			return checkRefusal()
		}
		return nil
	}
	h.advance(testProbe)
	h.advance(2 * testProbe)
	if c := h.store.load(h.token); c.Pending != nil || c.Budgets.PromptFailures != 0 || c.State != StateRetired {
		t.Fatalf("deleted task was recreated or lost its accounting: %+v", c)
	}
	if h.m.hasPromptResults() {
		h.advance(testProbe)
	}
	if !h.m.Evict() {
		t.Fatal("the repaired retired claim retained an unfinished accounting obligation")
	}
}

func TestFirstDeferredReadCheckpointsButRunsNoResultContinuation(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("busy=%t", busy), func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			if busy {
				r.Outcome = runtime.OutcomeAgentBusy
			} else {
				r.AgentInvoked, r.Error, r.HTTPStatus = true, "invalid request", 400
			}
			calls := len(h.rt.Calls())
			h.must(r)
			h.advance(0)
			h.wantState(StateReady)
			h.wantPrompts(3)
			if len(h.rt.Calls()) != calls {
				t.Fatal("the successful first reread ran a result-derived runtime continuation")
			}
			h.advance(testProbe - time.Nanosecond)
			h.wantState(StateReady)
			h.advance(time.Nanosecond)
			if busy {
				h.wantState(StateWorking)
			} else {
				h.wantState(StateFailed)
			}
		})
	}
}

func TestAnOwedCleanResultKeepsTheLaterTurnEndForItsContinuation(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State = StateWorking
	if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
	s.full = func(Claim, Delivery) error { return errBoom }
	h.must(r)
	h.advance(0)
	if !h.pending().Ran || s.checkpoints != 1 || h.store.load(h.token).Pending.Ran {
		t.Fatal("the transient checkpoint did not leave the clean result owed")
	}
	_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
	s.full = nil
	h.advance(testProbe)
	if c := h.claim(); c.State != StateIdle || c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("owed result lost the later turn end: %+v", c)
	}
}

func TestAHeldAskedSuspensionKeepsItsDeadlineAcrossResultCheckpointRefusal(t *testing.T) {
	for _, clean := range []bool{false, true} {
		for _, failure := range []string{"none", "owed", "refused"} {
			t.Run(fmt.Sprintf("clean=%t/checkpoint=%s", clean, failure), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				h.m.mu.Lock()
				h.m.claim.State = StateWorking
				h.m.startTurn(r.DeliveryID)
				h.m.publish()
				c := h.m.stored()
				h.m.mu.Unlock()
				if err := h.store.PutClaim(h.ctx, c); err != nil {
					t.Fatal(err)
				}
				if clean {
					r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
				}
				switch failure {
				case "owed":
					s.full = func(Claim, Delivery) error { return errBoom }
				case "refused":
					s.full = func(Claim, Delivery) error { return checkRefusal() }
				}
				h.must(r)
				h.advance(0)
				if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Asked: true}); !errors.Is(err, ErrSuspendHeld) {
					t.Fatalf("working suspension returned %v, want the normal held suspension", err)
				}
				deadline := h.m.held.Deadline
				before := len(h.calls("Suspend"))
				h.advance(testStop - time.Nanosecond)
				if len(h.calls("Suspend")) != before {
					t.Fatal("the accepted suspension stopped the process before its deadline")
				}
				h.advance(time.Nanosecond)
				if len(h.calls("Suspend")) != before+1 || (failure == "none" && h.claim().State != StateSuspended) {
					t.Fatalf("accepted suspension at its deadline: state=%s stops=%d, want suspended and %d",
						h.claim().State, len(h.calls("Suspend")), before+1)
				}
				if failure == "refused" && (h.m.held == nil || !h.m.held.Deadline.Equal(deadline) || h.m.held.By != SuspendedByOperator) {
					t.Fatalf("checkpoint refusal lost the accepted suspension: %+v\n%s", h.m.held, h.logs.String())
				}
				s.full = nil
				h.advance(testProbe)
				h.wantState(StateSuspended)
				if c := h.store.load(h.token); c.Budgets.PromptFailures != 0 || c.Pending == nil {
					t.Fatalf("the suspension lost received accounting: %+v", c)
				}
				h.wantPrompts(3)
			})
		}
	}
}

func TestDeferredResultSettlementMakesRequestsWaitRatherThanAnswerThem(t *testing.T) {
	for _, tc := range []struct {
		name    string
		event   func(h *harness) Event
		done    func(t *testing.T, h *harness)
		wantErr error
	}{
		{name: "ready_for_update", event: func(h *harness) Event {
			return PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session,
				Round: h.claim().UpdateRound, Head: "c0ffee"}
		}, done: func(t *testing.T, h *harness) {
			if h.claim().UpdateSignalledAt == nil {
				t.Fatal("the retried answer did not record the worker's signal")
			}
		}},
		{name: "deliver", event: func(h *harness) Event {
			return RequestDeliver{Claim: h.token, ID: "outbox:next", Task: "the next task", Generation: 7}
		}, wantErr: ErrDeliveryPending, done: func(t *testing.T, h *harness) {
			if got := h.claim().Pending; got == nil || got.ID == "outbox:next" {
				t.Fatalf("the refused retry replaced its unconfirmed pending task: %+v", got)
			}
		}},
		{name: "close", event: func(h *harness) Event {
			return RequestTreeClose{Claim: h.token}
		}, done: func(t *testing.T, h *harness) { h.wantState(StateRetired) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			h.must(r)
			h.advance(0)
			ev := tc.event(h)
			err := h.handle(ev)
			if !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("%T during the settlement's cooldown returned %v, want a wait its caller retries", ev, err)
			}
			s.full = nil
			h.advance(testProbe)
			if err := h.handle(tc.event(h)); !errors.Is(err, tc.wantErr) {
				t.Fatalf("retried request returned %v, want %v", err, tc.wantErr)
			}
			tc.done(t, h)
		})
	}
}

func TestTerminalCheckpointReadsTheRawCommittedMarkBeforeMergingLiveSends(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%t", committed), func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
			attempts := 0
			s.full = func(c Claim, d Delivery) error {
				attempts++
				if attempts == 1 {
					if committed {
						if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
							t.Fatal(err)
						}
					}
					return checkRefusal()
				}
				return nil
			}
			h.must(r)
			h.advance(0)
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, true)
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, true)
			if _, armed := h.m.timers[TimerPromptRetry]; !armed && len(h.prompts()) == 3 {
				t.Fatal("a raw committed mark suppressed the remaining retry continuation")
			}
		})
	}
}

func TestAcceptedAskedEndsSuppressPermanentProviderFailureAfterCheckpointRefusal(t *testing.T) {
	for _, action := range []string{"stop", "suspend", "close"} {
		t.Run(action, func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			r.AgentInvoked, r.Error, r.HTTPStatus = true, "invalid request", 400
			if action == "close" {
				c := h.store.load(h.token)
				c.Tree, c.Issue, c.Role = "ROOT-1", "ROOT-1", claim.RoleArchitect
				if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
					t.Fatal(err)
				}
			}
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			h.must(r)
			h.advance(0)
			h.advance(testProbe)
			s.full = nil
			var ev Event = RequestStop{Claim: h.token, By: SuspendedByOperator, Asked: true}
			if action == "suspend" {
				ev = RequestSuspend{Claim: h.token, By: SuspendedByOperator, Asked: true}
			}
			if action == "close" {
				ev = RequestOperatorClose{Claim: h.token}
			}
			h.must(ev)
			h.advance(testProbe)
			c := h.store.load(h.token)
			if c.ProviderErrorRun != 1 || c.FailureCause != "" || c.Pending == nil || c.Pending.ProviderErrorRetries != 0 {
				t.Fatalf("accepted operator action lost accounting or ran permanent failure: %+v", c)
			}
			if action == "suspend" {
				h.wantState(StateSuspended)
			} else {
				h.wantState(StateRetired)
			}
			h.wantPrompts(3)
		})
	}
}

func TestAnRPCOutcomeAfterAnUnwrittenProviderErrorLetsTheTaskGoAgain(t *testing.T) {
	h := readyHarness(t)
	gated, delivery, send := h.sendGated(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	h.store.fail("PutClaim", errBoom)
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: delivery, SendID: send,
		AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}); !errors.Is(err, errBoom) {
		t.Fatalf("the provider error returned %v, want its write's transient failure", err)
	}
	if h.m.send == nil || h.m.hasPromptResults() {
		t.Fatalf("setup: outstanding send=%t retained result=%t, want an ordinary result under its own send", h.m.send != nil, h.m.hasPromptResults())
	}
	h.conns.Register(h.token, h.conn)
	h.releaseSend(gated)
	h.store.fail("PutClaim", nil)
	if prompts := h.prompts(); len(prompts) != 1 || prompts[0].SendID == send || prompts[0].DeliveryID != delivery {
		t.Fatalf("after the send's outcome the task went again as %+v, want one distinct send of %s", prompts, delivery)
	}
}

func TestALateOutcomeOfASendARefusedWriteForgotLeavesTheRetainedRetry(t *testing.T) {
	h := readyHarness(t)
	h.openUpdate(testRound, testReasons)
	gated, delivery, send := h.sendGated(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	h.store.fail("PutClaim", checkRefusal())
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
		t.Fatal("setup: the told write was not refused")
	}
	h.store.fail("PutClaim", nil)
	if h.m.send != nil {
		t.Fatal("setup: the refused write did not forget the send")
	}
	s := &resultCheckpointStore{memStore: h.store, full: func(Claim, Delivery) error { return errBoom }}
	h.m.deps.Store = s
	r := StreamPromptResult{Claim: h.token, DeliveryID: delivery, SendID: send,
		AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
	if err := h.m.Handle(h.ctx, r); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(0)
	if s.checkpoints != 1 || h.pending().ProviderErrorRetries != 1 {
		t.Fatal("the first deferred checkpoint did not keep the provider result owed")
	}
	h.releaseSend(gated)
	h.conns.Register(h.token, h.conn)
	s.full = nil
	h.advance(testProbe)
	wantResultCheckpoint(t, h, r, true)
	h.advance(promptRetryFirst)
	if prompts := h.prompts(); len(prompts) != 1 || prompts[0].SendID == send || prompts[0].DeliveryID != delivery {
		t.Fatalf("the retained provider retry sent %+v, want one distinct send of %s", prompts, delivery)
	}
}

func TestAReplayInAnUnreadEpisodeCountsAResultWhoseOwnWriteWasRefused(t *testing.T) {
	for _, tc := range []struct {
		name      string
		owed      bool
		committed bool
	}{
		{name: "refused-first"},
		{name: "owed-first", owed: true},
		{name: "lost-commit-reply", owed: true, committed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			h.advance(0)
			h.advance(testProbe)
			var refused Event = r
			if tc.owed {
				h.store.fail("PutClaim", errBoom)
				if tc.committed {
					h.store.fail("PutClaim", nil)
					committedOnce := false
					s.full = func(c Claim, d Delivery) error {
						if !committedOnce {
							if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
								t.Fatal(err)
							}
							committedOnce = true
						}
						return errBoom
					}
				}
				if err := h.m.Handle(h.ctx, r); !errors.Is(err, errBoom) {
					t.Fatalf("setup: the result returned %v, want its write owed", err)
				}
				c := h.store.load(h.token)
				wantSilent, wantAnswered := 2, 0
				if tc.committed {
					wantSilent, wantAnswered = 0, 1
				}
				if c.Budgets.PromptFailures != wantSilent || c.Pending.AnsweredFailures != wantAnswered {
					t.Fatalf("ordinary write stored silent=%d answered=%d, want %d/%d",
						c.Budgets.PromptFailures, c.Pending.AnsweredFailures, wantSilent, wantAnswered)
				}
				s.full = nil
				refused = h.sweepEvent()
			}
			h.store.fail("PutClaim", checkRefusal())
			s.read = func() (bool, error) { return false, errBoom }
			if err := h.m.Handle(h.ctx, refused); err == nil || h.m.rereadOwed == "" {
				t.Fatalf("setup: %T returned %v with %q owed, want a refused write and the claim unread", refused, err, h.m.rereadOwed)
			}
			h.store.fail("PutClaim", nil)
			h.must(r)
			s.read = nil
			h.advance(testProbe)
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, false)
			before := len(h.prompts())
			h.observe(runtime.Alive)
			if got := h.prompts(); len(got) != before+1 || got[before].SendID == r.SendID {
				t.Fatalf("accounted no-turn result did not permit a distinct send: %+v", got)
			}
		})
	}
}

func TestAnOrdinaryProviderResultResumesOnlyItsUnfinishedAccountingInAnUnreadEpisode(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		for _, stage := range []string{"uncommitted", "partial", "lost-reply", "success"} {
			t.Run(fmt.Sprintf("legacy=%t/%s", legacy, stage), func(t *testing.T) {
				h := workingClaim(t)
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				sent := h.prompts()[0]
				r := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
					AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
				if legacy {
					r.SendID = ""
				}
				s := &resultCheckpointStore{memStore: h.store}
				h.m.deps.Store = s
				if stage != "success" {
					s.full = func(c Claim, d Delivery) error {
						if (stage == "partial" || stage == "lost-reply") && d.ProviderErrorRetries == 0 {
							return nil
						}
						if stage == "lost-reply" {
							if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
								t.Fatal(err)
							}
						}
						return errBoom
					}
				}
				err := h.handle(r)
				if stage == "success" && err != nil || stage != "success" && !errors.Is(err, errBoom) {
					t.Fatalf("ordinary %s result returned %v", stage, err)
				}
				c := h.store.load(h.token)
				wantRun, wantRetries := 0, 0
				switch stage {
				case "partial":
					wantRun = 1
				case "lost-reply", "success":
					wantRun, wantRetries = 1, 1
				}
				if c.ProviderErrorRun != wantRun || c.Pending.ProviderErrorRetries != wantRetries {
					t.Fatalf("ordinary %s stored run=%d retries=%d, want %d/%d",
						stage, c.ProviderErrorRun, c.Pending.ProviderErrorRetries, wantRun, wantRetries)
				}
				s.full = func(Claim, Delivery) error { return checkRefusal() }
				s.read = func() (bool, error) { return false, errBoom }
				if stage == "success" {
					h.openUpdate(testRound, testReasons)
					h.store.fail("PutClaim", checkRefusal())
					if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
						t.Fatal("setup: the later told write was not refused")
					}
					h.store.fail("PutClaim", nil)
				} else if err := h.handle(h.sweepEvent()); err == nil {
					t.Fatal("setup: the ordinary repair was not refused")
				}
				if h.m.rereadOwed == "" {
					t.Fatal("setup: replay must arrive while the claim is unread")
				}
				h.must(r)
				s.full, s.read = nil, nil
				h.advance(testProbe)
				h.advance(testProbe)
				c = h.store.load(h.token)
				if c.Pending == nil || c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
					t.Fatalf("unread replay counted run=%d pending=%+v, want one run and retry", c.ProviderErrorRun, c.Pending)
				}
				if stage != "success" {
					before := len(h.prompts())
					h.advance(promptRetryFirst)
					if got := h.prompts(); len(got) != before+1 || got[before].SendID == sent.SendID {
						t.Fatalf("unfinished ordinary result did not autonomously send again: %+v", got)
					}
				}
			})
		}
	}
}

func TestAFailedOperatorReleaseLeavesTheTerminalContinuationLive(t *testing.T) {
	for _, action := range []string{"stop", "suspend", "close"} {
		t.Run(action, func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			if action == "close" {
				c := h.store.load(h.token)
				c.Tree, c.Issue, c.Role = "ROOT-1", "ROOT-1", claim.RoleArchitect
				if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
					t.Fatal(err)
				}
			}
			r.AgentInvoked, r.Error, r.HTTPStatus = true, "invalid request", 400
			h.must(r)
			h.advance(0)
			var ev Event = RequestStop{Claim: h.token, By: SuspendedByOperator, Asked: true}
			h.rt.FailRelease(errBoom)
			if action == "suspend" {
				ev = RequestSuspend{Claim: h.token, By: SuspendedByOperator, Asked: true}
				h.rt.FailSuspend(errBoom)
			}
			if action == "close" {
				ev = RequestOperatorClose{Claim: h.token}
			}
			if err := h.handle(ev); !errors.Is(err, errBoom) {
				t.Fatalf("operator %s returned %v, want its runtime failure", action, err)
			}
			h.rt.FailRelease(nil)
			h.rt.FailSuspend(nil)
			h.advance(testProbe)
			if c := h.claim(); c.State != StateFailed || c.FailureCause != CauseProviderError {
				t.Fatalf("failed %s suppressed the terminal error: state=%s cause=%s", action, c.State, c.FailureCause)
			}
		})
	}
}

func TestLegacyAmbiguousCheckpointSurvivesARefusedRepairWithoutRecounting(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprintf("legacy=%t/committed=%t", legacy, committed), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
				if legacy {
					r.SendID = ""
				}
				attempts := 0
				s.full = func(c Claim, d Delivery) error {
					attempts++
					switch attempts {
					case 1:
						if committed {
							if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
								t.Fatal(err)
							}
						}
						return errBoom
					case 2:
						return checkRefusal()
					default:
						return nil
					}
				}
				h.must(r)
				h.advance(0)
				h.advance(3 * testProbe)
				if attempts < 2 || s.reads < 2 {
					t.Fatalf("setup: checkpoint attempts=%d reads=%d, want an ambiguous write and refused repair", attempts, s.reads)
				}
				c := h.store.load(h.token)
				if c.Pending == nil || c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 || c.Budgets.PromptFailures != 0 {
					t.Fatalf("checkpoint counted more than once or lost its answer: %+v / %+v", c.Budgets, c.Pending)
				}
			})
		}
	}
}

func TestATerminalAnsweredFailureNoticeRetriesWithoutANewObservation(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost-notice-reply=%t", lost), func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			c := h.store.load(h.token)
			c.Pending.AnsweredFailures = 2
			if err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
				t.Fatal(err)
			}
			attempts, told := 0, 0
			h.m.deps.PromptAnswersReached = func(context.Context, Claim, string) (bool, error) {
				attempts++
				if !lost && attempts == 1 {
					return false, errBoom
				}
				told++
				return true, nil
			}
			h.store.loseTold = lost
			h.must(r)
			h.advance(0)
			h.advance(testProbe)
			if attempts != 1 {
				t.Fatalf("the notice failure was not reached: attempts=%d", attempts)
			}
			h.advance(testProbe)
			if c := h.store.load(h.token); told != 1 || c.Pending == nil || !c.Pending.AnsweredTold {
				t.Fatalf("without a new observation: attempts=%d told=%d pending=%+v", attempts, told, c.Pending)
			}
			h.advance(testProbe)
			if told != 1 {
				t.Fatalf("the notice repeated %d times, want one", told)
			}
		})
	}
}

func waitForResultMutex(t *testing.T, h *harness, result StreamPromptResult) <-chan error {
	t.Helper()
	header, done := make(chan string, 1), make(chan error, 1)
	go func() {
		buf := make([]byte, 128)
		n := goruntime.Stack(buf, false)
		name, _, _ := strings.Cut(string(buf[:n]), "[")
		header <- name
		done <- h.m.Handle(h.ctx, result)
	}()
	name := testwait.Receive(t, "the result handler's goroutine", header)
	testwait.Eventually(t, "the result handler waiting for its machine's mutex", func() bool {
		buf := make([]byte, 1<<20)
		n := goruntime.Stack(buf, true)
		for n == len(buf) {
			buf = make([]byte, 2*len(buf))
			n = goruntime.Stack(buf, true)
		}
		for stack := range strings.SplitSeq(string(buf[:n]), "\n\n") {
			if strings.HasPrefix(stack, name) {
				return strings.Contains(stack, "(*Machine).handle(") && strings.Contains(stack, "Mutex).Lock(")
			}
		}
		return false
	})
	return done
}

func TestAResultKeepsTheUnreadEpisodeAcrossItsMutexWait(t *testing.T) {
	for _, unreadAtIngress := range []bool{false, true} {
		t.Run(fmt.Sprintf("unread-at-ingress=%t", unreadAtIngress), func(t *testing.T) {
			h, _, r := resultRecoveryHarness(t)
			if !unreadAtIngress {
				h.advance(0)
				h.advance(testProbe)
			}
			h.m.mu.Lock()
			done := waitForResultMutex(t, h, r)
			if !unreadAtIngress {
				h.m.refusal = &claimRefusal{store: "PutClaim", err: checkRefusal()}
				h.m.deferRefusal()
			}
			h.m.reread(h.ctx, "PutClaim")
			h.m.unlock()
			if err := testwait.Receive(t, "the result after its unread episode", done); err != nil {
				t.Fatal(err)
			}
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, false)
		})
	}
}

func TestANormalResultDoesNotBecomeNewAccountingInALaterUnreadEpisode(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			sent := h.prompts()[0]
			r := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
				AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
			if legacy {
				r.SendID = ""
			}
			h.must(r)
			h.openUpdate(testRound, testReasons)
			h.store.fail("PutClaim", checkRefusal())
			if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
				t.Fatal("setup: the told write was not refused")
			}
			h.store.fail("PutClaim", nil)
			h.must(r)
			h.advance(0)
			h.advance(testProbe)
			c := h.store.load(h.token)
			if c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("normal result crossed into fresh recovery accounting: run=%d retries=%d",
					c.ProviderErrorRun, c.Pending.ProviderErrorRetries)
			}
		})
	}
}

func TestAFinishedRecoveryResultIsNotRevivedByAnUnrelatedRebuild(t *testing.T) {
	h, _, r := resultRecoveryHarness(t)
	r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
	h.must(r)
	h.advance(0)
	h.advance(testProbe)
	h.store.fail("PutClaim", checkRefusal())
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
		t.Fatal("setup: the unrelated told write was not refused")
	}
	h.store.fail("PutClaim", nil)
	h.advance(0)
	if h.m.hasPromptResults() {
		t.Fatal("an unrelated rebuild revived a finished result")
	}
	h.must(r)
	h.advance(testProbe)
	if _, armed := h.m.timers[TimerPromptRetry]; armed {
		t.Fatal("the unrelated rebuild revived a finished result's retry continuation")
	}
	c := h.store.load(h.token)
	if c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("finished duplicate changed accounting: run=%d retries=%d", c.ProviderErrorRun, c.Pending.ProviderErrorRetries)
	}
}

func TestAResultAPreliminaryRefusalWouldDropKeepsItsAccounting(t *testing.T) {
	for _, step := range []string{"repair", "settle"} {
		t.Run(step, func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			sent := h.prompts()[0]
			h.m.mu.Lock()
			if step == "repair" {
				h.m.oweWrite("PutClaim", errBoom)
			} else {
				h.m.unsaved = true
			}
			h.m.unlock()
			h.store.fail("PutClaim", checkRefusal())
			r := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
				AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
			if err := h.handle(r); err == nil {
				t.Fatal("setup: the preliminary write was not refused")
			}
			h.store.fail("PutClaim", nil)
			h.advance(testProbe)
			wantResultCheckpoint(t, h, r, true)
		})
	}
}

func TestAnObservationCannotPublishAnOwedResultCheckpointThroughItsAnswerNotice(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.Pending.AnsweredFailures = 2
	if err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
		t.Fatal(err)
	}
	notices := 0
	h.m.deps.PromptAnswersReached = func(context.Context, Claim, string) (bool, error) {
		notices++
		return true, nil
	}
	s.full = func(Claim, Delivery) error { return errBoom }
	h.must(r)
	h.advance(0)
	h.advance(testProbe)
	h.observe(runtime.Alive)
	c = h.store.load(h.token)
	if notices != 0 || c.Pending.AnsweredTold || c.Pending.AnsweredFailures != 2 ||
		c.Budgets.PromptFailures != 2 || slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool { return s.ResultApplied }) {
		t.Fatalf("observation exported speculative accounting: notices=%d budgets=%+v pending=%+v", notices, c.Budgets, c.Pending)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	_ = h.handle(h.sweepEvent())
	s.full = nil
	h.advance(testProbe)
	h.advance(testProbe)
	c = h.store.load(h.token)
	if notices != 1 || c.Pending == nil || !c.Pending.AnsweredTold ||
		c.Pending.AnsweredFailures != 3 || c.Budgets.PromptFailures != 0 {
		t.Fatalf("checkpoint did not autonomously deliver one accounted notice: notices=%d budgets=%+v pending=%+v", notices, c.Budgets, c.Pending)
	}
}

func TestLegacyResultsReconcileTheCombinedCheckpointOfDistinctIssuedResults(t *testing.T) {
	for _, legacyFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy-first=%t", legacyFirst), func(t *testing.T) {
			h, s, legacy := resultRecoveryHarness(t)
			keyed := legacy
			keyed.SendID = h.prompts()[0].SendID
			legacy.SendID = ""
			for _, r := range []*StreamPromptResult{&legacy, &keyed} {
				r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
			}
			attempts := 0
			s.full = func(c Claim, d Delivery) error {
				attempts++
				if attempts == 1 {
					if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
						t.Fatal(err)
					}
					return errBoom
				}
				return checkRefusal()
			}
			if legacyFirst {
				h.must(legacy)
				h.must(keyed)
			} else {
				h.must(keyed)
				h.must(legacy)
			}
			h.advance(0)
			c := h.store.load(h.token)
			if c.ProviderErrorRun != 2 || c.Pending.ProviderErrorRetries != 2 {
				t.Fatalf("combined ambiguous write stored run=%d pending=%+v, want two distinct results", c.ProviderErrorRun, c.Pending)
			}
			h.advance(testProbe)
			s.full = nil
			h.advance(testProbe)
			h.advance(testProbe)
			c = h.store.load(h.token)
			if c.ProviderErrorRun != 2 || c.Pending == nil || c.Pending.ProviderErrorRetries != 2 || c.Budgets.PromptFailures != 0 {
				t.Fatalf("combined checkpoint replayed a legacy mutation: budgets=%+v run=%d pending=%+v", c.Budgets, c.ProviderErrorRun, c.Pending)
			}
			before := len(h.prompts())
			h.advance(promptRetryDelay(2))
			if len(h.prompts()) <= before {
				t.Fatal("combined checkpoint lost its autonomous retry")
			}
		})
	}
}

func TestALegacyCleanCheckpointKeepsItsConfirmationAtStoreTimestampPrecision(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	s.read = func() (bool, error) {
		h.clock.setNow(h.clock.Now().Add(time.Nanosecond))
		return true, nil
	}
	r.SendID, r.AgentInvoked, r.Error, r.Status = "", true, "", shimwire.PromptStatusCompleted
	confirmed := 0
	h.m.deps.TaskConfirmed = func(Claim) { confirmed++ }
	attempts := 0
	s.full = func(c Claim, d Delivery) error {
		attempts++
		if attempts == 1 {
			if d.ConfirmedAt.Equal(d.ConfirmedAt.Truncate(time.Microsecond)) {
				t.Fatal("setup: the submitted confirmation has no sub-microsecond precision")
			}
			d.ConfirmedAt = d.ConfirmedAt.Truncate(time.Microsecond)
			if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
				t.Fatal(err)
			}
			return errBoom
		}
		return checkRefusal()
	}
	h.must(r)
	h.advance(0)
	if confirmed != 0 || !h.store.load(h.token).Pending.Ran {
		t.Fatal("setup: the clean checkpoint did not commit before its confirmation callback")
	}
	h.advance(testProbe + time.Nanosecond)
	if attempts < 2 {
		t.Fatal("setup: the committed checkpoint's repair was never refused")
	}
	s.full = nil
	h.advance(testProbe)
	h.advance(testProbe)
	if c := h.store.load(h.token); confirmed != 1 || c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("committed legacy result lost confirmation or completion: confirmations=%d pending=%+v served=%d", confirmed, c.Pending, c.ServingGeneration)
	}
}

func TestABusyResultKeepsTheLaterTurnEndAcrossCheckpointReapplication(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("checkpoint-refused=%t", refused), func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			c := h.store.load(h.token)
			c.State = StateWorking
			if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
				t.Fatal(err)
			}
			r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
			h.must(r)
			h.advance(0)
			_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
			if refused {
				s.full = func(Claim, Delivery) error { return checkRefusal() }
				h.advance(testProbe)
				s.full = nil
			}
			h.advance(testProbe)
			if got := h.prompts(); len(got) != 4 || got[3].SendID == r.SendID {
				t.Fatalf("later turn end was reversed or lost its resend: state=%s prompts=%+v", h.claim().State, got)
			}
			if c := h.store.load(h.token); c.Budgets.PromptFailures != 0 || c.Pending == nil || c.Pending.AnsweredFailures != 0 {
				t.Fatalf("busy result acquired failure accounting: budgets=%+v pending=%+v", c.Budgets, c.Pending)
			}
		})
	}
}

func TestAnUnissuedOrdinaryResultCannotHoldRecoveryThroughItsUnfinishedJournal(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	h.openUpdate(testRound, testReasons)
	s := &resultCheckpointStore{memStore: h.store, full: func(Claim, Delivery) error { return errBoom }}
	h.m.deps.Store = s
	r := StreamPromptResult{Claim: h.token, DeliveryID: h.pending().ID, SendID: "unissued-send",
		AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
	if err := h.handle(r); !errors.Is(err, errBoom) {
		t.Fatalf("setup: ordinary result returned %v, want its failed write", err)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: repair returned %v with %q unread", err, h.m.rereadOwed)
	}
	h.must(r)
	s.full, s.read = nil, nil
	h.advance(testProbe)
	h.advance(testProbe)
	if told, err := h.m.PodUpdateTold(h.ctx, testRound); !told || err != nil {
		t.Fatalf("unissued replay held the scheduler's told mark: told=%t err=%v", told, err)
	}
	if c := h.store.load(h.token); c.ProviderErrorRun != 0 || c.Pending.ProviderErrorRetries != 0 {
		t.Fatalf("unissued replay acquired recovery accounting: run=%d pending=%+v", c.ProviderErrorRun, c.Pending)
	}
}

func TestAnOwedOrdinaryRepairKeepsItsStagesBeforeAnotherIssuedResultAdvancesThem(t *testing.T) {
	t.Parallel()
	for _, confirmed := range []bool{false, true} {
		t.Run(fmt.Sprintf("confirmed-handshake=%t", confirmed), func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7, Entry: 1})
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			h.observe(runtime.Alive)
			sent := h.wantPrompts(3)[2]
			h.openUpdate(testRound, testReasons)
			s := &resultCheckpointStore{memStore: h.store}
			h.m.deps.Store = s
			first := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID}
			if confirmed {
				h.must(StreamTurnStart{Claim: h.token, DeliveryID: first.DeliveryID})
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
			}
			first.AgentInvoked, first.Error, first.HTTPStatus = true, "overloaded", 529
			second := first
			second.SendID = h.prompts()[0].SendID
			s.full = func(_ Claim, d Delivery) error {
				if confirmed && d.ProviderErrorRetries == 0 {
					return nil
				}
				return errBoom
			}
			if err := h.handle(first); !errors.Is(err, errBoom) {
				t.Fatalf("setup: first result returned %v, want its unfinished retry write", err)
			}
			c := h.store.load(h.token)
			wantRun := 0
			if confirmed {
				wantRun = 1
			}
			if c.ProviderErrorRun != wantRun || c.Pending.ProviderErrorRetries != 0 {
				t.Fatalf("setup: partial ordinary write stored run=%d pending=%+v", c.ProviderErrorRun, c.Pending)
			}
			s.full = nil
			h.must(second)
			if c := h.store.load(h.token); c.ProviderErrorRun != 2 || c.Pending.ProviderErrorRetries != 2 {
				t.Fatalf("repair and distinct result stored run=%d pending=%+v, want two of each", c.ProviderErrorRun, c.Pending)
			}
			s.read = func() (bool, error) { return false, errBoom }
			h.store.fail("PutClaim", checkRefusal())
			if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
				t.Fatal("setup: the later told mark was not refused")
			}
			h.store.fail("PutClaim", nil)
			h.must(first)
			s.read = nil
			h.advance(0)
			h.advance(testProbe)
			c = h.store.load(h.token)
			if c.ProviderErrorRun != 2 || c.Pending == nil || c.Pending.ProviderErrorRetries != 2 {
				t.Fatalf("replay recounted an ordinary stage its repair committed: run=%d pending=%+v", c.ProviderErrorRun, c.Pending)
			}
			before := len(h.prompts())
			h.advance(promptRetryDelay(2))
			if got := h.prompts(); len(got) != before+1 || got[before].SendID == first.SendID {
				t.Fatalf("repair dropped the unfinished retry continuation: %+v", got)
			}
		})
	}
}

func TestAnOwedRepairDoesNotOwnAnotherResultsAnsweredAccounting(t *testing.T) {
	t.Parallel()
	h, s, first := resultRecoveryHarness(t)
	h.advance(0)
	h.advance(testProbe)
	second := first
	second.SendID = h.prompts()[0].SendID
	s.full = func(Claim, Delivery) error { return errBoom }
	if err := h.handle(first); !errors.Is(err, errBoom) {
		t.Fatalf("setup: first no-turn result returned %v", err)
	}
	s.full = nil
	h.must(second)
	if c := h.store.load(h.token); c.Pending.AnsweredFailures != 1 {
		t.Fatalf("setup: repair stored the rolled-back answer count: %+v", c.Pending)
	}
	h.store.fail("PutClaim", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
		t.Fatal("setup: the later told mark was not refused")
	}
	h.store.fail("PutClaim", nil)
	h.must(first)
	s.read = nil
	h.advance(0)
	h.advance(testProbe)
	if c := h.store.load(h.token); c.Pending == nil || c.Pending.AnsweredFailures != 2 || c.Pending.SendFailures != 2 {
		t.Fatalf("an unrelated committed answer replaced the unfinished result's own answer: %+v", c.Pending)
	}
}

func TestAnOrdinaryCleanLostReplyTransfersItsUntoldConfirmationOnce(t *testing.T) {
	t.Parallel()
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State = StateWorking
	if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	h.advance(0)
	h.advance(testProbe)
	r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
	confirmed := 0
	h.m.deps.TaskConfirmed = func(c Claim) {
		if c.Pending == nil || c.Pending.ConfirmedAt.IsZero() {
			t.Fatal("confirmation callback ran without the task's committed confirmation")
		}
		confirmed++
	}
	s.full = func(c Claim, d Delivery) error {
		if err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
			t.Fatal(err)
		}
		return errBoom
	}
	if err := h.handle(r); !errors.Is(err, errBoom) {
		t.Fatalf("setup: clean result returned %v, want its lost commit reply", err)
	}
	if p := h.store.load(h.token).Pending; confirmed != 0 || p.ConfirmedAt.IsZero() || p.Ran {
		t.Fatalf("setup: ordinary confirmation did not commit before the callback: told=%d pending=%+v", confirmed, p)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: repair returned %v with %q unread", err, h.m.rereadOwed)
	}
	h.must(r)
	s.full, s.read = nil, nil
	h.advance(testProbe)
	h.advance(testProbe)
	if p := h.store.load(h.token).Pending; confirmed != 1 || p == nil || !p.Ran {
		t.Fatalf("ordinary-to-recovery transfer lost its confirmation callback: told=%d pending=%+v", confirmed, p)
	}
	h.must(r)
	h.store.fail("PutClaim", checkRefusal())
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
		t.Fatal("setup: the unrelated told mark was not refused")
	}
	h.store.fail("PutClaim", nil)
	h.advance(0)
	h.advance(testProbe)
	h.must(r)
	if confirmed != 1 {
		t.Fatalf("a completed confirmation callback ran %d times after replay and rebuild", confirmed)
	}
}

func TestAnOrdinarySixthProviderNoticeStaysToldAcrossUnreadTransfer(t *testing.T) {
	t.Parallel()
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.ProviderErrorRun = 5
	if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	h.advance(0)
	h.advance(testProbe)
	r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
	notices := 0
	h.m.deps.ProviderErrorRunReached = func(Claim, string) { notices++ }
	s.full = func(Claim, Delivery) error { return errBoom }
	if err := h.handle(r); !errors.Is(err, errBoom) {
		t.Fatalf("setup: ordinary sixth result returned %v", err)
	}
	if c := h.store.load(h.token); notices != 1 || c.ProviderErrorRun != 5 {
		t.Fatalf("ordinary timing changed: notices=%d stored run=%d, want notice before the owed write commits", notices, c.ProviderErrorRun)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: repair returned %v with %q unread", err, h.m.rereadOwed)
	}
	h.must(r)
	s.full, s.read = nil, nil
	h.advance(testProbe)
	h.advance(testProbe)
	h.must(r)
	if c := h.store.load(h.token); notices != 1 || c.ProviderErrorRun != 6 || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("ordinary notice repeated across transfer: notices=%d run=%d pending=%+v", notices, c.ProviderErrorRun, c.Pending)
	}
}

func TestALegacyBusyResultNeedsItsOwnCommittedReadMarkCheckpoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		acknowledged bool
		ambiguous    bool
	}{
		{name: "acknowledged/refused", acknowledged: true},
		{name: "acknowledged/ambiguous", acknowledged: true, ambiguous: true},
		{name: "unread/refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.clock.setNow(h.clock.Now().Add(time.Nanosecond))
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			h.openUpdate(testRound, testReasons)
			c := h.store.load(h.token)
			if tc.acknowledged {
				if c.Pending.DeliveredAt.IsZero() || c.Pending.MarkedBy == "" {
					t.Fatal("setup: the task was not acknowledged")
				}
				c.Pending.DeliveredAt = c.Pending.DeliveredAt.Truncate(time.Microsecond)
			} else {
				c.Pending.DeliveredAt, c.Pending.MarkedBy = time.Time{}, ""
			}
			if err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
				t.Fatal(err)
			}
			s := &resultCheckpointStore{memStore: h.store}
			h.m.deps.Store = s
			attempts := 0
			s.full = func(Claim, Delivery) error {
				attempts++
				if tc.ambiguous && attempts == 1 {
					return errBoom
				}
				return checkRefusal()
			}
			h.store.fail("PutClaim", checkRefusal())
			if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
				t.Fatal("setup: the told mark was not refused")
			}
			h.store.fail("PutClaim", nil)
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: c.Pending.ID, Outcome: runtime.OutcomeAgentBusy, Error: busyWords})
			h.advance(0)
			h.advance(2 * testProbe)
			if h.claim().State == StateWorking {
				t.Fatal("legacy busy continuation ran while every accounting checkpoint was refused")
			}
			s.full = nil
			h.advance(testProbe)
			c = h.store.load(h.token)
			if c.State != StateWorking || c.Pending == nil || !c.Pending.DeliveredAt.IsZero() || c.Pending.MarkedBy != "" ||
				c.ServingRun() != 0 || c.Budgets.PromptFailures != 0 || c.ProviderErrorRun != 0 || c.Pending.ProviderErrorRetries != 0 {
				t.Fatalf("legacy busy checkpoint retained the rejected task's read or accounting marks: %+v / %+v", c, c.Pending)
			}
		})
	}
}

func TestARetainedPostTurnResendRetriesItsActualSendRecordingFailure(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			c := h.store.load(h.token)
			c.State = StateWorking
			if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
				t.Fatal(err)
			}
			r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
			s.full = func(Claim, Delivery) error { return errBoom }
			h.must(r)
			h.advance(0)
			_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
			failure := errBoom
			if refused {
				failure = checkRefusal()
			}
			sends := 0
			s.full, s.delivery = nil, func(Delivery) error {
				sends++
				return failure
			}
			h.advance(testProbe)
			if sends == 0 {
				t.Fatal("setup: the retained resend never reached its send-recording write")
			}
			h.wantPrompts(3)
			s.delivery = nil
			h.advance(testProbe)
			if got := h.prompts(); len(got) != 4 || got[3].SendID == r.SendID || got[3].DeliveryID != r.DeliveryID {
				t.Fatalf("failed retained send recording lost autonomous resend: %+v", got)
			}
		})
	}
}

func TestARetainedPostTurnSendGuardDoesNotKeepTheResultUnfinished(t *testing.T) {
	t.Parallel()
	h, _, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State = StateWorking
	if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
	h.must(r)
	h.advance(0)
	_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
	h.m.deps.ProjectReleaseHolds = func() bool { return true }
	h.advance(testProbe)
	h.wantPrompts(3)
	if told, err := h.m.PodUpdateTold(h.ctx, testRound); !told || err != nil {
		t.Fatalf("an intentional send guard left result recovery unfinished: told=%t err=%v", told, err)
	}
	h.m.deps.ProjectReleaseHolds = nil
	h.must(ProjectReleaseCleared{Claim: h.token})
	h.wantPrompts(4)
}

func TestARetainedBusyAnswerDoesNotLetAnUnlabelledTurnTakeItsTask(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	sent := h.wantPrompts(1)[0]
	h.openUpdate(testRound, testReasons)
	h.store.fail("PutClaim", checkRefusal())
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
		t.Fatal("setup: the told mark was not refused")
	}
	h.store.fail("PutClaim", nil)
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		Outcome: runtime.OutcomeAgentBusy, Error: busyWords})
	h.advance(0)
	h.advance(testProbe)
	h.wantState(StateWorking)
	h.must(StreamTurnStart{Claim: h.token})
	if c := h.store.load(h.token); c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.ServingRun() != 0 {
		t.Fatalf("an unlabelled turn confirmed the task its busy answer rejected: %+v / %+v", c, c.Pending)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if got := h.prompts(); len(got) != 2 || got[1].DeliveryID != sent.DeliveryID || got[1].SendID == sent.SendID {
		t.Fatalf("the unrelated turn's end did not resend the still-unconfirmed task: %+v", got)
	}
}

func TestARebuiltOrdinaryJournalDoesNotOwnAnotherResultsCommittedProviderStages(t *testing.T) {
	t.Parallel()
	h, s, first := resultRecoveryHarness(t)
	h.advance(0)
	h.advance(testProbe)
	first.AgentInvoked, first.Error, first.HTTPStatus = true, "overloaded", 529
	second := first
	second.SendID = h.prompts()[0].SendID
	s.full = func(Claim, Delivery) error { return errBoom }
	if err := h.handle(first); !errors.Is(err, errBoom) {
		t.Fatalf("setup: first provider result returned %v", err)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	if err := h.handle(h.sweepEvent()); err == nil {
		t.Fatal("setup: the first result's repair was not refused")
	}
	s.full = nil
	h.advance(testProbe)
	h.must(second)
	if c := h.store.load(h.token); c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("setup: the distinct result did not commit its own stages: run=%d pending=%+v", c.ProviderErrorRun, c.Pending)
	}
	h.store.fail("PutClaim", checkRefusal())
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
		t.Fatal("setup: the later told mark was not refused")
	}
	h.store.fail("PutClaim", nil)
	h.must(first)
	h.advance(0)
	h.advance(testProbe)
	if c := h.store.load(h.token); c.ProviderErrorRun != 2 || c.Pending == nil || c.Pending.ProviderErrorRetries != 2 {
		t.Fatalf("the rebuilt origin claimed an unrelated result's committed stages: run=%d pending=%+v", c.ProviderErrorRun, c.Pending)
	}
}

func TestAPromotedOrdinaryRepairKeepsItsUntoldConfirmationThroughALaterRefusal(t *testing.T) {
	t.Parallel()
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State = StateWorking
	if err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	h.advance(0)
	h.advance(testProbe)
	r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
	confirmed := 0
	h.m.deps.TaskConfirmed = func(Claim) { confirmed++ }
	s.full = func(Claim, Delivery) error { return errBoom }
	if err := h.handle(r); !errors.Is(err, errBoom) {
		t.Fatalf("setup: ordinary clean result returned %v", err)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil {
		t.Fatal("setup: the ordinary repair was not refused")
	}
	h.must(r)
	attempts := 0
	s.full = func(Claim, Delivery) error {
		attempts++
		if attempts == 1 {
			return nil
		}
		return checkRefusal()
	}
	s.read = nil
	h.advance(testProbe)
	if p := h.store.load(h.token).Pending; p == nil || !p.Ran || p.ConfirmedAt.IsZero() || confirmed != 0 {
		t.Fatalf("setup: promoted checkpoint did not commit ahead of its callback: confirmed=%d pending=%+v", confirmed, p)
	}
	h.store.fail("PutClaim", checkRefusal())
	_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
	h.store.fail("PutClaim", nil)
	s.full = nil
	h.advance(testProbe)
	h.advance(testProbe)
	if c := h.store.load(h.token); confirmed != 1 || c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("promoted repair lost its confirmation or turn-end continuation: confirmed=%d pending=%+v served=%d",
			confirmed, c.Pending, c.ServingGeneration)
	}
}
