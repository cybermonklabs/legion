package supervise

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const agentRefusalWithNUL = "the model provider refused the request:\x00 the prompt is too long for the model's context"

const agentRefusalWithRawByte = "the model provider refused the request:\xff the prompt is too long for the model's context"

const unknownPublishLine = "supervise: the task publish outcome is unknown; the delivery waits"

func readyHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	return h
}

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

func TestPlainPublishErrorLeavesTheOutcomeUnknown(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	failPublishes(h, errBoom)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", ID: "row-1", Generation: 7})

	h.wantPrompts(1)
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.EventID != "" || !p.ConfirmedAt.IsZero() || p.LastSendError != errBoom.Error() {
		t.Fatalf("pending %+v, want an untaken task with the original publish error", p)
	}
	if lines := h.logs.lines("level=WARN", "the task publish outcome is unknown", errBoom.Error()); len(lines) != 1 {
		t.Fatalf("unknown-outcome warnings = %v, want one carrying the publish error", lines)
	}
}

type lateDeliveryStore struct {
	*memStore
	mu     sync.Mutex
	owed   []func() error
	landed bool
}

func (s *lateDeliveryStore) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	return s.later(func() error { return s.memStore.PutDelivery(ctx, token, d) })
}

func (s *lateDeliveryStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) (bool, error) {
	return c.Over, s.later(func() error {
		_, err := s.memStore.PutClaimAndDelivery(ctx, c, d)
		return err
	})
}

func (s *lateDeliveryStore) later(write func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.landed {
		return write()
	}
	s.owed = append(s.owed, write)
	return nil
}

func (s *lateDeliveryStore) land() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.landed = true
	var failed error
	for _, write := range s.owed {
		failed = errors.Join(failed, write())
	}
	s.owed = nil
	return failed
}

func TestATasksDeliveryIsStoredBeforeItsPublishGoesOut(t *testing.T) {
	t.Parallel()
	for _, task := range []struct {
		name    string
		deliver RequestDeliver
	}{
		{"a task written on its own", RequestDeliver{Claim: testToken, ID: "row-1", Task: "the task",
			Phase: phase.Implementing, Generation: 7}},
		{"an assignment written with its claim", RequestDeliver{Claim: testToken, ID: "row-1", Task: "the task",
			Phase: phase.Implementing, Generation: 7, Entry: 1, PhaseAssignment: true, PhaseAssignmentEntry: 1}},
	} {
		for _, late := range []bool{false, true} {
			name := task.name
			if late {
				name = "control: " + task.name + ", which lands only after the publish"
			}
			t.Run(name, func(t *testing.T) {
				h := newBareHarness(t)
				store := &lateDeliveryStore{memStore: h.store, landed: !late}
				h.deps.Store = store
				if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
					t.Fatal(err)
				}
				h.start(queuedClaim())
				h.reach(StateReady)
				var atPublish Delivery
				var held bool
				h.tasks.answerWith(func(taskPublish) (string, error) {
					atPublish, held = h.store.delivery(testToken)
					return session, store.land()
				})

				h.must(task.deliver)

				h.wantPrompts(1)
				if stored := held && atPublish.ID == task.deliver.ID && atPublish.Task == task.deliver.Task; stored == late {
					t.Fatalf("as the publish went out the store held %+v (held %t); want the task's delivery stored by then = %t", atPublish, held, !late)
				}
				if after, ok := h.store.delivery(testToken); !ok || after.ID != task.deliver.ID || after.EventID == "" {
					t.Fatalf("after the publish's answer the store holds %+v (held %t), want %s with the event id of its message", after, ok, task.deliver.ID)
				}
			})
		}
	}

	t.Run("a delivery the store refuses is not published until the store takes it", func(t *testing.T) {
		h := readyHarness(t)
		deliver := RequestDeliver{Claim: testToken, ID: "row-1", Task: "the task", Phase: phase.Implementing, Generation: 7}
		h.store.fail("PutDelivery", errBoom)
		if err := h.handle(deliver); !errors.Is(err, errBoom) {
			t.Fatalf("the delivery the store would not take returned %v, want %v", err, errBoom)
		}
		h.observe(runtime.Alive)
		h.wantPrompts(0)

		h.store.fail("PutDelivery", nil)
		h.must(deliver)
		if sent := h.wantPrompts(1)[0]; sent.DeliveryID != "row-1" {
			t.Fatalf("once the store took the delivery the daemon published %+v, want row-1", sent)
		}
	})
}
