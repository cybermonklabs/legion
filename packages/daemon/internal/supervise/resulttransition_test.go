package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestAPromotedCheckpointKeepsPendingNotificationsAcrossActualRefusal(t *testing.T) {
	for _, provider := range []bool{false, true} {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("provider=%t/lost-reply=%t", provider, lost), func(t *testing.T) {
				h, s, r, _ := ownershipWorkingResults(t)
				told := 0
				h.m.deps.TaskConfirmed = func(Claim) { told++ }
				if provider {
					h.m.deps.TaskConfirmed = nil
					for sequence := uint64(1); sequence <= 5; sequence++ {
						h.pluginTurn(sequence, true, 529)
					}
					r.Error, r.HTTPStatus = "overloaded", 529
				}
				s.full = func(Claim, Delivery) error { return errBoom }
				if err := h.handle(r); !errors.Is(err, errBoom) {
					t.Fatalf("ordinary result returned %v, want its unfinished write", err)
				}
				s.full = func(Claim, Delivery) error { return checkRefusal() }
				s.read = func() (bool, error) { return false, errBoom }
				if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
					t.Fatalf("ordinary repair returned %v with unread=%q", err, h.m.rereadOwed)
				}
				h.must(r)
				if provider {
					h.m.deps.ProviderErrorRunReached = func(Claim, string) { told++ }
				}
				attempts, refusedClaims := 0, 0
				s.full = func(c Claim, d Delivery) error {
					attempts++
					if attempts != 1 {
						return checkRefusal()
					}
					if lost {
						if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
							t.Fatal(err)
						}
						return errBoom
					}
					return nil
				}
				s.read = nil
				h.advance(testProbe)
				c := h.store.load(h.token)
				if c.Pending == nil || told != 0 || provider && c.ProviderErrorRun != 6 ||
					!provider && (c.Pending.ConfirmedAt.IsZero() || !c.Pending.Ran) {
					t.Fatalf("promoted checkpoint did not precede its notification: told=%d claim=%+v pending=%+v", told, c, c.Pending)
				}
				s.putClaim = func(Claim) error { refusedClaims++; return checkRefusal() }
				_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
				reads := s.reads
				h.advance(testProbe)
				if s.reads <= reads || attempts < 2 && refusedClaims == 0 || told != 0 {
					t.Fatalf("the intervening repair was not refused and reread before notification: attempts=%d claim-refusals=%d reads=%d->%d told=%d", attempts, refusedClaims, reads, s.reads, told)
				}
				s.full, s.putClaim = nil, nil
				h.advance(2 * testProbe)
				if told != 1 {
					t.Fatalf("committed promoted notification ran %d times after an actual refused repair, want 1", told)
				}
				h.must(r)
				if told != 1 {
					t.Fatalf("completed promoted notification repeated: %d", told)
				}
			})
		}
	}
}

func TestAResultDoesNotTreatASpeculativeZeroAsAStoredReset(t *testing.T) {
	for _, provider := range []bool{false, true} {
		t.Run(fmt.Sprintf("provider-reset=%t", provider), func(t *testing.T) {
			var h *harness
			var s *resultCheckpointStore
			var r StreamPromptResult
			if provider {
				var first StreamPromptResult
				h, s, first, r = ownershipWorkingResults(t)
				for sequence := uint64(1); sequence <= 5; sequence++ {
					h.pluginTurn(sequence, true, 529)
				}
				h.store.fail("PutClaim", errBoom)
				s.full = func(Claim, Delivery) error { return errBoom }
				if err := h.handle(first); !errors.Is(err, errBoom) {
					t.Fatalf("first reset returned %v", err)
				}
				if c := h.store.load(h.token); c.ProviderErrorRun != 5 || h.claim().ProviderErrorRun != 0 {
					t.Fatalf("setup needs stored/live provider runs 5/0: stored=%d live=%d", c.ProviderErrorRun, h.claim().ProviderErrorRun)
				}
			} else {
				h, s, r = resultRecoveryHarness(t)
				h.advance(0)
				h.advance(testProbe)
				s.full = func(Claim, Delivery) error { return errBoom }
				if err := h.handle(StreamTurnStart{Claim: h.token, DeliveryID: r.DeliveryID}); !errors.Is(err, errBoom) {
					t.Fatalf("speculative turn confirmation returned %v", err)
				}
				if c := h.store.load(h.token); c.Budgets.PromptFailures != 2 || h.claim().Budgets.PromptFailures != 0 {
					t.Fatalf("setup needs stored/live silence 2/0: stored=%+v live=%+v", c.Budgets, h.claim().Budgets)
				}
				r.AgentInvoked, r.Error, r.HTTPStatus = true, "overloaded", 529
			}
			if err := h.handle(r); !errors.Is(err, errBoom) {
				t.Fatalf("second origin returned %v, want its uncommitted checkpoint", err)
			}
			h.store.fail("PutClaim", nil)
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			s.read = func() (bool, error) { return false, errBoom }
			if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
				t.Fatalf("repair returned %v with unread=%q", err, h.m.rereadOwed)
			}
			h.must(r)
			s.full, s.read = nil, nil
			h.advance(2 * testProbe)
			c := h.store.load(h.token)
			if provider {
				if c.ProviderErrorRun != 0 {
					t.Fatalf("uncommitted live reset hid stored provider run %d, want 0", c.ProviderErrorRun)
				}
			} else if c.Budgets.PromptFailures != 0 {
				t.Fatalf("uncommitted live reset hid stored silence %d, want 0", c.Budgets.PromptFailures)
			}
		})
	}
}

