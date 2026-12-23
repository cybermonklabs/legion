package supervise

import (
	"log/slog"
	"strings"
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

// The whole split a failed send is charged on, in one table: the prompt budget pays for the answer
// the agent gave about this very task — a prompt it refused — and for nothing else. A frame the
// transport lost says nothing about the task or the agent, costs nothing, and is retried for as
// long as it keeps failing. Charging it would retire a healthy worker for its cluster's weather;
// not charging the refusal leaves a claim re-sending for ever, which is what held two planning
// tasks 31 and 33 hours (INFRA-1480).
//
// Each row names its own failure in the log, the uncharged one included: an operator reading a
// claim that waits is told whether the agent refused the prompt or the prompt was lost on the
// way, which are looked for in different places.
func TestDeliveryBudgets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fail    func(h *harness)
		logged  string
		text    string
		budgets Budgets
	}{
		{name: "the agent refuses the prompt",
			fail:    func(h *harness) { h.conn.RefusePrompt("the model provider refused the request") },
			logged:  `msg="` + promptRefusedLine + `"`,
			text:    "the model provider refused the request",
			budgets: Budgets{PromptFailures: 1}},
		{name: "the transport loses the prompt",
			fail:   func(h *harness) { h.conn.FailPrompt(errBoom) },
			logged: `msg="supervise: the prompt was lost to the transport; the delivery waits"`, text: errBoom.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			tc.fail(h)

			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})

			h.wantBudgets(tc.budgets)
			if p := h.pending(); p.Task != "the task" || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending %+v, want the task waiting unread for the next send", p)
			}
			if lines := h.logs.lines("level=WARN", tc.logged, tc.text); len(lines) != 1 {
				t.Fatalf("logged %v, want one warning naming %q and carrying %q", lines, tc.logged, tc.text)
			}
		})
	}

	t.Run("consecutive refused prompts end in a failed claim", func(t *testing.T) {
		h := readyHarness(t)
		h.conn.FailPrompt(promptRefusal(agentRefusal))

		h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
		h.observe(runtime.Alive)
		h.wantBudgets(Budgets{PromptFailures: 2})
		h.observe(runtime.Alive)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{PromptRetires: 1})
		h.wantCalls("Suspend", 1)
		h.relaunched()
		h.observe(runtime.Alive)
		h.observe(runtime.Alive)

		h.wantState(StateFailed)
		h.wantBudgets(Budgets{PromptFailures: 3, PromptRetires: 2})
		h.wantPrompts(6)
		if lines := h.logs.lines("level=WARN", `msg="`+promptRefusedLine+`"`, agentRefusal); len(lines) != 6 {
			t.Fatalf("logged %d prompt refusals, want one per send naming the agent's own words:\n%s",
				len(lines), strings.Join(lines, "\n"))
		}
		if p := h.pending(); p.Task != "the task" {
			t.Fatalf("pending %+v, want the undelivered task kept on the failed claim", p)
		}
	})

	t.Run("a refused prompt is charged though its record is not written", func(t *testing.T) {
		h := readyHarness(t)
		h.conn.FailPrompt(promptRefusal(agentRefusalWithNUL))

		h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
		h.wantBudgets(Budgets{PromptFailures: 1})

		h.store.fail("PutDelivery", errBoom)
		h.observe(runtime.Alive)

		h.wantBudgets(Budgets{PromptFailures: 2})
		if p := h.pending(); p.SendFailures != 2 {
			t.Fatalf("pending %+v, want the second failed send counted in memory", p)
		}
		if lines := h.logs.lines("level=WARN",
			`msg="supervise: the failed send was not recorded on the delivery; settle writes it again and the charge goes on"`,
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

// Every send that fails is recorded on the pending task itself — how many have failed, when the
// last of them failed by the machine's clock, and the error it failed with — and the record is
// kept for a failure the budget charged and for one it did not. The uncharged failures are the
// ones it exists for: a transport loss costs nothing and is retried for ever, so without this the
// only trace of a claim waiting days on a send that never lands is a log line inside its pod. A
// send that reaches a turn clears all three, so what an operator reads on a pending task is the
// run of failures standing in the way of the send it is still waiting for.
func TestDeliveryRecordsItsFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fail    func(h *harness)
		succeed func(h *harness)
		text    string
		charged Budgets
	}{
		{name: "a prompt the agent refuses, which is charged",
			fail:    func(h *harness) { h.conn.FailPrompt(promptRefusal(agentRefusal)) },
			succeed: func(h *harness) { h.conn.FailPrompt(nil) },
			text:    agentRefusal,
			charged: Budgets{PromptFailures: 2}},
		{name: "a prompt the transport loses, which is not",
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
			h.wantBudgets(tc.charged)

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
