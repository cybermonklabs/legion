package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var askedDelivery = RequestDeliver{Claim: testToken, ID: "outbox:7", Task: "Implement the change.", Phase: phase.Implementing, Generation: 3, Entry: 2}

func promptNoTurnTook(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(askedDelivery)
	sent := h.wantPrompts(1)[0]
	h.advance(testRPC)
	if p := h.pending(); p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the wait for the turn ran out = %+v, want %s waiting, unconfirmed", p, askedDelivery.ID)
	}
	return h, sent.Message
}

func TestAnAskedTaskIsTheSessionsNextTurnAndIsSentNoMore(t *testing.T) {
	for _, order := range []string{"word before the turn", "word in the turn"} {
		t.Run(order, func(t *testing.T) {
			h, text := promptNoTurnTook(t)
			asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil)
			if err != nil || asked != (AskedTask{Task: text, DeliveryID: askedDelivery.ID}) {
				t.Fatalf("AskTask = %+v, %v; want the text the prompt carried, %q, under %s", asked, err, text, askedDelivery.ID)
			}

			h.observe(runtime.Alive)
			h.m.Wait()
			h.wantPrompts(1)

			if order == "word before the turn" {
				if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
					t.Fatalf("AskCarried: %v", err)
				}
				h.must(StreamTurnStart{Claim: h.token})
			} else {
				h.must(StreamTurnStart{Claim: h.token})
				if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
					t.Fatalf("AskCarried: %v", err)
				}
			}
			askedTurnRetiresTheTask(t, h)
		})
	}
}

func TestGitHubRoleFollowsATaskTheAgentAskedFor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		native  bool
		refused bool
	}{
		{name: "PhaseAfterRefusedPrompt", refused: true},
		{name: "PhaseBeforeAnyPrompt"},
		{name: "NativeAfterRefusedPrompt", native: true, refused: true},
		{name: "NativeBeforeAnyPrompt", native: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range []string{"TurnStartFirst", "AskCarriedFirst"} {
				t.Run(order, func(t *testing.T) {
					h, broker := roleOnImplement(t)
					if broker.role != "implementer" || broker.step == "" {
						t.Fatalf("the earlier implementer turn left Cipher with role %q and step %q", broker.role, broker.step)
					}
					review := RequestDeliver{Claim: h.token, ID: "review", Role: claim.RoleReviewer,
						Task: "Review this change.", Phase: phase.Reviewing, Generation: 3, Entry: 3}
					if tc.native {
						review = nativeReviewDelivery(h)
					}

					promptCount := 1
					if tc.refused {
						h.must(review)
						promptCount++
						sent := h.wantPrompts(promptCount)[1]
						if sent.DeliveryID != review.ID {
							t.Fatalf("the second prompt names %q, want %q", sent.DeliveryID, review.ID)
						}
						h.must(StreamLateRefusal{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
							ConnSequence: h.conn.Sequence(), Outcome: runtime.OutcomePromptRefused, Error: "the provider refused the review prompt"})
						if p := h.pending(); p.AnsweredFailures != 1 {
							t.Fatalf("the refusal did not answer the review prompt: %+v", p)
						}
					} else {
						queueReviewDuringCipherOutage(t, h, broker, review)
						broker.roleErr = nil
					}
					if p := h.pending(); p.ID != review.ID || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
						t.Fatalf("before the ask the review must be waiting unread: %+v", p)
					}
					if outstanding := h.outstanding(); len(outstanding) != 0 || h.armed(TimerTurn) {
						t.Fatalf("the ask still has an earlier prompt in flight: outstanding=%v, waiting for a turn=%t",
							outstanding, h.armed(TimerTurn))
					}

					var answer AskedTask
					var err error
					if tc.native {
						answer, err = h.m.AskExactTask(h.ctx, h.claim(), review.ID, *review.TaskLaunch, func() bool { return false })
					} else {
						answer, err = h.m.AskTask(h.ctx, h.claim(), review.Generation, review.Phase, nil)
					}
					if err != nil || answer.DeliveryID != review.ID || answer.Task == "" {
						t.Fatalf("ask for the review = %+v, %v; want a task under %q", answer, err, review.ID)
					}
					if broker.role != "reviewer" {
						t.Fatalf("answering the review ask gave Cipher role %q, want reviewer", broker.role)
					}

					carry := func() {
						t.Helper()
						if err := h.m.AskCarried(h.ctx, h.claim(), answer.DeliveryID); err != nil {
							t.Fatalf("AskCarried: %v", err)
						}
					}
					if order == "AskCarriedFirst" {
						carry()
					}
					h.must(StreamTurnStart{Claim: h.token})
					if order == "TurnStartFirst" {
						if p := h.pending(); !p.ConfirmedAt.IsZero() {
							t.Fatalf("the turn start alone confirmed the review before AskCarried: %+v", p)
						}
						carry()
					}
					h.wantPrompts(promptCount)
					if p := h.store.load(h.token).Pending; p == nil || p.ID != review.ID || p.ConfirmedAt.IsZero() {
						t.Fatalf("the turn did not confirm the matching review delivery %q: %+v", review.ID, p)
					}
					if broker.role != "reviewer" {
						t.Fatalf("the turn confirmed review %q but Cipher has role %q, want reviewer", review.ID, broker.role)
					}
				})
			}
		})
	}
}