func TestATakebackDoesNotCommitAnotherOriginsProvisionalConfirmation(t *testing.T) {
	h, s, first, second := ownershipWorkingResults(t)
	confirmed := 0
	h.m.deps.TaskConfirmed = func(Claim) { confirmed++ }
	s.full = func(Claim, Delivery) error { return errBoom }
	if err := h.handle(first); !errors.Is(err, errBoom) {
		t.Fatalf("A's confirmation returned %v", err)
	}
	if h.pending().ConfirmedAt.IsZero() || !h.store.load(h.token).Pending.ConfirmedAt.IsZero() {
		t.Fatal("setup needs A's confirmation only in memory")
	}
	s.full = func(_ Claim, d Delivery) error {
		if !d.ConfirmedAt.IsZero() {
			return errBoom
		}
		return nil
	}
	second.Error, second.HTTPStatus = "overloaded", 529
	h.must(second)
	if c := h.store.load(h.token); c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.Pending.ProviderErrorRetries != 1 || confirmed != 0 {
		t.Fatalf("B did not commit its unconfirmed retry: confirmed=%d pending=%+v", confirmed, c.Pending)
	}
	s.full = nil
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.advance(promptRetryFirst)
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: first.DeliveryID})
	if confirmed != 1 || h.store.load(h.token).Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the later turn did not independently confirm once: %d", confirmed)
	}
	h.store.fail("PutClaim", checkRefusal())
	if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil {
		t.Fatalf("later told mark was not refused: told=%t err=%v", told, err)
	}
	h.store.fail("PutClaim", nil)
	h.must(first)
	h.advance(0)
	h.advance(testProbe)
	if confirmed != 1 {
		t.Fatalf("A borrowed the takeback's write and repeated TaskConfirmed: %d", confirmed)
	}
}

