package supervise

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const agentRefusal = "the model provider refused the request: the prompt is too long for the model's context"

const agentRefusalWithNUL = "the model provider refused the request:\x00 the prompt is too long for the model's context"

const agentRefusalWithRawByte = "the model provider refused the request:\xff the prompt is too long for the model's context"

func readyHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	return h
}

const promptRefusedLine = "supervise: the agent refused the prompt"

func TestDeliveryBudgets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fail   func(h *harness)
		logged string
		text   string
	}{
		{name: "the agent refuses the prompt",
			fail:   func(h *harness) { h.conn.RefusePrompt("the model provider refused the request") },
			logged: `msg="` + promptRefusedLine + `"`,
			text:   "the model provider refused the request"},
		{name: "the transport loses the prompt",
			fail:   func(h *harness) { h.conn.FailPrompt(errBoom) },
			logged: `msg="supervise: the prompt was lost to the transport; the delivery waits"`, text: errBoom.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			tc.fail(h)

			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})

			h.wantBudgets(Budgets{})
			if p := h.pending(); p.Task != "the task" || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending %+v, want the task waiting unread for the next send", p)
			}
			if lines := h.logs.lines("level=WARN", tc.logged, tc.text); len(lines) != 1 {
				t.Fatalf("logged %v, want one warning naming %q and carrying %q", lines, tc.logged, tc.text)
			}
		})
	}

	t.Run("consecutive refused prompts never stop the worker", func(t *testing.T) {
		h := readyHarness(t)
		h.conn.FailPrompt(promptRefusal(agentRefusal))

		h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
		for range 6 {
			h.observe(runtime.Alive)
		}

		h.wantState(StateReady)
		h.wantBudgets(Budgets{})
		h.wantCalls("Suspend", 0)
		h.wantCalls("Resume", 0)
		h.wantPrompts(7)
		if lines := h.logs.lines("level=WARN", `msg="`+promptRefusedLine+`"`, agentRefusal); len(lines) != 7 {
			t.Fatalf("logged %d prompt refusals, want one per send naming the agent's own words:\n%s",
				len(lines), strings.Join(lines, "\n"))
		}
		if p := h.pending(); p.Task != "the task" || p.SendFailures != 7 {
			t.Fatalf("pending %+v, want the task still waiting with seven failed sends recorded", p)
		}
	})

	t.Run("a refused prompt's record the store would not take is written again", func(t *testing.T) {
		h := readyHarness(t)

		h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
		h.advance(testRPC)
		h.wantBudgets(Budgets{PromptFailures: 1})

		gated, _, _ := h.sendGated(h.sweepEvent())
		gated.FailPrompt(promptRefusal(agentRefusalWithNUL))
		h.store.fail("PutDelivery", errBoom)
		h.releaseSend(gated)

		h.wantBudgets(Budgets{})
		if stored := h.store.load(testToken); stored.Pending != nil && stored.Pending.AnsweredFailures != 0 && stored.Budgets != (Budgets{}) {
			t.Fatalf("the store holds %d answered failures beside budgets %+v: the answer's count landed without the end of the run", stored.Pending.AnsweredFailures, stored.Budgets)
		}
		if p := h.pending(); p.SendFailures != 1 {
			t.Fatalf("pending %+v, want the failed send counted in memory", p)
		}
		if lines := h.logs.lines("level=WARN",
			`msg="supervise: the failed send was not recorded on the delivery; settle writes it again"`,
			errBoom.Error()); len(lines) != 1 {
			t.Fatalf("logged %v, want the unwritten record named once", lines)
		}

		h.store.fail("PutDelivery", nil)
		h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})

		stored := h.store.load(testToken).Pending
		if stored == nil {
			t.Fatal("the store holds no delivery at all after the suspension settled")
		}
		if mem := h.pending(); stored.SendFailures != mem.SendFailures || stored.LastSendError != mem.LastSendError || stored.AnsweredFailures != mem.AnsweredFailures {
			t.Fatalf("the store holds %+v, want the record memory holds, %+v: the carried-past write is lost", stored, mem)
		}
		if budgets := h.store.load(testToken).Budgets; budgets.PromptFailures != 0 {
			t.Fatalf("stored budgets %+v once the store took the owed write, want the answer's end of the run", budgets)
		}
	})

	t.Run("the text a failed send records is cleaned and bounded", func(t *testing.T) {
		hugeRefusal := "the model provider refused the request: " +
			strings.Repeat("the prompt is too long for the model's context; ", 24000) +
			"and this is the last line of the megabyte"
		for _, tc := range []struct {
			name   string
			reason string
			want   string
			whole  string
		}{
			{name: "a NUL byte, which PostgreSQL refuses in text",
				reason: agentRefusalWithNUL,
				want:   promptRefusal(strings.ReplaceAll(agentRefusalWithNUL, "\x00", "\uFFFD")).Error()},
			{name: "a byte that begins no UTF-8 sequence",
				reason: agentRefusalWithRawByte,
				want:   promptRefusal(strings.ReplaceAll(agentRefusalWithRawByte, "\xff", "\uFFFD")).Error()},
			{name: "about a megabyte of the agent's answer",
				reason: hugeRefusal,
				want:   string([]rune(promptRefusal(hugeRefusal).Error())[:storetext.FarSideErrorRunes-1]) + "…",
				whole:  promptRefusal(hugeRefusal).Error()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := readyHarness(t)
				h.conn.FailPrompt(promptRefusal(tc.reason))

				h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})

				got := h.pending().LastSendError
				if got != tc.want {
					t.Fatalf("recorded %.300q, want %.300q", got, tc.want)
				}
				if !utf8.ValidString(got) || strings.ContainsRune(got, 0) || utf8.RuneCountInString(got) > storetext.FarSideErrorRunes {
					t.Fatalf("recorded %.300q of %d runes, want valid UTF-8, no NUL, and at most %d runes",
						got, utf8.RuneCountInString(got), storetext.FarSideErrorRunes)
				}
				if stored, ok := h.store.delivery(testToken); !ok || stored.LastSendError != got {
					t.Fatalf("stored delivery's text = %.300q (held %t), want the recorded text persisted with it",
						stored.LastSendError, ok)
				}
				records := h.records.of(promptRefusedLine)
				if len(records) != 1 || records[0].level != slog.LevelWarn {
					t.Fatalf("logged %d records of %q, want the refusal's one warning, however long its text", len(records), promptRefusedLine)
				}
				warned, _ := records[0].attr("error")
				delivery, _ := records[0].attr("delivery")
				if warned.String() != got {
					t.Fatalf("the warning carries %.300q, want the text the delivery records", warned.String())
				}
				var whole strings.Builder
				for i, part := range h.records.of(farSideErrorInFull) {
					number, _ := part.attr("part")
					of, _ := part.attr("of")
					partDelivery, _ := part.attr("delivery")
					text, _ := part.attr("error")
					if part.level != slog.LevelInfo || number.Kind() != slog.KindInt64 || number.Int64() != int64(i+1) ||
						of.String() != promptRefusedLine || partDelivery.String() != delivery.String() {
						t.Fatalf("part record %d is %s part %v of %q for delivery %v, want part %d at INFO of %q for delivery %v",
							i+1, part.level, number, of, partDelivery, i+1, promptRefusedLine, delivery)
					}
					whole.WriteString(text.String())
				}
				if whole.String() != tc.whole {
					t.Fatalf("the log's parts after the warning join to %d bytes ending %q, want the far side's whole text of %d bytes ending %q",
						whole.Len(), whole.String()[max(0, whole.Len()-48):], len(tc.whole), tc.whole[max(0, len(tc.whole)-48):])
				}
			})
		}
	})
}

func TestDeliveryRecordsItsFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fail    func(h *harness)
		succeed func(h *harness)
		text    string
	}{
		{name: "a prompt the agent refuses",
			fail:    func(h *harness) { h.conn.FailPrompt(promptRefusal(agentRefusal)) },
			succeed: func(h *harness) { h.conn.FailPrompt(nil) },
			text:    agentRefusal},
		{name: "a prompt the transport loses",
			fail:    func(h *harness) { h.conn.FailPrompt(errBoom) },
			succeed: func(h *harness) { h.conn.FailPrompt(nil) },
			text:    errBoom.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			tc.fail(h)

			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})

			first := h.clock.Now()
			p := h.pending()
			if p.SendFailures != 1 || !p.LastSendFailureAt.Equal(first) || !strings.Contains(p.LastSendError, tc.text) {
				t.Fatalf("pending after one failed send = %+v, want one failure at %v carrying %q", p, first, tc.text)
			}
			if !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending %+v, want the task left queued by the failed send", p)
			}
			if stored, ok := h.store.delivery(testToken); !ok || stored.SendFailures != 1 || !stored.LastSendFailureAt.Equal(first) {
				t.Fatalf("stored delivery = %+v (held %t), want the failure persisted with it", stored, ok)
			}

			h.advance(time.Second)
			second := h.clock.Now()
			h.observe(runtime.Alive)

			if p := h.pending(); p.SendFailures != 2 || !p.LastSendFailureAt.Equal(second) {
				t.Fatalf("pending after two failed sends = %+v, want two failures, the last at %v", p, second)
			}
			h.wantBudgets(Budgets{})

			tc.succeed(h)
			h.observe(runtime.Alive)
			h.must(StreamTurnStart{Claim: testToken})

			p = h.pending()
			if p.ConfirmedAt.IsZero() {
				t.Fatalf("pending %+v, want the turn that started to have confirmed it", p)
			}
			if p.SendFailures != 0 || !p.LastSendFailureAt.IsZero() || p.LastSendError != "" {
				t.Fatalf("pending after the send that reached a turn = %+v, want its failure record cleared", p)
			}
			if stored, ok := h.store.delivery(testToken); !ok || stored.SendFailures != 0 ||
				!stored.LastSendFailureAt.IsZero() || stored.LastSendError != "" {
				t.Fatalf("stored delivery = %+v (held %t), want the cleared record persisted", stored, ok)
			}
		})
	}
}