func askedTurnRetiresTheTask(t *testing.T, h *harness) {
	t.Helper()
	if p := h.pending(); p.ID != askedDelivery.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("the turn the plugin started left %+v, want %s confirmed by it", p, askedDelivery.ID)
	}
	if run, entry := h.claim().ServingAt(askedDelivery.Generation, askedDelivery.Phase, claim.RoleImplementer); run != askedDelivery.Generation || entry != askedDelivery.Entry {
		t.Fatalf("in that turn the claim serves run %d entry %d, want the task's run %d entry %d", run, entry, askedDelivery.Generation, askedDelivery.Entry)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v once that turn ended, want the task retired at its end", p)
	}
	if run, entry := h.claim().ServingAt(askedDelivery.Generation, askedDelivery.Phase, claim.RoleImplementer); run != askedDelivery.Generation || entry != askedDelivery.Entry {
		t.Fatalf("after that turn the claim serves run %d entry %d, want the task's run %d entry %d", run, entry, askedDelivery.Generation, askedDelivery.Entry)
	}
	h.observe(runtime.Alive)
	h.m.Wait()
	h.wantPrompts(1)
}

func TestARefusedAskedTurnEndsTheOwedRetirementOfTheTaskItTakesBack(t *testing.T) {
	h, _ := promptNoTurnTook(t)
	if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
		t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
	}
	if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
		t.Fatalf("AskCarried: %v", err)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.store.fail("RetireDelivery", brokenConnection())
	_ = h.handle(StreamTurnEnd{Claim: h.token})
	h.m.mu.Lock()
	owed := h.m.owedWrite != nil && h.m.owedWrite.retire == askedDelivery.ID
	h.m.mu.Unlock()
	if !owed {
		t.Fatalf("control: the failed retirement of %s at the asked turn's end left no retirement owed", askedDelivery.ID)
	}
	refused := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 1, Refused: true,
		HTTPStatus: 429, Message: "rate limited", Unprompted: true, Carried: askedDelivery.ID}
	if err := h.handleQuiet(refused); err != nil {
		t.Fatalf("the refused report: %v", err)
	}
	h.m.mu.Lock()
	stillOwed := h.m.owedWrite != nil && h.m.owedWrite.retire != ""
	h.m.mu.Unlock()
	if stillOwed {
		t.Fatal("the take-back left the retirement of the task it restored owed; the repair would retire it")
	}
	h.store.fail("RetireDelivery", nil)
	h.observe(runtime.Alive)
	h.m.Wait()
	p := h.store.load(h.token).Pending
	if p == nil || p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the store holds %+v after the repair, want %s pending and unconfirmed", p, askedDelivery.ID)
	}
	if p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" || !h.armed(TimerPromptRetry) {
		t.Fatalf("after the repair the restored task holds retries %d and note %q, retry armed %t; want it on the ladder with its note",
			p.ProviderErrorRetries, p.ProviderErrorNote, h.armed(TimerPromptRetry))
	}
	if err := h.fireNow(TimerPromptRetry); err != nil {
		t.Fatalf("the ladder's timer: %v", err)
	}
	h.m.Wait()
	if prompts := h.prompts(); len(prompts) < 2 {
		t.Fatalf("the daemon sent %d prompts, want the restored task sent again at the ladder's timer", len(prompts))
	}
}

