package supervise

// A send that never reaches a turn costs the claim's prompt budget nothing, which only a prompt
// the agent acknowledged and never answered spends, and leaves one mark: the pending task's record
// of every failed send. These tests pin both.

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

// providerRefusal is what the agent answers a prompt with when its model provider refused the
// request: the far side's own words.
const providerRefusal = "the model provider refused the request: the organization's rate limit was " +
	"exceeded after 31m of retries"

// providerRefusalWithNUL is that same answer with a NUL byte in it, which is what reaches the
// daemon when the far side's JSON holds a `\u0000`: Oh My Pi decodes it into the `error` string.
// PostgreSQL refuses a NUL in text ("invalid byte sequence for encoding \"UTF8\": 0x00"), so the
// record holds U+FFFD in its place, as every text the daemon stores does (storetext.FarSideError).
const providerRefusalWithNUL = "the model provider refused the request: the organization's rate limit was " +
	"exceeded\x00 after 31m of retries"

// providerRefusalWithRawByte is that answer carrying a byte that begins no UTF-8 sequence, as a
// far side whose output is not text at all gives it.
const providerRefusalWithRawByte = "the model provider refused the request: the organization's rate limit was " +
	"exceeded\xff after 31m of retries"

// refusedPromptLine is the message a send the agent refused is logged under (table.go's refused).
const refusedPromptLine = "supervise: the agent refused the prompt"

// refusedPrompt is the error a prompt the fake agent refused with reason fails with
// (fake.Conn.RefusePrompt).
func refusedPrompt(reason string) string { return reason + ": " + runtime.ErrPromptRefused.Error() }

// readyPhaseHarness is a machine at ready with nothing pending; every task sent through it names
// a phase.
func readyPhaseHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	return h
}

