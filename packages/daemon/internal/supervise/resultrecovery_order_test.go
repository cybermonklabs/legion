package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type resultRetirementStore struct {
	*resultCheckpointStore
	refused int
}

func (s *resultRetirementStore) RetireDelivery(context.Context, Claim, string) (bool, error) {
	s.refused++
	return false, checkRefusal()
}

func TestAnOlderProviderRetryPreservesANewerConfirmedDelivery(t *testing.T) {
	h, s, first, second := ownershipWorkingResults(t)
	confirmed := 0
	h.m.deps.TaskConfirmed = func(Claim) { confirmed++ }
	first.Error, first.HTTPStatus = "overloaded", 529
	refused := 0
	s.full = func(c Claim, d Delivery) error {
		if c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 {
			refused++
			return checkRefusal()
		}
		return nil
	}
	if err := h.handle(first); err == nil {
		t.Fatal("setup: A's ordinary retry checkpoint was not refused")
	}
	c := h.store.load(h.token)
	if refused != 1 || s.reads != 1 || c.ProviderErrorRun != 0 || c.Pending == nil || c.Pending.ProviderErrorRetries != 0 {
		t.Fatalf("setup: A refused=%d reads=%d claim=%+v, want its retry uncommitted", refused, s.reads, c)
	}
	s.full = nil
	h.advance(testProbe)
	h.must(second)
	c = h.store.load(h.token)
	if c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || !c.Pending.Ran || confirmed != 1 {
		t.Fatalf("setup: B did not commit confirmation and Ran: confirmed=%d pending=%+v", confirmed, c.Pending)
	}
	at, prompts := c.Pending.ConfirmedAt, len(h.prompts())
	h.store.fail("PutClaim", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: the told mark did not leave unread recovery: %v", err)
	}
	h.store.fail("PutClaim", nil)
	h.must(first)
	s.read = nil
	h.advance(0)
	h.advance(testProbe)
	c = h.store.load(h.token)
	if c.Pending == nil || !c.Pending.ConfirmedAt.Equal(at) || !c.Pending.Ran || c.ProviderErrorRun != 0 || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("older retry took back B's successful delivery: run=%d pending=%+v, want confirmed/Ran with run/retries 0/1", c.ProviderErrorRun, c.Pending)
	}
	if _, armed := h.m.timers[TimerPromptRetry]; armed || len(h.prompts()) != prompts || confirmed != 1 {
		t.Fatalf("older retry scheduled another send or repeated confirmation: armed=%t prompts=%d->%d confirmed=%d", armed, prompts, len(h.prompts()), confirmed)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if c := h.store.load(h.token); c.Pending != nil {
		t.Fatalf("B's successful delivery did not retire at its turn end: %+v", c.Pending)
	}
}

func TestAnUncommittedCombinedResetCannotSupersedeAnOlderProviderResult(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprintf("unknown-commit=%t", unknown), func(t *testing.T) {
			h, s, first, second := ownershipWorkingResults(t)
			first.Error, first.HTTPStatus = "overloaded", 529
			refused := 0
			s.full = func(c Claim, d Delivery) error {
				if c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 {
					refused++
					return checkRefusal()
				}
				return nil
			}
			if err := h.handle(first); err == nil || refused != 1 || s.reads != 1 {
				t.Fatalf("setup: A's retry was not refused and rebuilt: refused=%d reads=%d err=%v", refused, s.reads, err)
			}
			h.advance(testProbe)
			attempted := 0
			s.full = func(c Claim, d Delivery) error {
				if c.ProviderErrorRun == 0 && !d.ConfirmedAt.IsZero() {
					attempted++
				}
				if unknown {
					return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom)
				}
				return errBoom
			}
			if err := h.handle(second); err == nil || attempted == 0 {
				t.Fatalf("setup: B did not attempt its uncommitted combined reset/confirmation: attempts=%d err=%v", attempted, err)
			}
			c := h.store.load(h.token)
			if c.ProviderErrorRun != 0 || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran || c.Pending.ProviderErrorRetries != 0 {
				t.Fatalf("setup: B's combined payload unexpectedly committed: %+v", c)
			}
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			s.read = func() (bool, error) { return false, errBoom }
			if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
				t.Fatalf("setup: B's repair did not leave unread recovery: %v", err)
			}
			h.must(first)
			s.full, s.read = nil, nil
			h.advance(2 * testProbe)
			c = h.store.load(h.token)
			if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("uncommitted combined reset credited supersession: run=%d pending=%+v, want run/retries 1/1", c.ProviderErrorRun, c.Pending)
			}
		})
	}
}