func TestAnAnswerAfterTheAcknowledgementIsAFailedSendOfTheTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(h *harness)
		read   bool
	}{
		{name: "the agent refuses the acknowledged prompt", answer: func(h *harness) {
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: agentRefusal,
				Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
		}},
		{name: "Oh My Pi runs no turn for the acknowledged prompt", read: true, answer: func(h *harness) {
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, AgentInvoked: false, Error: agentRefusal,
				Outcome: runtime.OutcomeNoTurnRun})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
			h.advance(time.Second)
			at := h.clock.Now()

			tc.answer(h)

			h.wantBudgets(Budgets{})
			h.wantState(StateReady)
			p := h.pending()
			if p.SendFailures != 1 || !p.LastSendFailureAt.Equal(at) || p.LastSendError != agentRefusal {
				t.Fatalf("pending after the answer = %+v, want one failed send at %v carrying %q", p, at, agentRefusal)
			}
			if !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() != tc.read {
				t.Fatalf("pending after the answer = %+v, want it unconfirmed and read %t", p, tc.read)
			}
			if stored, ok := h.store.delivery(testToken); !ok || stored.SendFailures != 1 || stored.LastSendError != agentRefusal {
				t.Fatalf("stored delivery = %+v (held %t), want the failed send persisted with it", stored, ok)
			}
			h.observe(runtime.Alive)
			if sent := h.wantPrompts(2)[1]; sent.DeliveryID != p.ID {
				t.Fatalf("the sweep sent %+v, want the task %s again", sent, p.ID)
			}
		})
	}
}

type answeredNotices struct {
	store *memStore
	mu    sync.Mutex
	told  []string
	fail  error
}

var errAnswerLost = errors.New("the store took the notice and its answer was lost")

func tellAnsweredNoticesOf(h *harness) *answeredNotices {
	n := &answeredNotices{store: h.store}
	h.deps.PromptAnswersReached = n.tell
	return n
}

func (n *answeredNotices) tell(_ context.Context, _ Claim, reason string) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail != nil {
		return false, n.fail
	}
	n.told = append(n.told, reason)
	return true, nil
}

func (n *answeredNotices) notices() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.told)
}

func (n *answeredNotices) set(fail error, lose bool) {
	n.mu.Lock()
	n.fail = fail
	n.mu.Unlock()
	n.store.mu.Lock()
	n.store.loseTold = lose
	n.store.mu.Unlock()
}

func wantAnsweredFailures(t *testing.T, h *harness, failures int, told bool) {
	t.Helper()
	if p := h.pending(); p.AnsweredFailures != failures || p.AnsweredTold != told {
		t.Fatalf("the pending task counts %d answered failures, told %t; want %d, told %t", p.AnsweredFailures, p.AnsweredTold, failures, told)
	}
	if stored, ok := h.store.delivery(h.token); !ok || stored.AnsweredFailures != failures || stored.AnsweredTold != told {
		t.Fatalf("the stored pending task = %+v (held %t), want %d answered failures, told %t", stored, ok, failures, told)
	}
}

