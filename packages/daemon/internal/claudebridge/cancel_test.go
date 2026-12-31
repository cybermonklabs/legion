package claudebridge

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const notSaidWords = "Claude Code ended the step without saying whether it took the delivery"

func cancelBridge() *bridge {
	b := identityBridge()
	b.canCancel = true
	return b
}

func cancelsAsked(t *testing.T, b *bridge, want ...string) {
	t.Helper()
	var got []string
	for _, line := range b.toClaude.pending {
		var asked struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
				Input   string `json:"message_uuid"`
			} `json:"request"`
		}
		if err := json.Unmarshal(line.data, &asked); err != nil {
			t.Fatal(err)
		}
		if asked.Request.Subtype != "cancel_async_message" {
			continue
		}
		if asked.Type != "control_request" || asked.RequestID != "legion-cancel-"+asked.Request.Input {
			t.Errorf("Claude Code gets %s, want a control request that names its input", line.data)
		}
		got = append(got, asked.Request.Input)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Claude Code is asked for the inputs %q, want %q", got, want)
	}
}

func cancelAnswer(b *bridge, input, subtype string, cancelled bool) {
	b.fromClaude([]byte(`{"type":"control_response","response":{"subtype":"` + subtype + `","request_id":"legion-cancel-` + input +
		`","response":{"cancelled":` + strconv.FormatBool(cancelled) + `,"message_uuid":"` + input + `"}}}`))
}

func cancelRun(t *testing.T, b *bridge, input string, answer <-chan InboxAnswer) {
	t.Helper()
	if b.native.uuid != input {
		t.Fatalf("Claude Code runs %q, want %q", b.native.uuid, input)
	}
	identityStart(b, input)
	identityEcho(b, input)
	identityAnswer(t, answer, true)
	identityOwnResult(b, input)
}

func cancelRepeatRuns(t *testing.T, b *bridge) {
	t.Helper()
	repeat := identityRepeat(b, recordedInput)
	input := b.native.uuid
	if input == "" || input == recordedInput {
		t.Fatalf("the repeat runs under input %q, want one of its own", input)
	}
	cancelRun(t, b, input, repeat)
	identityRefused(t, identityRepeat(b, recordedInput), "repeat_pending")
}