func TestARefusedAskedTurnTakesItsTaskBack(t *testing.T) {
	for _, tc := range []struct {
		name       string
		after      bool
		carried    string
		cleanFirst bool
	}{
		{"its own report in the turn", false, askedDelivery.ID, false},
		{"its own report after the turn's end", true, askedDelivery.ID, false},
		{"an unrelated late refusal in the turn", false, "", false},
		{"an unrelated late refusal after the turn's end", true, "", false},
		{"a refusal numbered before the asked turn's clean report", true, askedDelivery.ID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, text := promptNoTurnTook(t)
			if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{Task: text, DeliveryID: askedDelivery.ID}) {
				t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
			}
			if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
				t.Fatalf("AskCarried: %v", err)
			}
			h.must(StreamTurnStart{Claim: h.token})
			if p := h.pending(); p.ID != askedDelivery.ID || p.ConfirmedAt.IsZero() {
				t.Fatalf("the asked turn left %+v, want %s confirmed by it", p, askedDelivery.ID)
			}
			refused := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 1, Refused: true,
				HTTPStatus: 429, Message: "rate limited", Unprompted: true, Carried: tc.carried}
			if !tc.after {
				if err := h.handleQuiet(refused); err != nil {
					t.Fatalf("the refused report: %v", err)
				}
			}
			if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
				t.Fatalf("end the asked turn: %v", err)
			}
			if tc.cleanFirst {
				clean := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 2, Unprompted: true, Carried: askedDelivery.ID}
				if err := h.handleQuiet(clean); err != nil {
					t.Fatalf("the clean report: %v", err)
				}
			}
			if tc.after {
				if err := h.handleQuiet(refused); err != nil {
					t.Fatalf("the refused report: %v", err)
				}
			}
			if tc.carried == "" || tc.cleanFirst {
				if p := h.claim().Pending; p != nil {
					t.Fatalf("after %s the claim holds %+v, want the task retired at the asked turn's end", tc.name, p)
				}
				h.observe(runtime.Alive)
				h.m.Wait()
				h.wantPrompts(1)
				return
			}
			p := h.claim().Pending
			if p == nil || p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
				t.Fatalf("after the refused asked turn the claim holds %+v, want %s pending and unconfirmed", p, askedDelivery.ID)
			}
			if p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" || !h.armed(TimerPromptRetry) {
				t.Fatalf("after the refused asked turn the task holds retries %d and note %q, retry armed %t; want it on the ladder with its note",
					p.ProviderErrorRetries, p.ProviderErrorNote, h.armed(TimerPromptRetry))
			}
			if err := h.fireNow(TimerPromptRetry); err != nil {
				t.Fatalf("the ladder's timer: %v", err)
			}
			h.m.Wait()
			if prompts := h.prompts(); len(prompts) < 2 {
				t.Fatalf("the daemon sent %d prompts, want the task sent again at the ladder's timer", len(prompts))
			}
		})
	}
}

func carriedTaskEnded(t *testing.T, backend runtime.Backend) *harness {
	t.Helper()
	c := fixture(StateReady)
	c.Pending = nil
	c.SessionRun.Backend = backend
	h := newHarnessOf(t, c)
	h.conns.Register(h.token, h.conn)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.advance(testRPC)
	asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil)
	if err != nil || asked.DeliveryID != askedDelivery.ID {
		t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if err := h.m.AskCarried(h.ctx, h.claim(), asked.DeliveryID); err != nil {
		t.Fatalf("AskCarried: %v", err)
	}
	askedTurnRetiresTheTask(t, h)
	return h
}

func TestLateCodexCarriedRefusalRecoversTheTaskAfterTheNextStart(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)

	refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
	h.must(refusal)
	h.must(refusal)

	if p := h.store.load(h.token).Pending; p == nil || p.ID != askedDelivery.ID ||
		!p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" {
		t.Fatalf("after the late 429 and its replay the store holds %+v, want %s unconfirmed and queued for one retry", p, askedDelivery.ID)
	}
	if c := h.claim(); c.ProviderErrorRun != 1 || !h.armed(TimerPromptRetry) {
		t.Fatalf("the run of provider errors is %d and the retry is armed %t, want one error and an armed retry",
			c.ProviderErrorRun, h.armed(TimerPromptRetry))
	}
	h.wantState(StateWorking)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(1)
	h.advance(promptRetryFirst)
	if got := h.wantPrompts(2)[1].DeliveryID; got != askedDelivery.ID {
		t.Fatalf("the retry sends %s, want %s", got, askedDelivery.ID)
	}
}

