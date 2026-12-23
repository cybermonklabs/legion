package supervise

// A failed publish leaves the task owed, and its record explains why nothing reached the agent.

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// PostgreSQL rejects a NUL even in otherwise valid UTF-8.
const agentRefusalWithNUL = "the model provider refused the request:\x00 the prompt is too long for the model's context"

const agentRefusalWithRawByte = "the model provider refused the request:\xff the prompt is too long for the model's context"

const unknownPublishLine = "supervise: the task publish outcome is unknown; the delivery waits"

func readyHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	return h
}

// An unknown outcome or a publication to another session says nothing about the agent.
func TestFailedTaskPublishesChargeNoBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fail   func(h *harness)
		logged string
		text   string
	}{
		{name: "the publish outcome is unknown",
			fail: func(h *harness) {
				h.tasks.answerWith(func(taskPublish) (string, error) { return "", errBoom })
			},
			logged: `msg="supervise: the task publish outcome is unknown; the delivery waits"`, text: errBoom.Error()},
		{name: "the listener stores the task for another session than the claim's",
			fail: func(h *harness) {
				h.tasks.answerWith(func(taskPublish) (string, error) { return "other-session", nil })
			},
			logged: `msg="supervise: the task was not published; the delivery waits"`, text: "other-session"},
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

	t.Run("an unwritten failed publish's record is retried", func(t *testing.T) {
		h := readyHarness(t)
		failPublishes(h, errors.New(agentRefusalWithNUL))

		h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
		h.wantBudgets(Budgets{})

		h.store.fail("PutDelivery", errBoom)
		h.observe(runtime.Alive)

		h.wantBudgets(Budgets{})
		if p := h.pending(); p.SendFailures != 2 {
			t.Fatalf("pending %+v, want the second failed send counted in memory", p)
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

	// (storetext.FarSideError). The bounded warning carries what the store holds; the full text
	// is logged separately when the limit cuts it.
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
				want:   strings.ReplaceAll(agentRefusalWithNUL, "\x00", "\uFFFD")},
			{name: "a byte that begins no UTF-8 sequence",
				reason: agentRefusalWithRawByte,
				want:   strings.ReplaceAll(agentRefusalWithRawByte, "\xff", "\uFFFD")},
			{name: "about a megabyte of the agent's answer",
				reason: hugeRefusal,
				want:   string([]rune(hugeRefusal)[:storetext.FarSideErrorRunes-1]) + "…",
				whole:  hugeRefusal},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := readyHarness(t)
				failPublishes(h, errors.New(tc.reason))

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
				records := h.records.of(unknownPublishLine)
				if len(records) != 1 || records[0].level != slog.LevelWarn {
					t.Fatalf("logged %d records of %q, want one warning however long its text", len(records), unknownPublishLine)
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
						of.String() != unknownPublishLine || partDelivery.String() != delivery.String() {
						t.Fatalf("part record %d is %s part %v of %q for delivery %v, want part %d at INFO of %q for delivery %v",
							i+1, part.level, number, of, partDelivery, i+1, unknownPublishLine, delivery)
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

// Every failed publish is recorded; only the agent's take clears the record.
func TestDeliveryRecordsItsFailures(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	failPublishes(h, errBoom)

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})

	first := h.clock.Now()
	p := h.pending()
	if p.SendFailures != 1 || !p.LastSendFailureAt.Equal(first) || !strings.Contains(p.LastSendError, errBoom.Error()) {
		t.Fatalf("pending after one failed send = %+v, want one failure at %v carrying %q", p, first, errBoom)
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
	h.tasks.answerWith(nil)
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: testToken})
	h.take()

	p = h.pending()
	if p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the agent's take to have confirmed it", p)
	}
	if p.SendFailures != 0 || !p.LastSendFailureAt.IsZero() || p.LastSendError != "" {
		t.Fatalf("pending after the agent took the published task = %+v, want its failure record cleared", p)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.SendFailures != 0 ||
		!stored.LastSendFailureAt.IsZero() || stored.LastSendError != "" {
		t.Fatalf("stored delivery = %+v (held %t), want the cleared record persisted", stored, ok)
	}
}

func TestPlainPublishErrorLeavesTheOutcomeUnknown(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	failPublishes(h, errBoom)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", ID: "row-1", Generation: 7})

	h.advance(time.Second)
	h.wantPrompts(1)
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.EventID != "" || !p.ConfirmedAt.IsZero() || p.LastSendError != errBoom.Error() {
		t.Fatalf("pending %+v, want an untaken task with the original publish error", p)
	}
	if lines := h.logs.lines("level=WARN", "the task publish outcome is unknown", errBoom.Error()); len(lines) != 1 {
		t.Fatalf("unknown-outcome warnings = %v, want one carrying the publish error", lines)
	}
}