func TestACommitStatusRefusalPreservesEveryOriginBeforeFallback(t *testing.T) {
	for _, outer := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker-event-transaction=%t", outer), func(t *testing.T) {
			h, s, first := resultRecoveryHarness(t)
			h.advance(0)
			h.advance(testProbe)
			first.AgentInvoked, first.Error, first.HTTPStatus = true, "overloaded", 529
			second := first
			second.SendID = h.prompts()[0].SendID
			s.full = func(Claim, Delivery) error { return errBoom }
			if err := h.handle(first); !errors.Is(err, errBoom) {
				t.Fatalf("A returned %v", err)
			}
			unknown := errors.Join(pg.ErrCommitOutcomeUnknown, errBoom, &pgconn.PgError{Code: "42501", Severity: "ERROR", Message: "status query refused"})
			committed, outerLost, refused := false, false, 0
			s.full = func(c Claim, d Delivery) error {
				if c.ProviderErrorRun != 2 || d.ProviderErrorRetries != 2 {
					return errBoom
				}
				if committed {
					refused++
					return checkRefusal()
				}
				if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
					t.Fatal(err)
				}
				committed = true
				if outer {
					return nil
				}
				return unknown
			}
			if outer {
				s.delivery = func(Delivery) error {
					h.m.owedEvents = []owedEvent{{event: workerevent.Event{ID: "owed-result-provenance"}, decided: true, at: h.clock.Now()}}
					s.delivery = nil
					return nil
				}
				h.m.deps.WorkerEventsWith = func(ctx context.Context, _ []workerevent.Event, write func(context.Context) error) error {
					if outerLost {
						return write(ctx)
					}
					err := write(ctx)
					if !committed {
						return err
					}
					outerLost = true
					return unknown
				}
			}
			s.read = func() (bool, error) { return false, errBoom }
			if err := h.handle(second); err == nil || h.m.rereadOwed == "" || !committed {
				t.Fatalf("B did not lose its committed 2/2 reply into unread recovery: committed=%t unread=%q err=%v", committed, h.m.rereadOwed, err)
			}
			if outer && (!outerLost || refused == 0) {
				t.Fatalf("outer transaction did not reach its refused fallback: unknown=%t refused=%d", outerLost, refused)
			}
			h.must(first)
			s.full, s.read, h.m.deps.WorkerEventsWith = nil, nil, nil
			h.advance(2 * testProbe)
			c := h.store.load(h.token)
			if c.Pending == nil || c.ProviderErrorRun != 2 || c.Pending.ProviderErrorRetries != 2 {
				t.Fatalf("status-query refusal discarded A's combined committed stages: run=%d pending=%+v, want 2/2", c.ProviderErrorRun, c.Pending)
			}
		})
	}
}

func TestABusyRejectionSurvivesEverySynchronousRebuildDuringCooldown(t *testing.T) {
	busyRejectionCooldown(t, false)
}

func TestAMatchingEndResendsWithoutAnotherObservationAfterCooldown(t *testing.T) {
	busyRejectionCooldown(t, true)
}

func busyRejectionCooldown(t *testing.T, endDuringCooldown bool) {
	t.Helper()
	for _, firstCheckpoint := range []bool{false, true} {
		t.Run(fmt.Sprintf("first-checkpoint-refused=%t", firstCheckpoint), func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			sent := h.prompts()[0]
			h.openUpdate(testRound, testReasons)
			s := &resultCheckpointStore{memStore: h.store}
			h.m.deps.Store = s
			h.store.fail("PutClaim", checkRefusal())
			if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
				t.Fatal("setup: told mark was not refused")
			}
			h.store.fail("PutClaim", nil)
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID, Outcome: runtime.OutcomeAgentBusy, Error: busyWords})
			if firstCheckpoint {
				s.full = func(Claim, Delivery) error { return checkRefusal() }
			}
			h.advance(0)
			if !firstCheckpoint {
				s.putClaim = func(Claim) error { return checkRefusal() }
				h.advance(testProbe)
			}
			if s.reads < 2 || h.state() != StateReady {
				t.Fatalf("setup: synchronous rebuild reads=%d state=%s", s.reads, h.state())
			}
			if err := h.handleQuiet(StreamTurnStart{Claim: h.token}); err != nil && !errors.Is(err, errWritesWait) {
				t.Fatal(err)
			}
			if !h.pending().ConfirmedAt.IsZero() {
				t.Fatal("an unlabelled turn took the rejected task before the rebuild cooldown ended")
			}
			if endDuringCooldown {
				if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil && !errors.Is(err, errWritesWait) {
					t.Fatal(err)
				}
			}
			s.full, s.putClaim = nil, nil
			h.advance(testProbe)
			if !endDuringCooldown {
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
			}
			got := h.prompts()
			if len(got) != 2 || got[1].SendID == sent.SendID || !h.store.load(h.token).Pending.ConfirmedAt.IsZero() {
				t.Fatalf("the unrelated turn did not leave a distinct unconfirmed resend: %+v", got)
			}
		})
	}
}