func TestAPromotedOrdinaryProviderCheckpointPreservesLaterSilence(t *testing.T) {
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
	first := h.prompts()[0]
	h.openUpdate(testRound, testReasons)
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	attempted := 0
	s.full = func(c Claim, d Delivery) error {
		if c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 {
			attempted++
		}
		return errBoom
	}
	r := StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID,
		AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
	if err := h.handle(r); !errors.Is(err, errBoom) || attempted == 0 {
		t.Fatalf("setup: A did not leave its ordinary provider checkpoint owed: attempts=%d err=%v", attempted, err)
	}
	s.full = nil
	h.must(h.sweepEvent())
	c := h.store.load(h.token)
	if c.ProviderErrorRun != 1 || c.Budgets.PromptFailures != 0 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("setup: A's ordinary repair did not commit silence/run/retries 0/1/1: %+v", c)
	}
	got := h.prompts()
	if len(got) != 2 || got[1].SendID == first.SendID {
		t.Fatalf("setup: the alive observation did not issue distinct send B: %+v", got)
	}
	h.advance(testRPC)
	if c := h.store.load(h.token); c.Budgets.PromptFailures != 1 {
		t.Fatalf("setup: B did not commit a genuine silent failure: %+v", c.Budgets)
	}
	h.store.fail("PutClaim", checkRefusal())
	s.read = func() (bool, error) { return false, errBoom }
	if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: the told mark did not leave unread recovery: %v", err)
	}
	h.store.fail("PutClaim", nil)
	h.must(r)
	s.read = nil
	h.advance(2 * testProbe)
	if c := h.store.load(h.token); c.Budgets.PromptFailures != 1 {
		t.Fatalf("promoted ordinary provider result erased B's genuine silence: PromptFailures=%d, want 1", c.Budgets.PromptFailures)
	}
}

func TestAResultTakebackOverStoredConfirmationMustCommitBeforeStop(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State, c.Pending.ConfirmedAt, c.Pending.Ran = StateWorking, h.clock.Now(), true
	if _, err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
		t.Fatal(err)
	}
	r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
	h.must(r)
	attempted := 0
	s.full = func(c Claim, d Delivery) error {
		if c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 && d.ConfirmedAt.IsZero() {
			attempted++
		}
		return errBoom
	}
	h.advance(0)
	c = h.store.load(h.token)
	if attempted != 1 || !h.pending().ConfirmedAt.IsZero() || c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || h.m.owedWrite == nil {
		t.Fatalf("setup: takeback did not remain live-only over stored confirmation: attempts=%d live=%+v stored=%+v", attempted, h.pending(), c.Pending)
	}
	stops := len(h.calls("Stop"))
	fullRefusals, deliveryRefusals := 0, 0
	s.full = func(Claim, Delivery) error { fullRefusals++; return checkRefusal() }
	s.delivery = func(Delivery) error { deliveryRefusals++; return checkRefusal() }
	request := RequestEnd{Claim: h.token, CutsTurn: true, ProjectRelease: true}
	if err := h.handle(request); err == nil {
		t.Fatal("the refused durable takeback answered success")
	}
	if fullRefusals+deliveryRefusals == 0 {
		t.Error("RequestEnd never attempted its required durable interruption write")
	}
	if len(h.calls("Stop")) != stops {
		t.Error("runtime Stop ran before the speculative takeback of stored confirmation committed")
	}
	if c := h.store.load(h.token); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.Pending.Interrupted {
		t.Fatalf("setup: the refused interruption changed storage: %+v", c.Pending)
	}
	s.full, s.delivery = nil, nil
	h.must(request)
	c = h.store.load(h.token)
	if c.State != StateQueued || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || !c.Pending.Interrupted || c.Pending.Ran {
		t.Fatalf("accepted cut did not durably interrupt the stored task: %+v", c)
	}
}