func TestATaskWhoseSendsKeepFailingWithAnAnswerIsToldOnceAndStopsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	answers := tellAnsweredNoticesOf(h)
	h.restart()
	h.reach(StateReady)
	h.conn.FailPrompt(promptRefusal(agentRefusal))

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.observe(runtime.Alive)
	if got := answers.notices(); len(got) != 0 {
		t.Fatalf("told %q after two answered failures, want nothing yet", got)
	}
	h.observe(runtime.Alive)

	got := answers.notices()
	if len(got) != 1 {
		t.Fatalf("told %d times after three answered failures, want once: %q", len(got), got)
	}
	task := h.pending().ID
	for _, want := range []string{string(testToken), task, agentRefusal} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the notice's reason %q does not name %q", got[0], want)
		}
	}
	limit := h.m.deps.Limits.PromptFailures
	wantAnsweredFailures(t, h, limit, true)
	if p := h.pending(); p.SendFailures != limit {
		t.Errorf("the pending task records %d failed sends when the notice goes, want prompt_failure_limit %d", p.SendFailures, limit)
	}
	h.wantCalls("Suspend", 0)
	h.wantState(StateReady)

	h.observe(runtime.Alive)
	if got := answers.notices(); len(got) != 1 {
		t.Fatalf("told %d times after four answered failures, want still once", len(got))
	}

	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: testToken})
	taken := h.pending()
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: taken.ID, AgentInvoked: true, Error: "429 Too Many Requests", HTTPStatus: 429})
	if kept := h.pending(); kept.ID != taken.ID {
		t.Fatalf("pending after the provider error = %+v, want the same task kept", kept)
	}

	h.conn.FailPrompt(promptRefusal(agentRefusal))
	h.advance(promptRetryDelay(1))
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	if got := answers.notices(); len(got) != 1 {
		t.Fatalf("told %d times after three answered failures since the turn, want still once: a turn does not start the task's count again", len(got))
	}
	wantAnsweredFailures(t, h, limit+4, true)
	if p := h.pending(); p.SendFailures != limit {
		t.Errorf("the pending task records %d failed sends since the turn took it, want %d", p.SendFailures, limit)
	}
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})

	replaced := h.pending()
	if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 7, 0); err != nil || !retired {
		t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
	}
	h.must(RequestDeliver{Claim: testToken, Task: "the next task", Phase: phase.Implementing, Generation: 8})
	if p := h.pending(); p.ID == replaced.ID || p.Task != "the next task" {
		t.Fatalf("control: the claim holds %+v, want the next run's task in place of %s", p, replaced.ID)
	}
	wantAnsweredFailures(t, h, 1, false)
	h.observe(runtime.Alive)
	if got := answers.notices(); len(got) != 1 {
		t.Fatalf("told %d times after two answered failures of the new task, want still once: its count starts again", len(got))
	}
	h.observe(runtime.Alive)
	got = answers.notices()
	if len(got) != 2 {
		t.Fatalf("told %d times after three answered failures of the new task, want twice in all: its count starts again", len(got))
	}
	if !strings.Contains(got[1], h.pending().ID) {
		t.Errorf("the notice's reason %q does not name the new task %s", got[1], h.pending().ID)
	}
	wantAnsweredFailures(t, h, limit, true)
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})
}

func TestBusyAnswersAreNotCountedTowardTheTasksAnsweredFailureNotice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	answers := tellAnsweredNoticesOf(h)
	h.restart()
	h.reach(StateReady)
	h.conn.FailPrompt(busyRefusal())

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	for range 3 {
		h.observe(runtime.Alive)
	}
	if sent := len(h.prompts()); sent != 4 {
		t.Fatalf("the agent was sent the task %d times, want four busy answers before the refusals", sent)
	}
	if got := answers.notices(); len(got) != 0 {
		t.Fatalf("told %d times after four busy answers, want none: %q", len(got), got)
	}
	h.wantBudgets(Budgets{})

	h.conn.FailPrompt(promptRefusal(agentRefusal))
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	if got := answers.notices(); len(got) != 0 {
		t.Fatalf("told %d times after four busy answers and two refusals, want none: %q", len(got), got)
	}
	h.observe(runtime.Alive)
	got := answers.notices()
	if len(got) != 1 {
		t.Fatalf("told %d times after the third refusal, want once", len(got))
	}
	wantAnsweredFailures(t, h, h.m.deps.Limits.PromptFailures, true)
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})
}

func TestATasksAnsweredFailuresAndItsNoticeOutliveARestartAndARebuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		between func(t *testing.T, h *harness)
	}{
		{name: "a daemon restart", between: func(_ *testing.T, h *harness) { h.restart() }},
		{name: "a rebuild after a refused claim write", between: refuseAClaimWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			answers := tellAnsweredNoticesOf(h)
			h.restart()
			h.reach(StateReady)
			h.conn.FailPrompt(promptRefusal(agentRefusal))
			limit := h.m.deps.Limits.PromptFailures

			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			for range limit - 2 {
				h.observe(runtime.Alive)
			}
			wantAnsweredFailures(t, h, limit-1, false)
			tc.between(t, h)
			wantAnsweredFailures(t, h, limit-1, false)

			h.observe(runtime.Alive)
			if got := answers.notices(); len(got) != 1 {
				t.Fatalf("told %d times once the answered failures on both sides of the %s reach the limit, want once: %q", len(got), tc.name, got)
			}
			wantAnsweredFailures(t, h, limit, true)

			tc.between(t, h)
			for range limit {
				h.observe(runtime.Alive)
			}
			if got := answers.notices(); len(got) != 1 {
				t.Fatalf("told %d times after %d more answered failures past the %s, want still once: %q", len(got), limit, tc.name, got)
			}
			wantAnsweredFailures(t, h, 2*limit, true)
			h.wantCalls("Suspend", 0)
		})
	}
}