func TestAFullHistoryKeepsAnIssuedResultWaitingAcrossTheReread(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered-after-cap=%t", late), func(t *testing.T) {
			h := readyHarness(t)
			h.openUpdate(testRound, testReasons)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			h.conn.FailPrompt(promptRefusal(agentRefusal))
			for range maxIssuedSends - 2 {
				h.observe(runtime.Alive)
			}
			sent := h.wantPrompts(maxIssuedSends)
			old := sent[1]
			s := &resultCheckpointStore{memStore: h.store}
			h.m.deps.Store = s
			committed := false
			s.delivery = func(d Delivery) error {
				if !committed {
					if err := s.memStore.PutDelivery(h.ctx, h.token, d); err != nil {
						t.Fatal(err)
					}
					committed = true
					return errBoom
				}
				return nil
			}
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			s.read = func() (bool, error) { return false, errBoom }
			if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
				t.Fatalf("lost send-33 record did not leave unread recovery: %v", err)
			}
			if c := h.store.load(h.token); !committed || c.Pending == nil || c.Pending.IssuedSends[0].Request != old.SendID || len(h.prompts()) != maxIssuedSends {
				t.Fatalf("setup: lost record did not leave stored 2..33 and live 1..32: committed=%t pending=%+v", committed, c.Pending)
			}
			r := StreamPromptResult{Claim: h.token, DeliveryID: old.DeliveryID, SendID: old.SendID, AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
			h.m.mu.Lock()
			var done <-chan error
			s.full, s.delivery, s.read = nil, nil, nil
			if late {
				published := h.m.view.Load()
				h.m.reread(h.ctx, "PutClaimAndDelivery")
				if h.m.issuedAt(old.DeliveryID, old.SendID) >= 0 {
					t.Fatal("setup: the late arrival's issued identity survived the first cap")
				}
				h.m.view.Store(published)
				done = waitForResultMutex(t, h, r)
				h.m.publish()
			} else {
				done = waitForResultMutex(t, h, r)
				h.m.reread(h.ctx, "PutClaimAndDelivery")
			}
			h.m.unlock()
			if err := testwait.Receive(t, "the old issued result after the successful reread", done); err != nil {
				t.Fatal(err)
			}
			h.advance(testProbe)
			c := h.store.load(h.token)
			if c.Pending == nil || c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 || c.Budgets.PromptFailures != 0 {
				t.Fatalf("history capping discarded a valid waiting arrival: run=%d budgets=%+v pending=%+v", c.ProviderErrorRun, c.Budgets, c.Pending)
			}
			if len(c.Pending.IssuedSends) > maxIssuedSends || !slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool {
				return s.Request == old.SendID && s.ResultApplied
			}) {
				t.Fatalf("the admitted result did not retain a bounded durable terminal identity: %+v", c.Pending.IssuedSends)
			}
		})
	}
}

func TestAFullCheckpointedHistoryNeverTransmitsAnUnrecordedNextSend(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("uncommitted-checkpoint=%t", lost), func(t *testing.T) {
			h := readyHarness(t)
			h.conn.FailPrompt(promptRefusal(agentRefusal))
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			for range maxIssuedSends - 1 {
				h.observe(runtime.Alive)
			}
			sent := h.wantPrompts(maxIssuedSends)
			h.conn.FailPrompt(nil)
			h.openUpdate(testRound, testReasons)
			h.store.fail("PutClaim", checkRefusal())
			if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
				t.Fatal("setup: told mark was not refused")
			}
			h.store.fail("PutClaim", nil)
			s := &resultCheckpointStore{memStore: h.store}
			h.m.deps.Store = s
			attempts := 0
			if lost {
				s.full = func(Claim, Delivery) error {
					attempts++
					switch attempts {
					case 1:
						return errBoom
					case 2:
						return checkRefusal()
					}
					return nil
				}
			}
			for _, send := range sent {
				h.must(StreamPromptResult{Claim: h.token, DeliveryID: send.DeliveryID, SendID: send.SendID, Outcome: runtime.OutcomeNoTurnRun, Error: agentRefusal})
			}
			h.advance(0)
			if lost {
				h.advance(2 * testProbe)
				c := h.store.load(h.token)
				if attempts < 3 || c.Pending == nil || !slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool {
					return s.Request == sent[len(sent)-1].SendID && s.ResultApplied
				}) {
					t.Fatalf("unchanged answered accounting substituted for the raw keyed terminal mark: attempts=%d pending=%+v", attempts, c.Pending)
				}
			}
			_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
			h.advance(testProbe)
			got := h.prompts()
			if len(got) <= maxIssuedSends {
				t.Fatalf("completed history did not release room for a next send: prompts=%d", len(got))
			}
			next := got[len(got)-1]
			c := h.store.load(h.token)
			if c.Pending == nil || len(c.Pending.IssuedSends) > maxIssuedSends {
				t.Fatalf("new sends did not retain bounded durable issuance: %+v", c.Pending)
			}
			for _, transmitted := range got[maxIssuedSends:] {
				if !slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == transmitted.SendID }) {
					t.Fatalf("the transmitted send %s has no durable issuance: %+v", transmitted.SendID, c.Pending.IssuedSends)
				}
			}
			h.store.fail("PutClaim", checkRefusal())
			if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil {
				t.Fatal("setup: the next result did not enter unread recovery")
			}
			h.store.fail("PutClaim", nil)
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: next.DeliveryID, SendID: next.SendID, AgentInvoked: true, Error: "overloaded", HTTPStatus: 529})
			h.advance(0)
			h.advance(testProbe)
			if c := h.store.load(h.token); c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("the next actually issued result was discarded: run=%d pending=%+v", c.ProviderErrorRun, c.Pending)
			}
		})
	}
}