func TestLateCodexCarriedRefusalAfterNewsRecoversTheExactTask(t *testing.T) {
	for _, tc := range []struct {
		name string
		wake RequestDeliver
	}{
		{"design news", newsAloneTask(testToken, 8, askedDelivery.Generation, askedDelivery.Phase)},
		{"wait expiry", RequestDeliver{Claim: testToken, ID: "outbox:8", Row: 8, Generation: askedDelivery.Generation,
			Task: "Your declared wait has elapsed.", WaitID: "wait-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, runtime.BackendCodex)
			wakeErr := h.handle(tc.wake)
			if wakeErr != nil && !errors.Is(wakeErr, ErrDeliveryPending) {
				t.Fatalf("deliver %s: %v", tc.wake.ID, wakeErr)
			}

			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			for range 2 {
				answer, err := h.m.HandleTurnOutcome(h.ctx, refusal)
				if err != nil || answer.Failed || answer.RefusedRun != 1 {
					t.Fatalf("the numbered 429 and its replay: %+v, %v; want one refused turn and no failure", answer, err)
				}
			}
			p := h.store.load(h.token).Pending
			if p == nil || p.ID != askedDelivery.ID || p.Task != askedDelivery.Task || p.Entry != askedDelivery.Entry ||
				p.Generation != askedDelivery.Generation || p.Phase != askedDelivery.Phase || !p.ConfirmedAt.IsZero() ||
				p.Ran || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" {
				t.Fatalf("after the late 429 and its replay the store holds %+v, want the carried assignment recovered under %s with one retry", p, askedDelivery.ID)
			}
			if !errors.Is(wakeErr, ErrDeliveryPending) {
				t.Fatalf("initial delivery of %s returned %v, want it deferred", tc.wake.ID, wakeErr)
			}
			if err := h.handle(tc.wake); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("delivery of %s during backoff returned %v, want it deferred", tc.wake.ID, err)
			}
			h.wantNoFailure()
			h.wantBudgets(Budgets{})
			h.advance(29 * time.Second)
			h.wantPrompts(1)
			h.advance(time.Second)
			sent := h.wantPrompts(2)[1]
			if sent.DeliveryID != askedDelivery.ID || !strings.Contains(sent.Message, askedDelivery.Task) {
				t.Fatalf("the timer sent %+v, want the carried assignment %s", sent, askedDelivery.ID)
			}
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent.DeliveryID})
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(tc.wake)
			if sent := h.wantPrompts(3)[2]; sent.DeliveryID != tc.wake.ID {
				t.Fatalf("after the retry's turn the prompt names %s, want deferred delivery %s", sent.DeliveryID, tc.wake.ID)
			}
		})
	}
}

func TestCodexNewsCanProceedAfterCarriedRecoveryEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		settle func(*harness, RequestTurnOutcome) int
	}{
		{"the exact clean outcome", func(h *harness, r RequestTurnOutcome) int {
			h.must(RequestTurnOutcome{Claim: h.token, Generation: r.Generation, Sequence: 1,
				Unprompted: true, Carried: r.Carried})
			return 1
		}},
		{"a later clean outcome before the 429", func(h *harness, r RequestTurnOutcome) int {
			h.must(RequestTurnOutcome{Claim: h.token, Generation: r.Generation, Sequence: r.Sequence + 1, Unprompted: true})
			h.must(r)
			return 1
		}},
		{"genuine newer assignment", func(h *harness, _ RequestTurnOutcome) int {
			replacement := askedDelivery
			replacement.ID, replacement.Task, replacement.Entry = "outbox:9", "Implement the revised change.", askedDelivery.Entry+1
			h.must(replacement)
			if sent := h.wantPrompts(2)[1]; sent.DeliveryID != replacement.ID {
				h.t.Fatalf("the second prompt names %s, want the newer assignment %s", sent.DeliveryID, replacement.ID)
			}
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: replacement.ID})
			h.must(StreamTurnEnd{Claim: h.token})
			return 2
		}},
		{"the live phase ended", func(h *harness, _ RequestTurnOutcome) int {
			h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				return d.ID != askedDelivery.ID, nil
			}
			return 1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, runtime.BackendCodex)
			news := newsAloneTask(h.token, 8, askedDelivery.Generation, askedDelivery.Phase)
			if err := h.handle(news); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("initial news delivery returned %v, want it deferred until the carried task settles", err)
			}
			r := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			sent := tc.settle(h, r)
			h.must(r)
			if h.armed(TimerPromptRetry) || h.claim().Pending != nil {
				t.Fatalf("after %s and the late 429 the claim holds %+v, retry armed %t; want no revived assignment",
					tc.name, h.claim().Pending, h.armed(TimerPromptRetry))
			}
			h.must(news)
			if got := h.wantPrompts(sent + 1)[sent].DeliveryID; got != news.ID {
				t.Fatalf("news went as %s, want %s", got, news.ID)
			}
		})
	}
}