func TestAnAnsweredFailureNoticeThatWasNotWrittenIsToldAtTheNextSweepAndOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	answers := tellAnsweredNoticesOf(h)
	h.restart()
	h.reach(StateReady)
	h.conn.FailPrompt(promptRefusal(agentRefusal))
	limit := h.m.deps.Limits.PromptFailures
	answers.set(errBoom, false)

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	for range limit - 1 {
		h.observe(runtime.Alive)
	}
	if got := answers.notices(); len(got) != 0 {
		t.Fatalf("told %q though the notice's write failed", got)
	}
	wantAnsweredFailures(t, h, limit, false)

	answers.set(nil, true)
	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	if got := answers.notices(); len(got) != 1 {
		t.Fatalf("told %d times at the sweep after the failed write, want the owed notice once: %q", len(got), got)
	}
	if p := h.pending(); p.AnsweredTold {
		t.Fatalf("control: the pending task reads told %+v though the notice's answer was lost", p)
	}

	h.observe(runtime.Alive)
	if got := answers.notices(); len(got) != 1 {
		t.Fatalf("told %d times once the store held the mark the lost answer did not report, want still once: %q", len(got), got)
	}
	wantAnsweredFailures(t, h, limit, true)
}

func TestAnswersThatComeAfterTheTurnWaitRanOutCountOnTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	answers := tellAnsweredNoticesOf(h)
	h.restart()
	h.reach(StateReady)
	result := func(id, send string) {
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, SendID: send, AgentInvoked: false, Error: agentRefusal,
			Outcome: runtime.OutcomeNoTurnRun})
	}
	refusal := func(id, send string) {
		h.must(StreamLateRefusal{Claim: testToken, DeliveryID: id, SendID: send, Error: agentRefusal,
			Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
	}

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	for i, answer := range []func(id, send string){result, refusal, result, refusal} {
		if i > 0 {
			h.observe(runtime.Alive)
		}
		sent := h.wantPrompts(i + 1)[i]
		h.advance(testRPC)
		h.wantBudgets(Budgets{PromptFailures: 1})
		answer(sent.DeliveryID, sent.SendID)
		h.wantBudgets(Budgets{})
	}

	got := answers.notices()
	if len(got) != 1 {
		t.Fatalf("told %d times after four answers that came after their turn waits ran out, want once: %q", len(got), got)
	}
	if !strings.Contains(got[0], agentRefusal) {
		t.Errorf("the notice's reason %q does not quote the last answer %q", got[0], agentRefusal)
	}
	wantAnsweredFailures(t, h, 4, true)
	if p := h.pending(); p.SendFailures != 4 || !strings.Contains(p.LastSendError, agentRefusal) {
		t.Errorf("the pending task records %d failed sends, the last %q; want the four late answers, the last naming %q", p.SendFailures, p.LastSendError, agentRefusal)
	}
	h.wantCalls("Suspend", 0)
}

func TestANoTurnResultBeforeItsAcknowledgementIsSentAgainAtTheNextSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated, id, send := h.sendGated(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: id, SendID: send, AgentInvoked: false,
		Error: agentRefusal, Outcome: runtime.OutcomeNoTurnRun}); err != nil {
		t.Fatalf("the result: %v", err)
	}
	gated.release <- struct{}{}
	h.releaseSend(gated)

	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the prompts are %+v after the acknowledgement of the answered send, want the one send: the answered failure goes again at the next sweep", prompts)
	}
	h.observe(runtime.Alive)
	if prompts := gated.Prompts(); len(prompts) != 2 || prompts[1].DeliveryID != id {
		t.Fatalf("the prompts are %+v after the sweep, want the task %s sent again", prompts, id)
	}
}