func TestARequestEndOwnsAResultOnlyAfterItsRuntimeActionSucceeds(t *testing.T) {
	for _, action := range []string{"accepted", "runtime-refused", "pause-ended", "pause-ends-during-stop", "turn-kept"} {
		t.Run(action, func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			if action == "turn-kept" {
				c := h.store.load(h.token)
				c.State = StateWorking
				if _, err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
					t.Fatal(err)
				}
			}
			r.AgentInvoked, r.Error, r.HTTPStatus = true, "invalid request", 400
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			h.must(r)
			h.advance(0)
			s.full = nil
			defer func() { h.m.deps.Runtime = h.rt }()
			request := RequestEnd{Claim: h.token, Reason: "the workflow ended", ProjectRelease: true}
			switch action {
			case "runtime-refused":
				h.rt.FailStop(errBoom)
			case "pause-ended":
				request.Pause = 7
			}
			if action == "pause-ends-during-stop" {
				flag := &pauseFlag{}
				flag.set(7)
				h.m.deps.Paused = flag.Paused
				request.Pause = 7
				gate := &gatedRuntime{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
				h.m.deps.Runtime = gate
				done := make(chan error, 1)
				go func() { done <- h.m.Handle(h.ctx, request) }()
				testwait.Receive(t, "the validated pause's Stop", gate.entered)
				flag.set(0)
				close(gate.release)
				if err := testwait.Receive(t, "the stop after the pause ended", done); err != nil && !errors.Is(err, errWritesWait) {
					t.Fatal(err)
				}
				h.advance(2 * testProbe)
				c := h.store.load(h.token)
				if c.State != StateQueued || c.Pending == nil || c.ProviderErrorRun != 1 || c.Budgets.PromptFailures != 0 ||
					c.FailureCause != "" || len(h.prompts()) != 3 {
					t.Fatalf("the pause that ended during Stop lost its accepted accounting or ran its continuation: %+v", c)
				}
				return
			}
			err := h.handle(request)
			if action == "accepted" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("the rejected end answered success")
			}
			h.rt.FailStop(nil)
			h.advance(2 * testProbe)
			c := h.store.load(h.token)
			if action == "accepted" {
				if c.State != StateQueued || c.FailureCause != "" || c.ProviderErrorRun != 1 || c.Pending == nil {
					t.Fatalf("accepted RequestEnd did not retain accounting and suppress the failure continuation: %+v", c)
				}
			} else if c.State != StateFailed || c.FailureCause != CauseProviderError {
				t.Fatalf("unaccepted RequestEnd suppressed the permanent result: state=%s cause=%s", c.State, c.FailureCause)
			}
		})
	}
}