// The whole split of a failed send, in one table: none of them is charged. The agent's answer that
// it will not run the prompt says the worker is live, and a live worker is not stopped for prompt
// failures. A prompt the transport lost says nothing about the agent; charging it would retire a
// healthy worker for its cluster's weather. Each is retried for as long as it keeps failing.
//
// Each row names its own failure in the log, the uncharged one included: an operator reading a
// claim that waits is told whether the prompt was refused or lost on the way, which are looked
// for in different places.
func TestDeliveryBudgets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// fail arranges the one failure the send meets.
		fail func(h *harness)
		// logged is the message of the log line the failure writes, which carries the failure's
		// own text beside it, matched whole rather than by a fragment another line may hold.
		logged string
		text   string
	}{
		{name: "the agent refuses the prompt",
			fail:   func(h *harness) { h.conn.RefusePrompt("the model provider refused the request") },
			logged: `msg="` + refusedPromptLine + `"`,
			text:   "the model provider refused the request"},
		{name: "the transport loses the prompt",
			fail:   func(h *harness) { h.conn.FailPrompt(errBoom) },
			logged: `msg="supervise: the prompt was lost to the transport; the delivery waits"`, text: errBoom.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyPhaseHarness(t)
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

	// An agent that refuses the prompt has answered, so its worker is live, and a live worker is
	// not stopped for prompt failures: only a claim whose agent takes no turn and answers nothing
	// from its first charge to its stop is. However many prompts the agent refuses, the process is
	// kept and the task waits for the next send, each refusal logged and counted on the delivery.
	// Seven sends are one past the six the shipped limits (prompt_failure_limit 3,
	// prompt_retire_limit 2) used to allow before they failed the claim.
	t.Run("consecutive refused prompts never stop the worker", func(t *testing.T) {
		h := readyPhaseHarness(t)
		h.conn.RefusePrompt(providerRefusal)

		h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
		for range 6 {
			h.observe(runtime.Alive) // the sweep's re-send, which the agent refuses again
		}

		h.wantState(StateReady)
		h.wantBudgets(Budgets{})
		h.wantCalls("Stop", 0)
		h.wantCalls("Resume", 0)
		h.wantPrompts(7)
		if lines := h.logs.lines("level=WARN", `msg="`+refusedPromptLine+`"`, providerRefusal); len(lines) != 7 {
			t.Fatalf("logged %d refusals, want one per send naming the agent's own words:\n%s",
				len(lines), strings.Join(lines, "\n"))
		}
		if p := h.pending(); p.Task != "the task" || p.SendFailures != 7 {
			t.Fatalf("pending %+v, want the task still waiting with seven failed sends recorded", p)
		}
	})

	// The record of a failed send is only a diagnosis, so a record the store will not take decides
	// nothing about what the send's failure does: the failure is still logged, the answer still
	// ends the run of silent charges, and the task still waits for the next send. The store refuses
	// the write itself here, rather than the text being one a UTF8 server rejects, so the claim
	// holds for every reason a write can fail and not for one encoding's quirk.
	t.Run("a refused prompt's record the store would not take is written again", func(t *testing.T) {
		h := readyPhaseHarness(t)

		// The first send writes its record: this same call queues the task, and a store refusing
		// every delivery write would refuse the queue's own write and leave no task to re-send.
		// Its prompt starts no turn, which is one silent charge.
		h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
		h.advance(testRPC)
		h.wantBudgets(Budgets{PromptFailures: 1})

		h.conn.RefusePrompt(providerRefusalWithNUL)
		h.store.fail("PutDelivery", errBoom)
		h.observe(runtime.Alive) // the sweep's re-send, whose record the store refuses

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

		// Carrying the failed write past loses nothing, because settle writes the record
		// again at the next decision. Reading the stored row after another sweep would prove
		// none of it — that sweep's own send fails too, and its putPending writes the row — so
		// the decision after the store recovers must be one that touches no delivery. A message
		// mark is that decision: it changes nothing but a paced wake's queue, and settle runs
		// after it as after every decision.
		//
		// The assertion is that the stored record equals the record memory holds, not that it
		// holds some count, so it reads the same against whichever write settle makes
		// (putClaimAndPending today) and fails if settle stops making one at all.
		h.store.fail("PutDelivery", nil)
		h.must(MessageMarked{Claim: testToken, At: h.clock.Now()})

		stored := h.store.load(testToken).Pending
		if stored == nil {
			t.Fatal("the store holds no delivery at all after the decision settled")
		}
		if mem := h.pending(); stored.SendFailures != mem.SendFailures || stored.LastSendError != mem.LastSendError {
			t.Fatalf("the store holds %+v, want the record memory holds, %+v: the carried-past write is lost", stored, mem)
		}
	})

	// The far side's text reaches the delivery as the daemon keeps any far side's error text
	// (storetext.FarSideError), in memory as in the store. It is the far side's own output,
	// relayed whole, and the column holds a diagnosis rather than a log: each NUL and each byte
	// that is not UTF-8 reads U+FFFD, and the text is cut to its start. The warning beside the
	// record carries that same text, and it is the one line of its message however long the text
	// is: a check that counts refusals by that message counts one. What the cut left out follows
	// it in the log at Info, in lines one log entry holds, under a message of their own that names
	// the warning's (farSideErrorInFull, storetext.LogWhole), so nothing is lost and only moved.
	t.Run("the text a failed send records is cleaned and bounded", func(t *testing.T) {
		// About a megabyte of relayed output, ending in a line the log must still carry and the
		// record must not.
		hugeRefusal := "the model provider refused the request: " +
			strings.Repeat("the organization's rate limit was exceeded; ", 24000) +
			"and this is the last line of the megabyte"
		for _, tc := range []struct {
			name string
			// reason is what the agent's refusal carries.
			reason string
			// want is the whole text the delivery must hold.
			want string
			// whole is the far side's whole text, which the log's parts after the warning carry
			// when the record holds only its start, and "" when the record holds all of it.
			whole string
		}{
			{name: "a NUL byte, which PostgreSQL refuses in text",
				reason: providerRefusalWithNUL,
				want:   refusedPrompt(strings.ReplaceAll(providerRefusalWithNUL, "\x00", "\uFFFD"))},
			// Not the row above again, and not to be deleted as a duplicate of it: a NUL is valid
			// UTF-8 and a lone 0xff begins no UTF-8 sequence at all, so the two are refused by
			// different servers. An SQL_ASCII server takes the 0xff, a UTF8 server — production's
			// encoding — refuses it ("invalid byte sequence for encoding "UTF8": 0xff"), and every
			// encoding refuses the NUL. The record holds valid UTF-8 with no NUL, and this is the
			// row that reads the first half of that.
			{name: "a byte that begins no UTF-8 sequence",
				reason: providerRefusalWithRawByte,
				want:   refusedPrompt(strings.ReplaceAll(providerRefusalWithRawByte, "\xff", "\uFFFD"))},
			{name: "about a megabyte of the far side's output",
				reason: hugeRefusal,
				want:   string([]rune(refusedPrompt(hugeRefusal))[:storetext.FarSideErrorRunes-1]) + "…",
				whole:  refusedPrompt(hugeRefusal)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := readyPhaseHarness(t)
				h.conn.RefusePrompt(tc.reason)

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
				records := h.records.of(refusedPromptLine)
				if len(records) != 1 || records[0].level != slog.LevelWarn {
					t.Fatalf("logged %d records of %q, want the refusal's one warning, however long its text", len(records), refusedPromptLine)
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
						of.String() != refusedPromptLine || partDelivery.String() != delivery.String() {
						t.Fatalf("part record %d is %s part %v of %q for delivery %v, want part %d at INFO of %q for delivery %v",
							i+1, part.level, number, of, partDelivery, i+1, refusedPromptLine, delivery)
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
// last of them failed by the machine's clock, and the error it failed with — and none of them is
// charged. The record is the one trace of a claim waiting days on a send that never lands, which
// a transport loss and a refused prompt both are, retried for ever; without it that trace is a
// log line inside its pod. A send that reaches a turn clears all three, so what an operator reads
// on a pending task is the run of failures standing in the way of the send it is still waiting for.
func TestDeliveryRecordsItsFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// fail arranges the failure, and succeed takes it away so the next send lands.
		fail    func(h *harness)
		succeed func(h *harness)
		text    string
	}{
		{name: "a prompt the agent refuses",
			fail:    func(h *harness) { h.conn.RefusePrompt(providerRefusal) },
			succeed: func(h *harness) { h.conn.FailPrompt(nil) },
			text:    providerRefusal},
		{name: "a prompt the transport loses",
			fail:    func(h *harness) { h.conn.FailPrompt(errBoom) },
			succeed: func(h *harness) { h.conn.FailPrompt(nil) },
			text:    errBoom.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyPhaseHarness(t)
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
			// The record rides out on the write the taken-back send already makes, so a restart
			// reads it rather than starting the count again.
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

// A worker whose pending task keeps failing with an answer is not stopped, and its issue's
// architect is told once: the third answered failure of the same task tells the daemon once
// (Deps.PromptAnswersReached) and stops nothing, and a fourth tells nothing more. A send that
// reaches a turn starts the count again: the same task, taken back by a provider error after its
// turn, is told once more only at the third answered failure after that turn. So does a new task
// in the place of the old one, queued later (Delivery.QueuedAt): the workflow stops the old task's
// phase before any turn takes it, and the next run's task is told of only at its own third
// answered failure.
func TestATaskWhoseSendsKeepFailingWithAnAnswerIsToldOnceAndStopsNothing(t *testing.T) {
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
	h.conn.RefusePrompt(providerRefusal)

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 0 {
		t.Fatalf("told %q after two answered failures, want nothing yet", got)
	}
	h.observe(runtime.Alive) // the third

	got := notices()
	if len(got) != 1 {
		t.Fatalf("told %d times after three answered failures, want once: %q", len(got), got)
	}
	task := h.pending().ID
	for _, want := range []string{string(testToken), task, providerRefusal, "3 sends of this task have failed"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the notice's reason %q does not name %q", got[0], want)
		}
	}
	h.wantCalls("Stop", 0)
	h.wantState(StateReady)

	h.observe(runtime.Alive) // the fourth
	if got := notices(); len(got) != 1 {
		t.Fatalf("told %d times after four answered failures, want still once", len(got))
	}

	// The send gets through and its turn takes the task; the turn's work ends in a provider
	// error, which keeps the same task and sends it again.
	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: testToken})
	taken := h.pending()
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: taken.ID, AgentInvoked: true, Error: "429 Too Many Requests", HTTPStatus: 429})
	if kept := h.pending(); !kept.QueuedAt.Equal(taken.QueuedAt) {
		t.Fatalf("pending after the provider error = %+v, want the same task kept", kept)
	}

	h.conn.RefusePrompt(providerRefusal)
	h.advance(promptRetryDelay(1)) // the ladder's re-send: the first answered failure after the turn
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 1 {
		t.Fatalf("told %d times after two answered failures since the turn, want still once", len(got))
	}
	h.observe(runtime.Alive)
	if got := notices(); len(got) != 2 {
		t.Fatalf("told %d times after three answered failures since the turn, want twice in all", len(got))
	}
	h.wantCalls("Stop", 0)
	h.wantBudgets(Budgets{})

	// The workflow stops the task's phase before a turn takes it again, and the next run's task
	// takes its place, queued later.
	replaced := h.pending()
	if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 7, 0); err != nil || !retired {
		t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
	}
	h.must(RequestDeliver{Claim: testToken, Task: "the next task", Phase: phase.Implementing, Generation: 8}) // its first answered failure
	if p := h.pending(); p.QueuedAt.Compare(replaced.QueuedAt) <= 0 || p.Task != "the next task" {
		t.Fatalf("control: the claim holds %+v, want the next run's task queued after %v, or this row proves nothing", p, replaced.QueuedAt)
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
	h.wantCalls("Stop", 0)
	h.wantBudgets(Budgets{})
}