func TestAnAcknowledgementOfASendAnsweredAcrossARebuildArmsNoTurnWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before bool
		answer func(h *harness, id, send string) error
	}{
		{name: "Oh My Pi runs no turn for it", answer: func(h *harness, id, send string) error {
			return h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: id, SendID: send, AgentInvoked: false,
				Error: agentRefusal, Outcome: runtime.OutcomeNoTurnRun})
		}},
		{name: "the agent refuses it", answer: func(h *harness, id, send string) error {
			return h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: id, SendID: send, Error: agentRefusal,
				Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the shim replays the agent's refusal of it after the rebuild", answer: func(h *harness, id, send string) error {
			return h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: id, SendID: send, Error: agentRefusal,
				Outcome: runtime.OutcomePromptRefused, Replayed: true, ConnSequence: liveSequence(h)})
		}},
		{name: "the shim replays the agent's refusal of it before the rebuild", before: true, answer: func(h *harness, id, send string) error {
			return h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: id, SendID: send, Error: agentRefusal,
				Outcome: runtime.OutcomePromptRefused, Replayed: true, ConnSequence: liveSequence(h)})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, history := range []struct {
				name    string
				earlier int
			}{
				{name: "no earlier send of the task"},
				{name: "a full history of earlier sends of the task", earlier: maxIssuedSends},
			} {
				t.Run(history.name, func(t *testing.T) {
					h := newHarness(t)
					h.reach(StateReady)
					var start Event = RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7}
					if history.earlier > 0 {
						h.conn.FailPrompt(promptRefusal(agentRefusal))
						h.must(start)
						for range history.earlier - 1 {
							h.observe(runtime.Alive)
						}
						h.wantPrompts(history.earlier)
						if stored, _ := h.store.delivery(testToken); len(stored.IssuedSends) != history.earlier {
							t.Fatalf("the store holds %d issued sends of the task, want the %d earlier ones", len(stored.IssuedSends), history.earlier)
						}
						start = h.sweepEvent()
					}
					gated, id, send := h.sendGated(start)
					if tc.before {
						if err := tc.answer(h, id, send); err != nil {
							t.Fatalf("the answer: %v", err)
						}
					}
					h.store.fail("PutClaim", checkRefusal())
					if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Uncertain, At: h.clock.Now()}}); err == nil {
						t.Fatal("the uncertain observation's claim write was not refused")
					}
					h.store.fail("PutClaim", nil)
					if lines := h.records.of(RereadLine); len(lines) != 1 {
						t.Fatalf("the claim was read again %d times after the refused write, want once", len(lines))
					}
					h.clock.Advance(testProbe)

					if !tc.before {
						if err := tc.answer(h, id, send); err != nil {
							t.Fatalf("the answer: %v", err)
						}
					}
					h.releaseSend(gated)
					h.advance(2 * testRPC)

					h.wantBudgets(Budgets{})
					if p := h.pending(); p.AnsweredFailures != history.earlier+1 {
						t.Fatalf("the task counts %d answered failures, want the %d earlier ones and the one answer of the send in flight", p.AnsweredFailures, history.earlier)
					}
				})
			}
		})
	}
}

func liveSequence(h *harness) uint64 {
	conn, _ := h.conns.Conn(testToken)
	return conn.Sequence()
}

func TestARepeatedAnswerChangesNoWaitNoRunAndNoCount(t *testing.T) {
	t.Parallel()
	refusal := func(h *harness, id, send string) {
		h.must(StreamLateRefusal{Claim: testToken, DeliveryID: id, SendID: send, Error: agentRefusal,
			Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
	}
	result := func(h *harness, id, send string) {
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, SendID: send, AgentInvoked: false, Error: agentRefusal,
			Outcome: runtime.OutcomeNoTurnRun})
	}
	for _, tc := range []struct {
		name    string
		rebuild bool
		repeat  func(h *harness, id, send string)
	}{
		{name: "a refusal repeated under a newer mark", repeat: refusal},
		{name: "a no-turn result repeated under a newer mark", repeat: result},
		{name: "a refusal repeated under a newer mark after a rebuild", rebuild: true, repeat: refusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			first := h.wantPrompts(1)[0]
			refusal(h, first.DeliveryID, first.SendID)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.wantPrompts(3)
			h.wantBudgets(Budgets{PromptFailures: 1})
			wantAnsweredFailures(t, h, 1, false)
			if tc.rebuild {
				refuseAClaimWrite(t, h)
			}

			tc.repeat(h, first.DeliveryID, first.SendID)

			h.wantBudgets(Budgets{PromptFailures: 1})
			wantAnsweredFailures(t, h, 1, false)
			if !tc.rebuild {
				h.advance(testRPC)
				h.wantBudgets(Budgets{PromptFailures: 2})
			}
		})
	}
}

func TestAnAnswerToASendIssuedBeforeARestartCountsOnce(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	sent := h.wantPrompts(1)[0]
	refusal := func() {
		t.Helper()
		h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent.DeliveryID, SendID: sent.SendID, Error: agentRefusal,
			Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
	}

	h.restart()
	refusal()
	wantAnsweredFailures(t, h, 1, false)
	refusal()
	wantAnsweredFailures(t, h, 1, false)

	h.restart()
	refusal()
	wantAnsweredFailures(t, h, 1, false)
}

const repeatedAnswerLine = "supervise: the answer repeats one this daemon read already for the same send; it changes nothing"