func TestAnActionableTurnEndSurvivesUnreadRecovery(t *testing.T) {
	for _, failedRead := range []bool{false, true} {
		for _, invoked := range []bool{false, true} {
			t.Run(fmt.Sprintf("failed-read=%t/invoked=%t", failedRead, invoked), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				c := h.store.load(h.token)
				c.State = StateWorking
				c.LastTurnStart = h.clock.Now().Add(-time.Second)
				c.Budgets.Deaths = 2
				c.SessionRun.Ends, c.SessionRun.Endings, c.SessionRun.TurnFinished = 2, []string{"first", "second"}, false
				if _, err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
					t.Fatal(err)
				}
				if invoked {
					r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
				} else {
					r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
				}
				h.must(r)
				if failedRead {
					s.read = func() (bool, error) { return false, errBoom }
					h.advance(0)
					if s.reads != 1 || h.m.rereadOwed == "" {
						t.Fatalf("setup: the first reread did not fail: reads=%d unread=%q", s.reads, h.m.rereadOwed)
					}
				}
				if h.m.rereadOwed == "" || len(h.m.resultReceipts) != 1 {
					t.Fatalf("setup: no unread result receipt: unread=%q receipts=%d", h.m.rereadOwed, len(h.m.resultReceipts))
				}
				ended := h.clock.Now()
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				s.read = nil
				h.advance(0)
				h.advance(2 * testProbe)
				c = h.store.load(h.token)
				if c.State == StateWorking || !c.LastTurnEnd.Equal(ended) {
					t.Fatalf("actionable unread turn end was lost: state=%s LastTurnEnd=%s, want %s", c.State, c.LastTurnEnd, ended)
				}
				if c.Budgets.Deaths != 0 || c.SessionRun.Ends != 0 || len(c.SessionRun.Endings) != 0 || !c.SessionRun.TurnFinished {
					t.Fatalf("replayed turn end omitted normal death/session-run resets: deaths=%d run=%+v", c.Budgets.Deaths, c.SessionRun)
				}
				if invoked {
					if c.Pending != nil {
						t.Fatalf("the ended clean result did not retire: %+v", c.Pending)
					}
				} else if got := h.prompts(); len(got) != 4 || got[3].SendID == r.SendID {
					t.Fatalf("the ended busy result did not issue a distinct resend: %+v", got)
				}
			})
		}
	}
}

func TestAnUnfinishedOrdinaryResultKeepsAnUnreadTurnEnd(t *testing.T) {
	for _, replayFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("replay-before-end=%t", replayFirst), func(t *testing.T) {
			replay := "after-end"
			if replayFirst {
				replay = "before-end"
			}
			unfinishedOrdinaryTurnEnd(t, replay)
		})
	}
}

func TestAnOrdinaryDuplicateKeepsItsCapturedTurnEndAfterCooldown(t *testing.T) {
	unfinishedOrdinaryTurnEnd(t, "after-cooldown")
}

func unfinishedOrdinaryTurnEnd(t *testing.T, replay string) {
	t.Helper()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
	sent := h.prompts()[0]
	h.openUpdate(testRound, testReasons)
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	c := h.store.load(h.token)
	c.State, c.LastTurnStart, c.Budgets.Deaths = StateWorking, h.clock.Now(), 2
	c.SessionRun.Ends, c.SessionRun.Endings, c.SessionRun.TurnFinished = 2, []string{"first", "second"}, false
	if _, err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	h.m.mu.Lock()
	h.m.claim.State, h.m.claim.LastTurnStart, h.m.claim.Budgets.Deaths = c.State, c.LastTurnStart, c.Budgets.Deaths
	h.m.claim.SessionRun = c.SessionRun
	h.m.publish()
	h.m.unlock()
	h.conn.SetStreaming(true)
	r := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(r); err == nil || h.m.rereadOwed == "" || len(h.m.unfinishedResults) != 1 {
		t.Fatalf("setup: ordinary result is not unfinished and unread: err=%v unread=%q unfinished=%d", err, h.m.rereadOwed, len(h.m.unfinishedResults))
	}
	if replay == "before-end" {
		h.must(r)
	}
	h.clock.Advance(time.Second)
	ended := h.clock.Now()
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	s.full, s.read = nil, nil
	if replay == "after-end" {
		h.must(r)
	}
	h.advance(testProbe)
	h.advance(2 * testProbe)
	if replay == "after-cooldown" {
		h.must(r)
		h.advance(2 * testProbe)
	}
	c = h.store.load(h.token)
	if c.State == StateWorking || !c.LastTurnEnd.Equal(ended) || c.Budgets.Deaths != 0 || c.Pending != nil {
		t.Fatalf("unfinished ordinary result lost its unread end: state=%s end=%s deaths=%d pending=%+v, want end=%s", c.State, c.LastTurnEnd, c.Budgets.Deaths, c.Pending, ended)
	}
	if c.SessionRun.Ends != 0 || len(c.SessionRun.Endings) != 0 || !c.SessionRun.TurnFinished {
		t.Fatalf("unfinished ordinary result lost its end bookkeeping: %+v", c.SessionRun)
	}
}