func TestCodexNewsProceedsWhenTheCarriedOutcomeNeverArrives(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	news := newsAloneTask(h.token, 8, askedDelivery.Generation, askedDelivery.Phase)
	if err := h.handle(news); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("initial news delivery returned %v, want it deferred", err)
	}
	h.advance(29 * time.Second)
	if err := h.handle(news); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("news at 29 seconds returned %v, want the carried outcome still awaited", err)
	}
	h.wantPrompts(1)
	h.advance(time.Second)
	h.must(news)
	if got := h.wantPrompts(2)[1].DeliveryID; got != news.ID {
		t.Fatalf("after 30 seconds the second prompt names %s, want the news %s", got, news.ID)
	}
	h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429})
	if p := h.pending(); p.ID != news.ID || h.armed(TimerPromptRetry) {
		t.Fatalf("after the expired 429 the claim holds %s, retry armed %t; want the news and no retry", p.ID, h.armed(TimerPromptRetry))
	}
}

func TestCodexCarriedRefusalKeepsEligibilityThroughThePhaseRead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		arrival   time.Duration
		phaseRead time.Duration
		phaseLive bool
		wantReads int
		wantRetry bool
	}{
		{"read finishes before expiry", 28 * time.Second, time.Second, true, 1, true},
		{"live phase read crosses expiry", 29 * time.Second, 2 * time.Second, true, 1, true},
		{"phase ends during a read that crosses expiry", 29 * time.Second, 2 * time.Second, false, 1, false},
		{"report arrives at expiry", 30 * time.Second, 0, true, 0, false},
		{"report arrives after expiry", 31 * time.Second, 0, true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, runtime.BackendCodex)
			h.advance(tc.arrival)
			enteredAt := h.clock.Now()
			reads := 0
			h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				if d.ID != askedDelivery.ID || d.Phase != askedDelivery.Phase || d.Generation != askedDelivery.Generation || d.Entry != askedDelivery.Entry {
					t.Errorf("live phase read for %+v, want the exact carried assignment %s", d, askedDelivery.ID)
				}
				reads++
				if reads == 1 {
					h.clock.setNow(h.clock.Now().Add(tc.phaseRead))
				}
				return tc.phaseLive, nil
			}
			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			report := func() {
				answer, err := h.m.HandleTurnOutcome(h.ctx, refusal)
				if err != nil || answer != (TurnOutcomeAnswer{RefusedRun: 1}) {
					t.Fatalf("numbered 429 report = %+v, %v; want one refusal and no claim failure", answer, err)
				}
			}
			report()
			if elapsed := h.clock.Now().Sub(enteredAt); reads != tc.wantReads || elapsed != tc.phaseRead {
				t.Fatalf("the report made %d phase reads in %s, want %d in %s", reads, elapsed, tc.wantReads, tc.phaseRead)
			}
			p := h.store.load(h.token).Pending
			if !tc.wantRetry {
				if p != nil || h.armed(TimerPromptRetry) {
					t.Fatalf("the refusal restored %+v, retry armed %t; want neither", p, h.armed(TimerPromptRetry))
				}
				h.advance(30 * time.Second)
				h.wantPrompts(1)
				return
			}
			if p == nil || p.ID != askedDelivery.ID || p.Task != askedDelivery.Task || p.Phase != askedDelivery.Phase ||
				p.Generation != askedDelivery.Generation || p.Entry != askedDelivery.Entry || !p.ConfirmedAt.IsZero() ||
				p.Ran || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" {
				t.Fatalf("after the phase read the store holds %+v, want carried assignment %s with one retry", p, askedDelivery.ID)
			}

			h.advance(10 * time.Second)
			report()
			if c := h.store.load(h.token); reads != tc.wantReads || c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("replay left %d phase reads, provider error run %d and %+v pending; want one read, one error and one retry", reads, c.ProviderErrorRun, c.Pending)
			}
			h.advance(19 * time.Second)
			h.wantPrompts(1)
			h.advance(time.Second)
			sent := h.wantPrompts(2)[1]
			if sent.DeliveryID != askedDelivery.ID || !strings.Contains(sent.Message, askedDelivery.Task) {
				t.Fatalf("the timer sent %+v, want carried assignment %s", sent, askedDelivery.ID)
			}
		})
	}
}