func TestABusyAnswersReplayAfterARestartIsARepeat(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.conn.FailPrompt(busyRefusal())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	busy := h.wantPrompts(1)[0]
	wantAnsweredFailures(t, h, 0, false)
	if stored, _ := h.store.delivery(testToken); !slices.ContainsFunc(stored.IssuedSends, func(s IssuedSend) bool { return s.Request == busy.SendID && s.Answered }) {
		t.Fatalf("after the prompt's busy refusal the store holds the sends %+v, want %s marked answered", stored.IssuedSends, busy.SendID)
	}

	h.conn.FailPrompt(nil)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.restart()
	if state := h.claim().State; state == StateWorking {
		t.Fatalf("control: the restarted claim is %s, so a replay would read as busy whatever the mark says", state)
	}
	repeats := len(h.records.of(repeatedAnswerLine))
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: busy.DeliveryID, SendID: busy.SendID, Error: agentRefusal,
		Outcome: runtime.OutcomePromptRefused, Replayed: true, ConnSequence: liveSequence(h)})
	if got := len(h.records.of(repeatedAnswerLine)) - repeats; got != 1 {
		t.Fatalf("the replay of the busy refusal logged %d repeat lines, want one: its stored mark makes it a repeat", got)
	}
	wantAnsweredFailures(t, h, 0, false)
}

func TestASendIsStoredBeforeItsPromptGoesOut(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	gated, _, send := h.sendGated(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	if stored, _ := h.store.delivery(testToken); !slices.ContainsFunc(stored.IssuedSends, func(s IssuedSend) bool { return s.Request == send }) {
		t.Fatalf("while the prompt is out the store holds the sends %+v, want %s among them", stored.IssuedSends, send)
	}
	h.releaseSend(gated)

	h.conns.Register(testToken, h.conn)
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptFailures: 1})
	h.store.fail("PutDelivery", errBoom)
	h.observe(runtime.Alive)
	if prompts := h.prompts(); len(prompts) != 0 {
		t.Fatalf("the agent was sent %+v while the store would not record the send, want no prompt", prompts)
	}
	h.store.fail("PutDelivery", nil)
	h.observe(runtime.Alive)
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != h.pending().ID {
		t.Fatalf("once the store took the send the agent was sent %+v, want the task again", sent)
	}
}

func TestAnAnswerToTheOldestSendCountsAfterASendTheStoreDidNotRecord(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	oldest := h.wantPrompts(1)[0]
	h.advance(testRPC)
	h.conn.FailPrompt(promptRefusal(agentRefusal))
	for range maxIssuedSends - 1 {
		h.observe(runtime.Alive)
	}
	h.wantPrompts(maxIssuedSends)
	wantAnsweredFailures(t, h, maxIssuedSends-1, false)

	h.store.fail("PutDelivery", errBoom)
	h.observe(runtime.Alive)
	h.store.fail("PutDelivery", nil)
	if prompts := h.prompts(); len(prompts) != maxIssuedSends {
		t.Fatalf("the agent was sent %d prompts, want %d: the send the store did not record went out", len(prompts), maxIssuedSends)
	}
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: oldest.DeliveryID, SendID: oldest.SendID, Error: agentRefusal,
		Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
	wantAnsweredFailures(t, h, maxIssuedSends, false)
}