func TestAReplayedTurnEndRestoresNormalBookkeepingAfterRefusal(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	c := h.store.load(h.token)
	c.State, c.Budgets.Deaths = StateWorking, 2
	c.SessionRun.Ends, c.SessionRun.Endings, c.SessionRun.TurnFinished = 2, []string{"first", "second"}, false
	if _, err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
		t.Fatal(err)
	}
	r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
	h.must(r)
	h.advance(0)
	refused := 0
	s.full = func(Claim, Delivery) error { refused++; return checkRefusal() }
	ended := h.clock.Now()
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errWritesWait) {
		t.Fatalf("setup: the turn end did not leave its bookkeeping write owed during cooldown: %v", err)
	}
	h.advance(testProbe)
	if refused == 0 || s.reads < 2 {
		t.Fatalf("setup: the owed turn-end repair was not refused and rebuilt: refusals=%d reads=%d", refused, s.reads)
	}
	if c := h.store.load(h.token); c.Budgets.Deaths != 2 || c.SessionRun.Ends != 2 {
		t.Fatalf("setup: the refused end unexpectedly stored its resets: %+v", c)
	}
	s.full = nil
	h.advance(2 * testProbe)
	c = h.store.load(h.token)
	if c.State == StateWorking || !c.LastTurnEnd.Equal(ended) {
		t.Fatalf("the refused end was not replayed: state=%s LastTurnEnd=%s, want %s", c.State, c.LastTurnEnd, ended)
	}
	if c.Budgets.Deaths != 0 || c.SessionRun.Ends != 0 || len(c.SessionRun.Endings) != 0 || !c.SessionRun.TurnFinished {
		t.Fatalf("replayed turn end omitted normal death/session-run resets: deaths=%d run=%+v", c.Budgets.Deaths, c.SessionRun)
	}
}

func TestANonReleaseEndRetiresItsPhaseTaskAfterRetainedAccounting(t *testing.T) {
	for _, pause := range []bool{false, true} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("pause=%t/retirement-refused=%t", pause, refused), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				h.must(r)
				h.advance(0)
				c := h.store.load(h.token)
				if c.State != StateReady || c.Pending == nil || c.Pending.Phase == "" || c.Pending.AnsweredFailures != 1 || !h.m.hasPromptResults() {
					t.Fatalf("setup: no Ready phase task with retained no-turn accounting: %+v", c)
				}
				request := RequestEnd{Claim: h.token, Reason: "the workflow paused"}
				if pause {
					flag := &pauseFlag{}
					flag.set(7)
					h.m.deps.Paused = flag.Paused
					request.Pause = 7
				}
				retirements := &resultRetirementStore{resultCheckpointStore: s}
				if refused {
					h.m.deps.Store = retirements
				}
				err := h.handle(request)
				if refused {
					if retirements.refused == 0 {
						t.Error("the accepted non-release end never attempted its phase-task retirement")
					}
					if err == nil {
						t.Fatal("the accepted non-release end returned success without surfacing its refused phase-task retirement")
					}
					h.m.deps.Store = s
					h.advance(2 * testProbe)
				} else if err != nil {
					t.Fatal(err)
				}
				c = h.store.load(h.token)
				_, stored := h.store.delivery(h.token)
				if c.State != StateQueued || c.Pending != nil || h.claim().Pending != nil || stored || c.Budgets.PromptFailures != 0 {
					t.Fatalf("accepted non-release end left its phase task unretired after accounting: stored=%t claim=%+v live=%+v", stored, c, h.claim().Pending)
				}
				if len(h.prompts()) != 3 {
					t.Fatalf("accepted end ran the retained result's resend continuation: %+v", h.prompts())
				}
				if !slices.ContainsFunc(h.m.resultReceipts, func(r *promptResultReceipt) bool { return r.operator }) || s.checkpoints == 0 {
					t.Fatal("the end lost the accepted result's accounting ownership")
				}
			})
		}
	}
}
