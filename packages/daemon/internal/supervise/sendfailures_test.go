package supervise

import (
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

		h.conn.FailPrompt(promptRefusal(agentRefusalWithNUL))
		h.store.fail("PutDelivery", errBoom)
		h.observe(runtime.Alive)

		h.wantBudgets(Budgets{})
		if stored := h.store.load(testToken).Budgets; stored != (Budgets{}) {
			t.Fatalf("stored budgets %+v, want the answer's end of the run written though the record was not", stored)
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
		if mem := h.pending(); stored.SendFailures != mem.SendFailures || stored.LastSendError != mem.LastSendError {
			t.Fatalf("the store holds %+v, want the record memory holds, %+v: the carried-past write is lost", stored, mem)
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

func TestATaskWhoseSendsKeepFailingWithAnAnswerIsToldOnceAndStopsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var mu sync.Mutex
	var told []string
	h.deps.PromptAnswersReached = func(_ Claim, reason string) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, reason)
	}
	h.restart()
	h.reach(StateReady)
	notices := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(told)
	}
	h.conn.FailPrompt(promptRefusal(agentRefusal))

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 0 {
		t.Fatalf("told %q after two answered failures, want nothing yet", got)
	}
	h.observe(runtime.Alive)

	got := notices()
	if len(got) != 1 {
		t.Fatalf("told %d times after three answered failures, want once: %q", len(got), got)
	}
	task := h.pending().ID
	for _, want := range []string{string(testToken), task, agentRefusal, "3 sends of this task have failed"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the notice's reason %q does not name %q", got[0], want)
		}
	}
	h.wantCalls("Suspend", 0)
	h.wantState(StateReady)

	h.observe(runtime.Alive)
	if got := notices(); len(got) != 1 {
		t.Fatalf("told %d times after four answered failures, want still once", len(got))
	}

	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: testToken})
	taken := h.pending()
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: taken.ID, AgentInvoked: true, Error: "429 Too Many Requests", HTTPStatus: 429})
	if kept := h.pending(); !kept.QueuedAt.Equal(taken.QueuedAt) {
		t.Fatalf("pending after the provider error = %+v, want the same task kept", kept)
	}

	h.conn.FailPrompt(promptRefusal(agentRefusal))
	h.advance(promptRetryDelay(1))
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 1 {
		t.Fatalf("told %d times after two answered failures since the turn, want still once", len(got))
	}
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 2 {
		t.Fatalf("told %d times after three answered failures since the turn, want twice in all", len(got))
	}
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})

	replaced := h.pending()
	if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 7, 0); err != nil || !retired {
		t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
	}
	h.must(RequestDeliver{Claim: testToken, Task: "the next task", Phase: phase.Implementing, Generation: 8})
	if p := h.pending(); p.QueuedAt.Compare(replaced.QueuedAt) <= 0 || p.Task != "the next task" {
		t.Fatalf("control: the claim holds %+v, want the next run's task queued after %v", p, replaced.QueuedAt)
	}
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 2 {
		t.Fatalf("told %d times after two answered failures of the new task, want still twice: its count starts again", len(got))
	}
	h.observe(runtime.Alive)
	got = notices()
	if len(got) != 3 {
		t.Fatalf("told %d times after three answered failures of the new task, want three times in all: its count starts again", len(got))
	}
	for _, want := range []string{h.pending().ID, "3 sends of this task have failed"} {
		if !strings.Contains(got[2], want) {
			t.Errorf("the notice's reason %q does not name %q", got[2], want)
		}
	}
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})
}

func TestBusyAnswersAreNotCountedTowardTheTasksAnsweredFailureNotice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var mu sync.Mutex
	var told []string
	h.deps.PromptAnswersReached = func(_ Claim, reason string) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, reason)
	}
	h.restart()
	h.reach(StateReady)
	notices := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(told)
	}
	h.conn.FailPrompt(busyRefusal())

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	for range 3 {
		h.observe(runtime.Alive)
	}
	if sent := len(h.prompts()); sent != 4 {
		t.Fatalf("the agent was sent the task %d times, want four busy answers before the refusals", sent)
	}
	if got := notices(); len(got) != 0 {
		t.Fatalf("told %d times after four busy answers, want none: %q", len(got), got)
	}
	h.wantBudgets(Budgets{})

	h.conn.FailPrompt(promptRefusal(agentRefusal))
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 0 {
		t.Fatalf("told %d times after four busy answers and two refusals, want none: %q", len(got), got)
	}
	h.observe(runtime.Alive)
	got := notices()
	if len(got) != 1 {
		t.Fatalf("told %d times after the third refusal, want once", len(got))
	}
	if !strings.Contains(got[0], "3 sends of this task have failed") {
		t.Errorf("the notice's reason %q counts other than the three refusals", got[0])
	}
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})
}
