package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type resultCheckpointStore struct {
	*memStore
	full        func(Claim, Delivery) error
	read        func() (bool, error)
	putClaim    func(Claim) error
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
		if c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
			t.Fatalf("provider checkpoint run=%d retries=%d, want 1/1", c.ProviderErrorRun, c.Pending.ProviderErrorRetries)
		}
	} else if c.Budgets.PromptFailures != 0 || c.Pending.AnsweredFailures != 1 {
		t.Fatalf("no-turn checkpoint silent=%d answered=%d, want 0/1", c.Budgets.PromptFailures, c.Pending.AnsweredFailures)
	}
}

func TestTerminalResultBeforeDeferredRereadPreservesTheNextSilentBudget(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprintf("before-first-read=%t", before), func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			if !before {
				h.advance(0)
				h.advance(testProbe)
			}
			h.must(r)
			h.advance(0)
			if s.reads != 1 || h.m.rereadOwed != "" {
				t.Fatalf("successful deferred reads=%d, owed=%q", s.reads, h.m.rereadOwed)
			}
			wantResultCheckpoint(t, h, r, false)
			h.advance(testProbe)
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

func TestTerminalCheckpointSurvivesARefusedCleanContinuation(t *testing.T) {
	h := workingClaim(t)
	r := StreamPromptResult{Claim: h.token, DeliveryID: h.pending().ID, SendID: h.prompts()[0].SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.store.fail("RetireDelivery", checkRefusal())
	if err := h.handle(r); err == nil {
		t.Fatal("the retirement continuation was not refused")
	}
	if d := h.store.load(h.token).Pending; d == nil || !d.Ran || !d.IssuedSends[0].ResultApplied {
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
	h := workingClaim(t)
	sent := h.prompts()[0]
	h.store.fail("PutClaim", errBoom)
	r := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted}
	if err := h.handle(r); !errors.Is(err, errBoom) {
		t.Fatalf("terminal checkpoint returned %v, want its transient failure", err)
	}
	_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
	h.store.fail("PutClaim", nil)
	h.advance(testProbe)
	if c := h.claim(); c.State != StateIdle || c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("owed result lost the later turn end: %+v", c)
	}
}

func TestAHeldAskedSuspensionKeepsItsDeadlineAcrossResultCheckpointRefusal(t *testing.T) {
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
	h.must(r)
	h.advance(0)
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Asked: true}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("working suspension returned %v, want the normal held suspension", err)
	}
	deadline := h.m.held.Deadline
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	h.advance(testProbe)
	if h.m.held == nil || !h.m.held.Deadline.Equal(deadline) || h.m.held.By != SuspendedByOperator {
		t.Fatalf("checkpoint refusal lost the accepted suspension: %+v", h.m.held)
	}
	s.full = nil
	h.advance(testProbe)
	h.wantState(StateSuspended)
	h.wantPrompts(3)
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