func TestACodexCarriedRefusalCanRetryAfterTheLivePhaseReadFails(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	readErr := errBoom
	h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
		if d.ID != askedDelivery.ID {
			t.Fatalf("the live phase was checked for %s, want %s", d.ID, askedDelivery.ID)
		}
		return readErr == nil, readErr
	}
	r := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
	if _, err := h.m.HandleTurnOutcome(h.ctx, r); !errors.Is(err, errBoom) {
		t.Fatalf("the first outcome report returned %v, want the live phase read error", err)
	}
	if c := h.claim(); c.Pending != nil || c.RefusedRun() != 0 || c.ProviderErrorRun != 0 {
		t.Fatalf("the report with a failed phase read left %+v, refusal run %d, provider error run %d; want nothing applied",
			c.Pending, c.RefusedRun(), c.ProviderErrorRun)
	}
	readErr = nil
	h.must(r)
	h.must(r)
	if c := h.store.load(h.token); c.Pending == nil || c.Pending.ID != askedDelivery.ID || c.Pending.ProviderErrorRetries != 1 ||
		c.RefusedRun() != 1 || c.ProviderErrorRun != 1 {
		t.Fatalf("the retried report left %+v, refusal run %d, provider error run %d; want %s recovered once",
			c.Pending, c.RefusedRun(), c.ProviderErrorRun, askedDelivery.ID)
	}
}

func TestACodexCarriedRefusalKeepsItsBackoffWhenTheDeliveryWriteFails(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}

	cut := brokenConnection()
	h.store.fail("PutDelivery", cut)
	for range 2 {
		if _, err := h.m.HandleTurnOutcome(h.ctx, refusal); !errors.Is(err, cut) {
			t.Fatalf("a report with the delivery write still failing returned %v, want %v", err, cut)
		}
		if c := h.store.load(h.token); c.Pending != nil || c.RefusedRun() != 0 {
			t.Fatalf("the failed write left %+v and refusal run %d, want neither stored", c.Pending, c.RefusedRun())
		}
	}
	h.store.fail("PutDelivery", nil)
	h.must(refusal)
	h.must(refusal)
	if c := h.store.load(h.token); c.Pending == nil || c.Pending.ID != askedDelivery.ID || c.Pending.ProviderErrorRetries != 1 ||
		c.RefusedRun() != 1 || c.ProviderErrorRun != 1 {
		t.Fatalf("after the write recovered the store holds %+v, refusal run %d, provider error run %d; want %s recovered once",
			c.Pending, c.RefusedRun(), c.ProviderErrorRun, askedDelivery.ID)
	}
	h.advance(29 * time.Second)
	h.wantPrompts(1)
	h.advance(time.Second)
	if got := h.wantPrompts(2)[1].DeliveryID; got != askedDelivery.ID {
		t.Fatalf("the timer sent %s, want %s", got, askedDelivery.ID)
	}
}

func TestAnOhMyPiCarriedAssignmentDoesNotDeferNewsAfterItsTurn(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendOmp)
	news := newsAloneTask(h.token, 8, askedDelivery.Generation, askedDelivery.Phase)
	h.must(news)
	if got := h.wantPrompts(2)[1].DeliveryID; got != news.ID {
		t.Fatalf("the second prompt names %s, want news %s", got, news.ID)
	}
}