func TestAMessageThatAStepLeftUnsaidIsAskedBack(t *testing.T) {
	neverStarted := func(b *bridge) {
		identityRow(b, recordedInput, "queued")
		identityLine(b, recordedInput, zeroTurnInterrupt)
	}
	notSaid := func(t *testing.T, first <-chan InboxAnswer) { identityRefused(t, first, "not_said") }
	notTaken := func(t *testing.T, first <-chan InboxAnswer) { identityAnswer(t, first, false) }
	for _, tc := range []struct {
		name    string
		unsaid  func(b *bridge)
		answers func(b *bridge)
		told    func(t *testing.T, first <-chan InboxAnswer)
	}{
		{name: "and Claude Code cancels it", unsaid: neverStarted, told: notTaken, answers: func(b *bridge) {
			identityRow(b, recordedInput, "cancelled")
			cancelAnswer(b, recordedInput, "success", true)
		}},
		{name: "and Claude Code cancels it, and says so after its answer", unsaid: neverStarted, told: notTaken, answers: func(b *bridge) {
			cancelAnswer(b, recordedInput, "success", true)
			identityRow(b, recordedInput, "cancelled")
		}},
		{name: "and Claude Code does not have it", unsaid: identityUnsaid, told: notSaid, answers: func(b *bridge) {
			cancelAnswer(b, recordedInput, "success", false)
		}},
		{name: "and Claude Code does not have it, and never started it", unsaid: neverStarted, told: notSaid, answers: func(b *bridge) {
			cancelAnswer(b, recordedInput, "success", false)
		}},
		{name: "and Claude Code refuses the request", unsaid: identityUnsaid, told: notSaid, answers: func(b *bridge) {
			cancelAnswer(b, recordedInput, "error", true)
		}},
		{name: "and Claude Code does not answer", unsaid: identityUnsaid, told: notSaid, answers: func(b *bridge) {
			b.cfg.Clock.(*stopClock).raise(initializeTimeout)
			select {
			case <-b.cancelBound():
				b.expireCancel()
			default:
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := cancelBridge()
			first := identityStable(b, "person", recordedInput)
			tc.unsaid(b)
			for n := range 20 {
				input := fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
				cancelRun(t, b, input, identityStable(b, fmt.Sprint("later-", n), input))
			}
			identityPending(t, first)
			cancelsAsked(t, b, recordedInput)
			tc.answers(b)
			tc.told(t, first)
			if b.cancelBound() != nil {
				t.Fatal("the bridge still waits for an answer")
			}
			cancelRepeatRuns(t, b)
			identityPending(t, first)
			cancelsAsked(t, b, recordedInput)
		})
	}
}

func TestClaudeCodeIsAskedOnlyWhereItAndThePluginKnowHow(t *testing.T) {
	capable := func(b *bridge, names string) {
		b.fromClaude([]byte(`{"type":"system","subtype":"init","capabilities":[` + names + `]}`))
	}
	t.Run("Claude Code names another capability, and later this one", func(t *testing.T) {
		b := identityBridge()
		first := identityStable(b, "person", recordedInput)
		identityUnsaid(b)
		capable(b, `"interrupt_receipt_v1"`)
		cancelsAsked(t, b)
		identityOpen(t, b, recordedInput, first)
		capable(b, `"interrupt_receipt_v1","interrupt_cancel_queued_v1"`)
		cancelsAsked(t, b, recordedInput)
		cancelAnswer(b, recordedInput, "success", false)
		identityRefused(t, first, "not_said")
	})
	t.Run("the plugin does not read the answer", func(t *testing.T) {
		b := cancelBridge()
		input, first := identityPerson(b)
		identityUnsaid(b)
		cancelsAsked(t, b)
		identityOpen(t, b, input, first)
	})
}

func TestALateWordAboutADoubtedMessageEndsTheRepeatThatWaits(t *testing.T) {
	for _, stops := range []bool{false, true} {
		t.Run(map[bool]string{false: "in a turn that runs on", true: "in a turn that a Stop ends"}[stops], func(t *testing.T) {
			b := cancelBridge()
			first := identityStable(b, "person", recordedInput)
			identityUnsaid(b)
			cancelAnswer(b, recordedInput, "success", false)
			identityRefused(t, first, "not_said")
			running := identityStable(b, "running", nextInput)
			identityStart(b, nextInput)
			repeat := identityRepeat(b, recordedInput)
			identityPending(t, repeat)
			var stopped <-chan InboxAnswer
			if stops {
				stopped = identityStop(b)
			}
			const lastInput = "00000000-0000-4000-8000-000000000001"
			last := identityStable(b, "last", lastInput)
			identityEcho(b, recordedInput)
			identityRefused(t, repeat, "repeat_pending")
			identityEcho(b, nextInput)
			identityAnswer(t, running, true)
			if stops {
				identityLine(b, nextInput, oneTurnInterrupt)
				identityStopped(t, stopped)
			} else {
				identityOwnResult(b, nextInput)
			}
			cancelRun(t, b, lastInput, last)
			if len(b.queue) != 0 || len(b.unsettled) != 0 {
				t.Fatalf("mail stays at the bridge: queue %+v, unsettled %+v", b.queue, b.unsettled)
			}
		})
	}
}

func TestAStopHasTheLastWordOverAMessageThatIsAskedBack(t *testing.T) {
	b := cancelBridge()
	first := identityStable(b, "person", recordedInput)
	identityUnsaid(b)
	identityStoppedTurn(b)
	identityRefused(t, first, "not_known")
	cancelAnswer(b, recordedInput, "success", false)
	identityPending(t, first)
	identityRefused(t, identityRepeat(b, recordedInput), "not_known")
}

func TestCopiesOfAMessageThatIsAskedBackGetOneAnswer(t *testing.T) {
	b := cancelBridge()
	first := identityRepeat(b, recordedInput)
	input := b.native.uuid
	identityUnsaid(b)
	second := identityRepeat(b, recordedInput)
	identityRefused(t, first, "repeat_pending")
	cancelsAsked(t, b, input)
	cancelAnswer(b, input, "success", false)
	identityRefused(t, second, "not_said")
	written := len(b.toClaude.pending)
	identityRefused(t, identityStable(b, "person", recordedInput), "repeat_pending")
	if len(b.queue) != 0 || len(b.toClaude.pending) != written {
		t.Fatal("the first line of the message runs after its later copy, and says nothing of a repeat")
	}
	cancelRepeatRuns(t, b)
}

func TestInboxLineSaysThatItsSenderReadsNotSaid(t *testing.T) {
	for _, negotiates := range []bool{true, false} {
		t.Run(map[bool]string{true: "with capabilities", false: "without capabilities"}[negotiates], func(t *testing.T) {
			c, events := identityInbox(t, identityBridge())
			if negotiates {
				c.negotiate("capabilities")
			}
			c.writeLine(map[string]any{"id": "asks", "notSaid": true, "content": "same text"})
			select {
			case ev := <-events:
				if ev.delivery.notSaid != negotiates {
					t.Fatalf("delivery %+v, want notSaid %t", *ev.delivery, negotiates)
				}
			case <-time.After(waitBound(t)):
				t.Fatal("the inbox handed on no delivery")
			}
		})
	}
}

func TestAnUnsaidMessageRunsAgainThroughRun(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"keeps", "silent"} {
		t.Run("Claude Code "+mode, func(t *testing.T) {
			t.Parallel()
			clock := &stopClock{}
			r := startRig(t, []string{fakeClaudeCancelEnv + "=" + mode}, clock, "-p", "--resume", sessionID)
			d := r.dialInbox()
			d.negotiate("capabilities")
			d.writeLine(map[string]any{"id": "waiting", "message": "dispatch-person", "inputUuid": recordedInput, "notSaid": true,
				"content": "background-first success started completed"})
			r.sawInput("background-first")
			r.release("background")
			r.logged("another turn's result subtype=success")
			r.release("own")
			r.sawInput("cancel_async_message")
			if mode == "silent" {
				d.deliver("next", "say next")
				d.deliveryAnswer("next", "", "")
				clock.raise(2 * initializeTimeout)
			}
			d.deliveryAnswer("waiting", notSaidWords, "not_said")
			d.writeLine(map[string]any{"id": "again", "message": "dispatch-person", "repeats": recordedInput, "notSaid": true, "content": "say it again"})
			d.deliveryAnswer("again", "", "")
			recorded := r.recorded()
			if strings.Count(recorded, `"cancel_async_message"`) != 1 || strings.Count(recorded, "say it again") != 1 {
				t.Fatalf("Claude Code was not asked once, or did not get the repeat once:\n%s", recorded)
			}
		})
	}
}
