package supervise

import (
	"testing"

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