func TestARequestEndDurablyInterruptsACommittedConfirmationBeforeStopping(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprintf("unknown-confirmation=%t", unknown), func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			c := h.store.load(h.token)
			c.State = StateWorking
			if _, err := h.store.PutClaim(h.ctx, StoredClaim(c)); err != nil {
				t.Fatal(err)
			}
			r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
			confirmed := 0
			h.m.deps.TaskConfirmed = func(Claim) { confirmed++ }
			h.must(r)
			if unknown {
				s.full = func(c Claim, d Delivery) error {
					if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
						t.Fatal(err)
					}
					return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom)
				}
			}
			h.advance(0)
			if c := h.store.load(h.token); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || !c.Pending.Ran || confirmed != 0 {
				t.Fatalf("setup: committed confirmation did not precede its callback: told=%d pending=%+v", confirmed, c.Pending)
			}
			stops := len(h.calls("Stop"))
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			s.delivery = func(Delivery) error { return checkRefusal() }
			request := RequestEnd{Claim: h.token, Reason: "the release bound passed", CutsTurn: true, ProjectRelease: true}
			if err := h.handle(request); err == nil {
				t.Fatal("the refused durable interruption answered success")
			}
			if len(h.calls("Stop")) != stops || h.store.load(h.token).Pending.ConfirmedAt.IsZero() {
				t.Fatal("RequestEnd stopped the runtime before taking back the committed or uncertain confirmation")
			}
			s.full, s.delivery = nil, nil
			h.must(request)
			c = h.store.load(h.token)
			if c.State != StateQueued || c.Pending == nil || !c.Pending.Interrupted || !c.Pending.ConfirmedAt.IsZero() || confirmed != 0 {
				t.Fatalf("accepted cut did not retain its durable interruption without the old callback: told=%d claim=%+v pending=%+v", confirmed, c, c.Pending)
			}
		})
	}
}

func TestARequestEndCutKeepsReceivedCleanAccountingWithoutReconfirmation(t *testing.T) {
	for _, earlier := range []bool{false, true} {
		for _, refusedEnd := range []bool{false, true} {
			t.Run(fmt.Sprintf("earlier-confirmation=%t/refused-end=%t", earlier, refusedEnd), func(t *testing.T) {
				h, s, r := resultRecoveryHarness(t)
				c := h.store.load(h.token)
				c.State = StateWorking
				if earlier {
					c.Pending.ConfirmedAt = h.clock.Now()
				}
				if _, err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
					t.Fatal(err)
				}
				r.AgentInvoked, r.Error, r.Status = true, "", shimwire.PromptStatusCompleted
				told := 0
				h.m.deps.TaskConfirmed = func(Claim) { told++ }
				s.full = func(Claim, Delivery) error { return checkRefusal() }
				h.must(r)
				h.advance(0)
				s.full = func(c Claim, d Delivery) error {
					marked := slices.ContainsFunc(d.IssuedSends, func(send IssuedSend) bool {
						return send.Request == r.SendID && send.ResultApplied
					})
					if refusedEnd && d.Interrupted && marked && c.Budgets.PromptFailures == 0 {
						return checkRefusal()
					}
					return nil
				}
				end := RequestEnd{Claim: h.token, CutsTurn: true, ProjectRelease: true}
				err := h.handle(end)
				if refusedEnd {
					if err == nil {
						t.Fatal("the accepted end's accounting write was not refused")
					}
					s.full = nil
					h.advance(2 * testProbe)
					h.must(end)
				} else if err != nil {
					t.Fatal(err)
				}
				c = h.store.load(h.token)
				if c.State != StateQueued || c.Pending == nil || !c.Pending.Interrupted || !c.Pending.ConfirmedAt.IsZero() ||
					c.Pending.Ran || c.Budgets.PromptFailures != 0 || told != 0 ||
					!slices.ContainsFunc(c.Pending.IssuedSends, func(send IssuedSend) bool {
						return send.Request == r.SendID && send.ResultApplied
					}) {
					t.Fatalf("the cut's clean result confirmed the interrupted task again: told=%d claim=%+v pending=%+v", told, c, c.Pending)
				}
				h.advance(2 * testProbe)
				h.restart()
				h.must(RequestSpawn{Claim: h.token})
				h.reach(StateReady)
				got := h.prompts()
				if len(got) != 4 || got[3].DeliveryID != r.DeliveryID || got[3].SendID == r.SendID {
					t.Fatalf("the interrupted clean result was retired instead of sent again: %+v", got)
				}
			})
		}
	}
}
