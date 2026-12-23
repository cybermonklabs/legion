package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// askedDelivery is the phase task these tests deliver: run 3, entry 2 of implementing.
var askedDelivery = RequestDeliver{Claim: testToken, ID: "outbox:7", Task: "Implement the change.", Phase: phase.Implementing, Generation: 3, Entry: 2}

// promptNoTurnTook brings the claim up ready, delivers askedDelivery, whose prompt Oh My Pi
// acknowledges, and lets the wait for its turn run out with no turn started (noTurn): the task
// waits unconfirmed, its prompt still outstanding. It answers the one prompt the daemon sent.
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

// The task an acknowledged prompt delivered and no turn took is answered to the claim's own
// session when its plugin asks between turns (AskTask, dispatch://INFRA-3570): the text the prompt
// carried, with the task's delivery id. The answer is the same attempt: the turn the plugin says
// carries the answered text (AskCarried) is taken as the task's, in no doubt, with the task's run
// and entry as the run and entry the claim serves; the task is retired at that turn's end with no
// prompt result to wait for; and no prompt of it goes meanwhile, not even at the sweep's finding of
// the process alive, which sends a task left waiting. Both of the plugin's orders are cases: its
// word before the stream's start of the turn (the text queued while idle), and in the turn (the
// text steered into a turn that had started).
//
// Its control (red-run.sh, the asked basis taken out of turnAnswers and sendPending): the sweep's
// finding sends the task again, and the turn's end leaves the task held for the result of the
// prompt no turn took, which never comes.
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

// askedTurnRetiresTheTask is the end of an asked task's turn as TestAnAskedTaskIsTheSessionsNextTurnAndIsSentNoMore
// reads it, once the turn has started and the plugin has said it carries the answered text.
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

// An asked turn whose end's retirement did not land (a broken connection: the retirement is owed,
// owedWrite.retire) and whose refusal report then takes the task back ends that owed retirement.
// The store still fails the retirement while the report is decided, so the repair at the head of
// that decision leaves it owed, and only the take-back can end it. The restored task is then
// pending and unconfirmed, and once the store takes writes again the next decision's repair writes
// it rather than retiring it. The task is on the provider-error ladder (providerErrorClears), so
// the ladder's timer sends it again. Its control, in the same test: before the report the owed
// retirement names the delivery. Its plant (prs1-plant-ask-owedretire.patch, run off-box): the
// take-back leaves the owed retirement, under which it is still owed after the report.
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
	// The retirement stays failing through the refused report (below).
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

// A turn that carried an answered task (an asked turn) runs no prompt of the daemon's, so only its
// turn-outcome report tells that the provider refused it, before the turn's end or after it. The
// report names the delivery its turn carried (Carried), and that report takes the task back, as a
// refused prompt's result does: the task is pending and unconfirmed after the turn's end, and it
// goes on the provider-error ladder with its note (providerErrorClears), whose timer sends it
// again. A late refusal of another turn, which names no delivery, takes nothing back, in the turn
// or after its end; nor does a refused report numbered before the asked turn's own clean report,
// already held (beforeClean): the task is retired at the asked turn's end and sent no more. Its
// plants (run off-box): prs1-plant-ask-refused.patch, no refused report takes anything back, under
// which the asked turn's own refusal leaves the task retired; prs1-plant-ask-match.patch, any
// refused report takes the task back, under which an unrelated refusal does; and
// prs1-plant-ask-beforeclean.patch, beforeClean not read, under which the earlier refusal does.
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

// The mark of an answered ask binds only the turn whose input is the answered text, on the
// plugin's word naming the delivery (AskCarried). A turn that starts after the answer and that the
// plugin says nothing of is another input's: it confirms nothing, the mark stands through it, so
// the daemon's own sends of the task stay held, and the mark ends at its end, so they go on. The
// recovered turn is the one the plugin says carries the text of the next answer: it confirms the
// task, and its end retires it. Red at 5fc5b482, where the unrelated turn confirms the task. Its
// plant (prs1-plant-ask-idbind.patch, run off-box): an unnamed turn taken for the ask again.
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

// A carried word is fenced to the claim the route authenticated it against, as an ask is
// (askerMoved): a word of an earlier launch, of another session or of a rotated capability, in a
// turn or before it, confirms nothing, and the turn that follows names nothing, so the task stays
// pending and unconfirmed. Its control is TestAnAskedTaskIsTheSessionsNextTurnAndIsSentNoMore,
// where the live claim's own word confirms it.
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

// A forget is fenced to the claim the route authenticated it against, as an ask and a carried word
// are (askerMoved): a late forget of an earlier launch ends no mark of the process the claim runs
// now, so the daemon's own sends of the answered task stay held. The control: the live claim's own
// forget ends the mark.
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

// A task whose delivery starts the role's working copy at the issue's branch (Delivery.StartAt) is
// answered, once its prompt went and no turn took it, with the head the delivery records that start
// names (AskedTask.Head, StartAt.MergedHead), beside the text the prompt carried, which opens with
// the `legion working-copy` line (workingCopyLine), so the turn the plugin starts runs the same
// start a prompt would. A task that starts nothing is answered no head
// (TestAnAskedTaskIsTheSessionsNextTurnAndIsSentNoMore): no other delivery records one.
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

// An ask is answered no task where the daemon would not send the task now, or the task is none
// of the issue's run and phase: while the wait for the acknowledged prompt's turn is armed, the
// prompt's turn still to come; while the claim is in a turn; and for a task of another run or of
// another phase. None of these asks holds a later send.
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

// AskTask answers only the claim the route authenticated the ask against, as it stands in the
// locked section that would leave the mark: an ask authenticated against a snapshot of an earlier
// launch, of a session other than the one the live claim records, or of a capability a
// re-registration has since rotated is answered nothing and leaves no mark, so no prompt of the
// task is held back for it and the sweep's finding of the process alive sends the task again. Its
// control is TestAnAskedTaskIsTheSessionsNextTurnAndIsSentNoMore, where the live claim's own
// snapshot is answered and the finding sends nothing. Its plant (prs1-plant-ask-fence.patch, run
// off-box): the fence taken out, under which each stale snapshot is answered the task.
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

// An ask whose asking request has ended by the time the mark would be left is answered nothing
// and leaves no mark (AskTask's askerGone): the answer reaches nobody, so the session's next turn
// is not taken for the task by it. The task stays as an unanswered ask leaves it: the sweep's
// finding of the process alive sends it again, and a turn that names no delivery is the
// outstanding prompt's, whose end does not retire the task (it waits for that prompt's result),
// where the turn an answered ask binds retires it at its end
// (TestAnAskedTaskIsTheSessionsNextTurnAndIsSentNoMore, the control). Its plant
// (prs1-plant-ask-cancel.patch, run off-box): the check taken out, under which the ask is answered
// the task and the turn's end retires it.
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