func TestTheStoreNeverHoldsAnAnswersMarkWithoutTheEndOfTheSilentRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fail     error
		repaired bool
		after    func(h *harness)
	}{
		{name: "a refused write, which rebuilds the machine from the row", fail: checkRefusal(), after: func(h *harness) {
			h.store.fail("PutClaim", nil)
			h.advance(testProbe)
		}},
		{name: "a write the store did not take, a sweep while it is still owed, and a crash before it is made", fail: errBoom, after: func(h *harness) {
			_ = h.handle(h.sweepEvent())
			h.store.fail("PutClaim", nil)
			h.restart()
		}},
		{name: "a write the store did not take, an answer at the zero run to the next send while it is still owed, and a crash before it is made", fail: errBoom, after: func(h *harness) {
			before := len(h.prompts())
			_ = h.handle(h.sweepEvent())
			prompts := h.prompts()
			if len(prompts) != before+1 {
				h.t.Fatalf("the sweep while the write is owed sent %d prompts, want one: the next send is the answer this case needs", len(prompts)-before)
			}
			next := prompts[before]
			_ = h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: next.DeliveryID, SendID: next.SendID, Error: agentRefusal,
				Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
			h.store.fail("PutClaim", nil)
			h.restart()
		}},
		{name: "a write the store did not take, which the claim repair makes at the next sweep", fail: errBoom, repaired: true, after: func(h *harness) {
			h.store.fail("PutClaim", nil)
			_ = h.handle(h.sweepEvent())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, answered := range []struct {
				name string
				run  int
				send func(h *harness) (delivery, send string)
			}{
				{name: "an answer after its turn wait ran out, which settles before any take-back", run: 2, send: func(h *harness) (string, string) {
					h.advance(testRPC)
					h.observe(runtime.Alive)
					h.advance(testRPC)
					h.observe(runtime.Alive)
					third := h.wantPrompts(3)[2]
					return third.DeliveryID, third.SendID
				}},
				{name: "an answer to a send made after a restart, which takes its task back before it settles", run: 1, send: func(h *harness) (string, string) {
					h.advance(testRPC)
					h.restart()
					h.observe(runtime.Alive)
					second := h.wantPrompts(2)[1]
					return second.DeliveryID, second.SendID
				}},
			} {
				t.Run(answered.name, func(t *testing.T) {
					h := readyHarness(t)
					h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
					delivery, send := answered.send(h)
					h.wantBudgets(Budgets{PromptFailures: answered.run})
					refusal := func() error {
						return h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: delivery, SendID: send, Error: agentRefusal,
							Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
					}

					h.store.fail("PutClaim", tc.fail)
					if err := refusal(); err == nil {
						t.Fatal("the settlement's write was not refused: this test proves nothing")
					}
					tc.after(h)

					run := answered.run
					if tc.repaired {
						run = 0
					}
					stored := h.store.load(testToken)
					if stored.Pending == nil {
						t.Fatal("the store holds no pending task")
					}
					marked := slices.ContainsFunc(stored.Pending.IssuedSends, func(s IssuedSend) bool { return s.Answered })
					if marked || stored.Pending.AnsweredFailures != 0 || stored.Budgets.PromptFailures != run {
						t.Fatalf("the row holds the answer's mark %t, %d answered failures and a run of %d silent failures; want no mark and no count beside a run of %d",
							marked, stored.Pending.AnsweredFailures, stored.Budgets.PromptFailures, run)
					}
					if c := h.claim(); c.Budgets.PromptFailures != run || c.Pending.AnsweredFailures != 0 {
						t.Fatalf("the machine holds %+v and %d answered failures, want the row's run of %d and none", c.Budgets, c.Pending.AnsweredFailures, run)
					}

					if err := refusal(); err != nil {
						t.Fatalf("the replayed answer: %v", err)
					}
					h.wantBudgets(Budgets{})
					wantAnsweredFailures(t, h, 1, false)
					stored = h.store.load(testToken)
					if !slices.ContainsFunc(stored.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == send && s.Answered }) || stored.Budgets.PromptFailures != 0 {
						t.Fatalf("after the replay the row holds the sends %+v beside a run of %d, want %s marked beside none", stored.Pending.IssuedSends, stored.Budgets.PromptFailures, send)
					}
				})
			}
		})
	}
}

func TestTheNoticeWaitsForTheSettlementWrite(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	answers := tellAnsweredNoticesOf(h)
	h.restart()
	h.reach(StateReady)
	h.conn.FailPrompt(promptRefusal(agentRefusal))
	limit := h.m.deps.Limits.PromptFailures

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	for range limit - 2 {
		h.observe(runtime.Alive)
	}
	wantAnsweredFailures(t, h, limit-1, false)

	h.store.fail("PutClaim", errBoom)
	_ = h.handle(h.sweepEvent())
	prompts := h.prompts()
	if len(prompts) != limit {
		t.Fatalf("the agent was sent %d prompts, want %d: the answer that reaches the limit is the one this test needs", len(prompts), limit)
	}
	if got := answers.notices(); len(got) != 0 {
		t.Errorf("the architect was told %d times though the write of the answer that reached the limit failed", len(got))
	}
	last := prompts[limit-1].SendID
	if stored, _ := h.store.delivery(testToken); stored.SendFailures != limit {
		t.Fatalf("control: the store records %d failed sends, want %d: the answer that reaches the limit was not read", stored.SendFailures, limit)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.AnsweredFailures != limit-1 || stored.AnsweredTold ||
		slices.ContainsFunc(stored.IssuedSends, func(s IssuedSend) bool { return s.Request == last && s.Answered }) {
		t.Fatalf("the stored pending task = %+v (held %t), want %d answered failures, not told, and %s unmarked", stored, ok, limit-1, last)
	}
}

func TestAnswersUnderSendsTheDaemonNeverIssuedRaiseNoNotice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	answers := tellAnsweredNoticesOf(h)
	h.restart()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	id := h.pending().ID
	for _, forged := range []string{"a", "b", "c"} {
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, SendID: id + ".forged-" + forged, AgentInvoked: false,
			Error: agentRefusal, Outcome: runtime.OutcomeNoTurnRun})
	}
	if got := answers.notices(); len(got) != 0 {
		t.Fatalf("told %q after three results under sends the daemon never issued, want nothing", got)
	}
	wantAnsweredFailures(t, h, 0, false)
}