func TestLateCarriedRefusalAfterTheNextStartCannotRestoreSupersededWork(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend runtime.Backend
		before  func(*harness, *RequestTurnOutcome)
	}{
		{"later clean outcome", runtime.BackendCodex, func(h *harness, _ *RequestTurnOutcome) {
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2, Unprompted: true})
		}},
		{"the carried outcome already settled", runtime.BackendCodex, func(h *harness, r *RequestTurnOutcome) {
			h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
				Unprompted: true, Carried: askedDelivery.ID})
			r.Sequence = 2
		}},
		{"stopped phase", runtime.BackendCodex, func(h *harness, _ *RequestTurnOutcome) {
			if retired, err := h.m.RetireStoppedTask(h.ctx, askedDelivery.Phase, askedDelivery.Generation, askedDelivery.Entry); retired || err != nil {
				t.Fatalf("RetireStoppedTask = %t, %v; want no pending task to retire", retired, err)
			}
		}},
		{"wrong delivery", runtime.BackendCodex, func(_ *harness, r *RequestTurnOutcome) {
			r.Carried = "outbox:other"
		}},
		{"old generation", runtime.BackendCodex, func(_ *harness, r *RequestTurnOutcome) {
			r.Generation--
		}},
		{"replacement launch", runtime.BackendCodex, func(h *harness, r *RequestTurnOutcome) {
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.must(RequestEnd{Claim: h.token})
			h.m.deps.Specs = &profileSpecs{testSpecs: h.specs, backend: runtime.BackendCodex}
			h.launch()
			if c := h.claim(); c.Generation != r.Generation+1 || c.RecordedSessionBackend() != runtime.BackendCodex {
				h.t.Fatalf("replacement launch is generation %d on %q, want generation %d on Codex",
					c.Generation, c.RecordedSessionBackend(), r.Generation+1)
			}
			r.Generation = h.generation()
		}},
		{"duplicate sequence", runtime.BackendCodex, func(h *harness, r *RequestTurnOutcome) {
			first := *r
			first.Carried = ""
			h.must(first)
		}},
		{"new delivery", runtime.BackendCodex, func(h *harness, _ *RequestTurnOutcome) {
			newTask := askedDelivery
			newTask.ID, newTask.Entry = "outbox:8", askedDelivery.Entry+1
			h.must(newTask)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.wantPrompts(2)
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: newTask.ID})
			h.must(StreamTurnEnd{Claim: h.token})
		}},
		{"Oh My Pi", runtime.BackendOmp, func(_ *harness, _ *RequestTurnOutcome) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, tc.backend)
			h.must(StreamTurnStart{Claim: h.token})
			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			tc.before(h, &refusal)
			if p := h.claim().Pending; p != nil {
				t.Fatalf("before the 429 the claim holds %+v, want no pending task", p)
			}

			h.must(refusal)

			if p := h.store.load(h.token).Pending; p != nil || h.armed(TimerPromptRetry) {
				t.Fatalf("after the 429 the store holds %+v and the retry is armed %t, want neither", p, h.armed(TimerPromptRetry))
			}
			h.wantNoFailure()
		})
	}
}

func TestAnAskedTaskIsConfirmedByTheTurnItsAnswerCarriesAndNotByAnUnrelatedTurn(t *testing.T) {
	h, text := promptNoTurnTook(t)
	if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
		t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the unrelated turn left %+v, want %s pending and unconfirmed", p, askedDelivery.ID)
	}
	if h.m.asked.delivery != askedDelivery.ID {
		t.Fatalf("in the unrelated turn the mark names %q, want %s: the daemon's sends stay held while it stands", h.m.asked.delivery, askedDelivery.ID)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatalf("end the unrelated turn: %v", err)
	}
	if p := h.claim().Pending; p == nil || p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the end of the unrelated turn left %+v, want %s still pending and unconfirmed", p, askedDelivery.ID)
	}
	if h.m.asked.delivery != "" || h.m.asked.carried {
		t.Fatalf("after the unrelated turn the mark names %q (carried %t), want none: the daemon's sends go on", h.m.asked.delivery, h.m.asked.carried)
	}

	asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil)
	if err != nil || asked != (AskedTask{Task: text, DeliveryID: askedDelivery.ID}) {
		t.Fatalf("the second AskTask = %+v, %v; want the task again under %s", asked, err, askedDelivery.ID)
	}
	if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
		t.Fatalf("AskCarried: %v", err)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.ID != askedDelivery.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("the recovered turn left %+v, want %s confirmed by it", p, askedDelivery.ID)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatalf("end the recovered turn: %v", err)
	}
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v once the recovered turn ended, want the task retired at its end", p)
	}
}

func TestACarriedWordOfAClaimThatHasMovedSinceConfirmsNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale func(Claim) Claim
	}{
		{"an earlier launch", func(c Claim) Claim { c.Generation++; return c }},
		{"another session", func(c Claim) Claim { c.Session = "ses_other"; return c }},
		{"a rotated capability", func(c Claim) Claim { c.CapabilityHash = []byte("rotated"); return c }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if tc.name == "another session" && h.claim().Session == "" {
				t.Fatal("the live claim records no session, so this case proves nothing")
			}
			if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
				t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
			}
			if err := h.m.AskCarried(h.ctx, tc.stale(h.claim()), askedDelivery.ID); err != nil {
				t.Fatalf("AskCarried: %v", err)
			}
			h.must(StreamTurnStart{Claim: h.token})
			if p := h.pending(); p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
				t.Fatalf("the word of %s confirmed %+v, want %s pending and unconfirmed", tc.name, p, askedDelivery.ID)
			}
		})
	}
}

func TestAForgetOfAClaimThatHasMovedSinceEndsNoMark(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale bool
	}{
		{"an earlier launch's forget", true},
		{"the live claim's own forget", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
				t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
			}
			asker := h.claim()
			if tc.stale {
				asker.Generation++
			}
			h.m.ForgetAsk(asker, askedDelivery.ID)
			want := ""
			if tc.stale {
				want = askedDelivery.ID
			}
			if got := h.m.asked.delivery; got != want {
				t.Fatalf("after %s the mark names %q, want %q", tc.name, got, want)
			}
		})
	}
}

func TestAnAskedTaskThatStartsTheWorkingCopyNamesTheHeadItsStartNames(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	deliver := nextChangeTask()
	deliver.ID = "outbox:8"
	h.must(deliver)
	sent := h.wantPrompts(1)[0]
	h.advance(testRPC)
	asked, err := h.m.AskTask(h.ctx, h.claim(), deliver.Generation, deliver.Phase, nil)
	if want := (AskedTask{Task: sent.Message, DeliveryID: "outbox:8", Head: nextChangeAt.MergedHead}); err != nil || asked != want {
		t.Fatalf("AskTask = %+v, %v; want %+v", asked, err, want)
	}
	if !opensWith(asked.Task, startLine) {
		t.Fatalf("the answered text %q does not open with the start line %q", asked.Task, startLine)
	}
}

func TestAnAskIsAnsweredNothingWhereTheDaemonWouldNotSendTheTaskNow(t *testing.T) {
	t.Run("the wait for the prompt's turn is armed", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(askedDelivery)
		h.wantPrompts(1)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask = %+v, %v; want nothing while the prompt's turn may still start", asked, err)
		}
	})
	t.Run("the claim is in a turn", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: askedDelivery.ID})
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask = %+v, %v; want nothing in a turn", asked, err)
		}
	})
	for _, tc := range []struct {
		name       string
		generation uint64
		at         phase.Phase
	}{
		{"another run", askedDelivery.Generation + 1, askedDelivery.Phase},
		{"another phase", askedDelivery.Generation, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if asked, err := h.m.AskTask(h.ctx, h.claim(), tc.generation, tc.at, nil); err != nil || asked != (AskedTask{}) {
				t.Fatalf("AskTask = %+v, %v; want nothing for a task of %s", asked, err, tc.name)
			}
			h.observe(runtime.Alive)
			h.m.Wait()
			h.wantPrompts(2)
		})
	}
}

func TestAnAskOfAClaimThatHasMovedSinceIsAnsweredNothingAndLeavesNoMark(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale func(Claim) Claim
	}{
		{"an earlier launch", func(c Claim) Claim { c.Generation++; return c }},
		{"another session", func(c Claim) Claim { c.Session = "ses_other"; return c }},
		{"a rotated capability", func(c Claim) Claim { c.CapabilityHash = []byte("rotated"); return c }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if tc.name == "another session" && h.claim().Session == "" {
				t.Fatal("the live claim records no session, so this case proves nothing")
			}
			if asked, err := h.m.AskTask(h.ctx, tc.stale(h.claim()), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
				t.Fatalf("AskTask of %s = %+v, %v; want nothing", tc.name, asked, err)
			}
			h.observe(runtime.Alive)
			h.m.Wait()
			h.wantPrompts(2)
		})
	}
}

func TestAnAskWhoseRequestIsDoneIsAnsweredNothingAndLeavesNoMark(t *testing.T) {
	t.Run("the turn that names no delivery", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, func() bool { return true }); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask of a gone asker = %+v, %v; want nothing", asked, err)
		}
		h.must(StreamTurnStart{Claim: h.token})
		if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
			t.Fatalf("end the turn: %v", err)
		}
		if p := h.claim().Pending; p == nil || p.ID != askedDelivery.ID {
			t.Fatalf("the claim holds %+v once a turn that names no delivery ended, want %s still pending: no ask's mark took the turn", p, askedDelivery.ID)
		}
	})
	t.Run("the sweep's finding", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, func() bool { return true }); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask of a gone asker = %+v, %v; want nothing", asked, err)
		}
		h.observe(runtime.Alive)
		h.m.Wait()
		h.wantPrompts(2)
	})
}
