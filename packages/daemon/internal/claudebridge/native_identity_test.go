package claudebridge

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const recordedInput = "0547e889-7355-4a40-ac5b-51e618223ee9"

const backgroundFailure = `{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","api_error_status":529,"errors":["background-provider-failure"],"user_message_uuids":["background-input"]}`

var finalStates = []string{"completed", "cancelled", "discarded", "refused"}

func identityBridge() *bridge {
	b := &bridge{log: log.New(io.Discard, "", 0), cfg: Config{Clock: &stopClock{}}}
	b.toClaude = &output{writing: true}
	b.toShim = &output{writing: true}
	b.frames = shimwire.NewWriter(&b.encoded)
	return b
}

func identitySend(b *bridge, id string) (string, <-chan InboxAnswer) {
	return identitySendOn(b, id, false)
}

func identitySendOn(b *bridge, id string, inOrder bool) (string, <-chan InboxAnswer) {
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: id, content: "same text", answer: answer, correlated: !inOrder})
	var in struct {
		UUID string `json:"uuid"`
	}
	if len(b.toClaude.pending) > 0 {
		_ = json.Unmarshal(b.toClaude.pending[len(b.toClaude.pending)-1].data, &in)
	}
	return in.UUID, answer
}

func identityLine(b *bridge, uuid, recorded string) {
	b.fromClaude([]byte(strings.ReplaceAll(recorded, recordedInput, uuid)))
}

func identityRow(b *bridge, uuid, state string) {
	b.fromClaude([]byte(`{"type":"command_lifecycle","command_uuid":"` + uuid + `","state":"` + state + `"}`))
}

func identityEcho(b *bridge, uuid string) {
	b.fromClaude([]byte(`{"type":"user","isReplay":true,"uuid":"` + uuid + `","message":{"content":[{"type":"text","text":"same text"}]}}`))
}

func identityOwnResult(b *bridge, uuid string) {
	b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["` + uuid + `"]}`))
}

func identityStart(b *bridge, uuid string) {
	identityRow(b, uuid, "queued")
	identityRow(b, uuid, "started")
	b.fromClaude([]byte(`{"type":"system","subtype":"init","user_message_uuids":["` + uuid + `"]}`))
}

func identityAnotherTurn(b *bridge) {
	b.fromClaude([]byte(`{"type":"system","subtype":"init"}`))
}

func identityTakenIntoIt(b *bridge, uuid string) {
	b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":2,"user_message_uuids":["another-input","` + uuid + `"]}`))
}

func identityAnswer(t *testing.T, ch <-chan InboxAnswer, wantOK bool) {
	t.Helper()
	select {
	case got := <-ch:
		if got.OK != wantOK || !wantOK && got.Error != errNotTaken.Error() {
			t.Fatalf("answer %+v, want ok=%t", got, wantOK)
		}
	default:
		t.Fatalf("no answer, want ok=%t", wantOK)
	}
}

func identityPending(t *testing.T, ch <-chan InboxAnswer) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("premature answer %+v", got)
	default:
	}
}

func identityOpen(t *testing.T, b *bridge, uuid string, ch <-chan InboxAnswer) {
	t.Helper()
	identityPending(t, ch)
	named := func(d delivery) bool { return d.uuid == uuid }
	if !slices.ContainsFunc(b.unsettled, named) || slices.ContainsFunc(b.taking, named) {
		t.Fatalf("input %s is not open past its step: unsettled %+v, taking %+v", uuid, b.unsettled, b.taking)
	}
}

func identityUntold(t *testing.T, b *bridge, uuid string, ch <-chan InboxAnswer, inOrder bool) {
	t.Helper()
	if inOrder {
		identityAnswer(t, ch, false)
	} else {
		identityOpen(t, b, uuid, ch)
	}
}

func identityEnded(t *testing.T, b *bridge, uuid string, ch <-chan InboxAnswer, taken, inOrder bool) {
	t.Helper()
	if taken {
		identityAnswer(t, ch, true)
	} else {
		identityUntold(t, b, uuid, ch, inOrder)
	}
}

func onEachConnection(t *testing.T, test func(t *testing.T, inOrder bool)) {
	t.Helper()
	for _, inOrder := range []bool{false, true} {
		t.Run(map[bool]string{false: "with capabilities", true: "without capabilities"}[inOrder], func(t *testing.T) { test(t, inOrder) })
	}
}

func identityReports(t *testing.T, b *bridge) <-chan claim.TurnOutcomeRequest {
	t.Helper()
	reports := make(chan claim.TurnOutcomeRequest, 4)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report claim.TurnOutcomeRequest
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Errorf("decode turn outcome: %v", err)
			return
		}
		reports <- report
		_ = json.NewEncoder(w).Encode(claim.TurnOutcomeResponse{})
	}))
	t.Cleanup(daemon.Close)
	b.reports = &turnReports{url: daemon.URL, client: daemon.Client(), clock: b.cfg.clock(), log: b.log}
	return reports
}

func identityReport(t *testing.T, reports <-chan claim.TurnOutcomeRequest) claim.TurnOutcomeRequest {
	t.Helper()
	select {
	case report := <-reports:
		return report
	case <-time.After(waitBound(t)):
		t.Fatal("no turn reported")
		return claim.TurnOutcomeRequest{}
	}
}

func identityFrames(t *testing.T, b *bridge) []map[string]any {
	t.Helper()
	var frames []map[string]any
	for _, line := range b.toShim.pending {
		var frame map[string]any
		if err := json.Unmarshal(line.data, &frame); err != nil {
			t.Fatal(err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func stopReasons(frames []map[string]any) map[string]int {
	counts := make(map[string]int)
	for _, frame := range frames {
		if message, ok := frame["message"].(map[string]any); ok && frame["type"] == "message_end" {
			if reason, ok := message["stopReason"].(string); ok {
				counts[reason]++
			}
		}
	}
	return counts
}

func TestNativeInputsHaveDistinctIdentities(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "first")
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(uuid) {
		t.Errorf("native input UUID = %q, want a version 4 UUID", uuid)
	}
	identityStart(b, uuid)
	identityEcho(b, "different-input")
	identityPending(t, answer)
	b.fromClaude([]byte(`{"type":"user","isReplay":true,"uuid":"` + uuid + `","message":{"content":[{"type":"text","text":"different text after hooks"}]}}`))
	identityAnswer(t, answer, true)
	identityOwnResult(b, uuid)
	next, _ := identitySend(b, "second")
	if next == uuid {
		t.Fatal("two native inputs have the same UUID")
	}
}

func TestNativeNamingResultsDistinguishPromptCheck(t *testing.T) {
	onEachConnection(t, namingResultsDistinguishPromptCheck)
}

func namingResultsDistinguishPromptCheck(t *testing.T, inOrder bool) {
	for _, tc := range []struct {
		name, result string
		taken        bool
	}{
		{"stopped before prompt check", `{"type":"result","is_error":true,"subtype":"error_during_execution","terminal_reason":"aborted_streaming","num_turns":0,"errors":["prompt_check: the turn was stopped before its prompt was checked"],"user_message_uuid":"` + recordedInput + `","user_message_uuids":["` + recordedInput + `"]}`, false},
		{"taken without echo before cancellation", `{"type":"result","is_error":true,"subtype":"error_during_execution","terminal_reason":"aborted_streaming","num_turns":2,"errors":["[ede_diagnostic] result_type=user last_content_type=n/a stop_reason=null"],"user_message_uuid":"` + recordedInput + `","user_message_uuids":["` + recordedInput + `"]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			uuid, answer := identitySendOn(b, "input", inOrder)
			identityStart(b, uuid)
			identityLine(b, uuid, tc.result)
			identityEnded(t, b, uuid, answer, tc.taken, inOrder)
			identityRow(b, uuid, "cancelled")
			identityPending(t, answer)
			if b.turn != "" {
				t.Fatal("the input's own result did not end its turn")
			}
		})
	}
}

func TestNativeFinalLifecycleSettlesOnlyItsDroppedInput(t *testing.T) {
	onEachConnection(t, finalLifecycleSettlesOnlyItsDroppedInput)
}

func finalLifecycleSettlesOnlyItsDroppedInput(t *testing.T, inOrder bool) {
	for _, kept := range []bool{false, true} {
		t.Run(map[bool]string{false: "hook dropped", true: "kept fold control"}[kept], func(t *testing.T) {
			b := identityBridge()
			uuid, answer := identitySendOn(b, "fold", inOrder)
			identityRow(b, uuid, "queued")
			identityRow(b, "unrelated", "completed")
			identityPending(t, answer)
			if kept {
				identityEcho(b, uuid)
				if inOrder {
					identityAnswer(t, answer, true)
				} else {
					identityPending(t, answer)
				}
			}
			_, next := identitySendOn(b, "next", inOrder)
			identityRow(b, uuid, "started")
			identityRow(b, uuid, "completed")
			identityPending(t, answer)
			identityPending(t, next)
			if b.turn == "" || len(b.toClaude.pending) != 1 {
				t.Fatal("a fold's lifecycle ended its consuming turn or released the next Send before the result")
			}
			result := `{"type":"result","subtype":"success","num_turns":2,"user_message_uuids":["earlier-input"]}`
			if kept {
				result = `{"type":"result","subtype":"success","num_turns":2,"user_message_uuids":["earlier-input","` + uuid + `"]}`
			}
			b.fromClaude([]byte(result))
			if !kept {
				identityUntold(t, b, uuid, answer, inOrder)
			} else if !inOrder {
				identityAnswer(t, answer, true)
			}
			if len(b.toClaude.pending) != 2 {
				t.Fatal("the consuming result did not release the next Send")
			}
			identityPending(t, next)
			identityPending(t, answer)
		})
	}
}

func TestNativeStartedInputWithNoEndStaysPending(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "throwing")
	identityStart(b, uuid)
	identityPending(t, answer)
	if b.turn == "" || len(b.taking) != 1 {
		t.Fatal("a started input with no end must stay pending")
	}
	identityEcho(b, uuid)
	identityAnswer(t, answer, true)
}

func TestNativeBackgroundResultReleasesQueuedInput(t *testing.T) {
	b := identityBridge()
	b.fromClaude([]byte(e6Recorded[43]))
	_, answer := identitySend(b, "queued")
	if len(b.toClaude.pending) != 0 {
		t.Fatal("delivery ran before the real background turn ended")
	}
	b.fromClaude([]byte(e6Recorded[45]))
	if len(b.toClaude.pending) != 1 {
		t.Fatal("background result did not release the queued delivery")
	}
	identityPending(t, answer)
}

func TestNativeStopIgnoresAnotherTurnsResult(t *testing.T) {
	onEachConnection(t, stopIgnoresAnotherTurnsResult)
}

func stopIgnoresAnotherTurnsResult(t *testing.T, inOrder bool) {
	b := identityBridge()
	uuid, answer := identitySendOn(b, "stopped", inOrder)
	identityRow(b, uuid, "queued")
	stopped := make(chan InboxAnswer, 1)
	b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: stopped}, false)
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	identityPending(t, answer)
	identityPending(t, stopped)
	if b.pendingStop == nil {
		t.Fatal("background result settled the input's Stop")
	}
	identityStart(b, uuid)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"terminal_reason":"aborted_streaming","errors":["prompt_check: the turn was stopped before its prompt was checked"],"user_message_uuids":["` + uuid + `"]}`))
	identityUntold(t, b, uuid, answer, inOrder)
	select {
	case got := <-stopped:
		if !got.OK || got.Outcome != "stopped" {
			t.Fatalf("Stop = %+v", got)
		}
	default:
		t.Fatal("own interrupted result did not settle Stop")
	}
}

func TestNativePromptResultBelongsToItsInput(t *testing.T) {
	b := identityBridge()
	b.prompt(shimwire.Prompt{ID: "task", Message: "task"})
	input := b.native.uuid
	identityRow(b, input, "queued")
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	if b.promptRun != "task" || b.turn == "" || b.native.initialized {
		t.Fatal("background turn ended or initialized the daemon's pending prompt")
	}
	b.commandLifecycle("plugin-command", "started")
	b.fromClaude([]byte(`{"type":"system","subtype":"init","user_message_uuids":["` + input + `"]}`))
	identityOwnResult(b, input)
	if b.promptRun != "" || b.turn != "" {
		t.Fatal("the input's named result was mistaken for a plugin command's result")
	}
}

func TestNativeUnnamedResultEndsStartedInputNotTaken(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySendOn(b, "unknown-end", true)
	identityStart(b, uuid)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["throw without input attribution"]}`))
	identityAnswer(t, answer, false)
	if b.turn != "" {
		t.Fatal("an unattributed result after the input started must end its turn")
	}
}

func TestNativeUnnamedResultLeavesStartedInputOpen(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "unknown-end")
	identityStart(b, uuid)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["throw without input attribution"]}`))
	identityOpen(t, b, uuid, answer)
	if b.turn != "" {
		t.Fatal("an unattributed result after the input started must end its turn")
	}
	next, later := identitySend(b, "next")
	identityStart(b, next)
	identityEcho(b, next)
	identityAnswer(t, later, true)
	identityOwnResult(b, next)
	identityOpen(t, b, uuid, answer)
	identityEcho(b, uuid)
	identityAnswer(t, answer, true)
	if len(b.unsettled) != 0 {
		t.Fatalf("an input Claude Code named late stayed open: %+v", b.unsettled)
	}
}

func TestNativeStopCallsAnOpenInputNotKnown(t *testing.T) {
	b := identityBridge()
	person, answer := identityPerson(b)
	identityStart(b, person)
	_, cardAnswer := identitySend(b, "card")
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
	identityOpen(t, b, person, answer)
	card := b.native.uuid
	identitySend(b, "next")
	identityStart(b, card)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
	identityOpen(t, b, card, cardAnswer)
	stopped := identityStop(b)
	identityRefused(t, answer, "not_known")
	identityOpen(t, b, card, cardAnswer)
	identityPending(t, stopped)
}

func TestNativeInOrderConnectionGetsAnAnswerAtAnUnknownEnd(t *testing.T) {
	b := identityBridge()
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: "in-order", content: "same text", answer: answer})
	identityStart(b, b.native.uuid)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
	identityAnswer(t, answer, false)
	if len(b.unsettled) != 0 {
		t.Fatalf("a delivery whose answer holds up the next stayed open: %+v", b.unsettled)
	}
}

func TestNativeUnsettledDeliveryWaitsForExitThroughRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	d := r.dialInbox()
	d.negotiate("capabilities")
	d.deliver("waiting", "background-first success started completed")
	r.sawInput("background-first")
	r.release("background")
	r.logged("another turn's result subtype=success")
	r.release("own")
	r.logged("Envoy delivery waiting stays open")
	d.deliver("next", "say next")
	d.deliveryAnswer("next", "", "")
	d.noAnswer()
	d.deliver("last", "die")
	d.deliveryAnswer("last", errClaudeExited.Error(), "")
	d.deliveryAnswer("waiting", errClaudeExited.Error(), "")
}

func TestNativeBackgroundResultBeforeQueuedLifecycle(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "waiting")
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	identityPending(t, answer)
	if b.turn == "" || b.native.initialized {
		t.Fatal("a background turn initialized or ended an input native has not started")
	}
	identityStart(b, uuid)
	identityEcho(b, uuid)
	identityAnswer(t, answer, true)
}

func TestNativeInboxDeliveryIsWrittenWithANativeUUID(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	c := r.dialInbox()
	c.writeLine(map[string]string{"id": "provided", "content": "say native identity"})
	c.deliveryAnswer("provided", "", "")
	for _, line := range strings.Split(r.recorded(), "\n") {
		if !strings.HasPrefix(line, "in ") {
			continue
		}
		var input fakeClaudeInput
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "in ")), &input); err != nil || input.Type != "user" {
			continue
		}
		if input.UUID == "" {
			t.Fatal("the delivery was written with no native UUID")
		}
		return
	}
	t.Fatal("no native user input recorded")
}

func TestNativeResultTakesOnlyItsSoleNamedInput(t *testing.T) {
	onEachConnection(t, resultTakesOnlyItsSoleNamedInput)
}

func resultTakesOnlyItsSoleNamedInput(t *testing.T, inOrder bool) {
	for _, tc := range []struct {
		name, fields string
		taken        bool
	}{
		{"plural alone", `"num_turns":2,"user_message_uuids":["` + recordedInput + `"]`, true},
		{"zero turn plural alone", `"num_turns":0,"user_message_uuids":["` + recordedInput + `"]`, false},
		{"singular only", `"num_turns":2,"user_message_uuid":"` + recordedInput + `"`, false},
		{"plural and singular name only this input", `"num_turns":2,"user_message_uuid":"` + recordedInput + `","user_message_uuids":["` + recordedInput + `"]`, true},
		{"own input listed first", `"num_turns":2,"user_message_uuid":"other-input","user_message_uuids":["` + recordedInput + `","other-input"]`, false},
		{"own input listed second", `"num_turns":2,"user_message_uuid":"` + recordedInput + `","user_message_uuids":["other-input","` + recordedInput + `"]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, queued := range []bool{false, true} {
				name := "turn_closes"
				if queued {
					name = "next_Send_written"
				}
				t.Run(name, func(t *testing.T) {
					b := identityBridge()
					input, answer := identitySendOn(b, "first", inOrder)
					identityStart(b, input)
					var next <-chan InboxAnswer
					if queued {
						_, next = identitySendOn(b, "next", inOrder)
					}
					identityLine(b, input, `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming",`+tc.fields+`}`)
					identityEnded(t, b, input, answer, tc.taken, inOrder)
					identityPending(t, answer)
					if queued {
						identityPending(t, next)
						if len(b.toClaude.pending) != 2 || b.turn == "" {
							t.Fatal("the result did not end its step and write the next Send")
						}
					} else if b.turn != "" {
						t.Fatal("the result did not close the turn")
					}
				})
			}
		})
	}
}

func TestNativeOwnFinalRowEndsStepWithHeldResult(t *testing.T) {
	onEachConnection(t, ownFinalRowEndsStepWithHeldResult)
}

func ownFinalRowEndsStepWithHeldResult(t *testing.T, inOrder bool) {
	for _, order := range []string{"never_started", "started_after_held", "held_after_started"} {
		for _, state := range finalStates {
			t.Run(order+"/"+state, func(t *testing.T) {
				b := identityBridge()
				input, answer := identitySendOn(b, "first", inOrder)
				_, next := identitySendOn(b, "next", inOrder)
				held := e6Recorded[45]
				if order == "held_after_started" {
					identityStart(b, input)
					held = `{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["other-input"]}`
				}
				b.fromClaude([]byte(held))
				identityPending(t, answer)
				if order == "started_after_held" {
					identityStart(b, input)
				}
				identityRow(b, input, state)
				if order == "never_started" && state != "completed" {
					identityAnswer(t, answer, false)
				} else {
					identityUntold(t, b, input, answer, inOrder)
				}
				identityPending(t, next)
				if len(b.toClaude.pending) != 2 || b.turn == "" {
					t.Fatal("the input's own final row did not write the next Send")
				}
			})
		}
	}
}

func TestNativeEchoedInputWaitsPastItsFinalRowForItsResult(t *testing.T) {
	for _, order := range []string{"held_before_start", "held_after_echo"} {
		for _, state := range finalStates {
			t.Run(order+"/"+state, func(t *testing.T) {
				b := identityBridge()
				input, answer := identitySend(b, "first")
				_, next := identitySend(b, "next")
				if order == "held_before_start" {
					b.fromClaude([]byte(e6Recorded[45]))
				}
				identityStart(b, input)
				identityEcho(b, input)
				identityAnswer(t, answer, true)
				if order == "held_after_echo" {
					b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["other-input"]}`))
				}
				identityRow(b, input, state)
				if len(b.toClaude.pending) != 1 || b.turn == "" {
					t.Fatal("the echoed input's final row ended its step before its consuming result")
				}
				b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":2,"user_message_uuids":["earlier-input","` + input + `"]}`))
				identityPending(t, answer)
				identityPending(t, next)
				if len(b.toClaude.pending) != 2 {
					t.Fatal("the consuming result did not write the next Send")
				}
			})
		}
	}
}

func TestNativeTurnRunningAtOwnFinalRowGoesOn(t *testing.T) {
	onEachConnection(t, turnRunningAtOwnFinalRowGoesOn)
}

func turnRunningAtOwnFinalRowGoesOn(t *testing.T, inOrder bool) {
	b := identityBridge()
	reports := identityReports(t, b)
	input, answer := identitySendOn(b, "first", inOrder)
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	if report := identityReport(t, reports); !report.Unprompted || report.Sequence != 1 {
		t.Fatalf("held result report: %+v", report)
	}
	b.fromClaude([]byte(`{"type":"system","subtype":"init","session_id":"s"}`))
	identityRow(b, input, "started")
	identityRow(b, input, "completed")
	identityUntold(t, b, input, answer, inOrder)
	if b.turn == "" {
		t.Fatal("the turn still running was left outside any turn")
	}
	b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":1,"origin":{"kind":"task-notification"}}`))
	if report := identityReport(t, reports); !report.Unprompted || report.Sequence != 2 || report.Outcome != claim.TurnClean {
		t.Fatalf("running turn report: %+v", report)
	}
	if b.turn != "" {
		t.Fatal("the running turn's result did not end it")
	}
}

func TestNativeHeldFailureIsShownAndReportedOnce(t *testing.T) {
	b := identityBridge()
	var logText strings.Builder
	b.log = log.New(&logText, "", 0)
	reports := identityReports(t, b)
	input, answer := identitySend(b, "waiting")
	b.fromClaude([]byte(backgroundFailure))
	identityPending(t, answer)
	for _, field := range []string{"success", "background-provider-failure", "background-input"} {
		if !strings.Contains(logText.String(), field) {
			t.Fatalf("held result log lost %q: %s", field, logText.String())
		}
	}
	if report := identityReport(t, reports); report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || !report.Unprompted || report.Sequence != 1 {
		t.Fatalf("background outcome: %+v", report)
	}
	if got := stopReasons(identityFrames(t, b)); got["error"] != 1 || b.hasTurnOwn {
		t.Fatalf("background failure shown %v, taken as the turn's own result %v", got, b.hasTurnOwn)
	}
	identityRow(b, input, "cancelled")
	identityAnswer(t, answer, false)
	if got := stopReasons(identityFrames(t, b)); got["error"] != 1 || b.reports.sequence.Load() != 1 {
		t.Fatalf("ending the step repeated the failure: shown %v, reports %d", got, b.reports.sequence.Load())
	}
}

func TestNativePromptEndedAtItsFinalRowIsRefusedBusy(t *testing.T) {
	for _, started := range []bool{false, true} {
		for _, state := range finalStates {
			t.Run(map[bool]string{false: "never_started", true: "started"}[started]+"/"+state, func(t *testing.T) {
				b := identityBridge()
				reports := identityReports(t, b)
				b.prompt(shimwire.Prompt{ID: "task", Message: "task"})
				input := b.native.uuid
				b.fromClaude([]byte(backgroundFailure))
				if report := identityReport(t, reports); !report.Unprompted || report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 {
					t.Fatalf("background report: %+v", report)
				}
				if started {
					identityRow(b, input, "started")
				}
				identityRow(b, input, state)
				busy := 0
				for _, frame := range identityFrames(t, b) {
					if frame["type"] == "prompt_result" {
						t.Fatalf("a prompt that ran no turn received a result: %v", frame)
					}
					if frame["id"] == "task" && frame["success"] == false && frame["code"] == shimwire.CodeSessionBusy {
						busy++
					}
				}
				if busy != 1 || b.turn != "" || b.promptRun != "" || b.reports.sequence.Load() != 1 {
					t.Fatalf("busy=%d turn=%q prompt=%q reports=%d", busy, b.turn, b.promptRun, b.reports.sequence.Load())
				}
			})
		}
	}
}

func TestNativeHeldInterruptedResultIsShownOnce(t *testing.T) {
	for _, tc := range []struct {
		name, stop     string
		error, aborted int
	}{
		{"stop pending at the end", "stopped", 0, 1},
		{"stop answered at its bound first", "not_taken", 0, 1},
		{"no stop", "", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			input, answer := identitySend(b, "waiting")
			stopped := make(chan InboxAnswer, 1)
			if tc.stop != "" {
				b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: stopped}, false)
			}
			b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","errors":["interrupted background"],"user_message_uuids":["background-input"]}`))
			identityPending(t, answer)
			identityPending(t, stopped)
			if got := stopReasons(identityFrames(t, b)); got["error"] != tc.error || got["aborted"] != tc.aborted {
				t.Fatalf("at capture: pane endings %v, want error %d aborted %d", got, tc.error, tc.aborted)
			}
			if tc.stop == "not_taken" {
				b.answerStop("not_taken", nil, nil)
			}
			identityRow(b, input, "cancelled")
			identityAnswer(t, answer, false)
			if tc.stop != "" {
				select {
				case got := <-stopped:
					if !got.OK || got.Outcome != tc.stop {
						t.Fatalf("Stop: %+v, want %s", got, tc.stop)
					}
				default:
					t.Fatal("Stop was not answered")
				}
			}
			if got := stopReasons(identityFrames(t, b)); got["error"] != tc.error || got["aborted"] != tc.aborted {
				t.Fatalf("after final row: pane endings %v, want error %d aborted %d", got, tc.error, tc.aborted)
			}
		})
	}
}

func TestNativeMalformedResultFieldDoesNotDropCompletion(t *testing.T) {
	onEachConnection(t, malformedResultFieldDoesNotDropCompletion)
}

func malformedResultFieldDoesNotDropCompletion(t *testing.T, inOrder bool) {
	for _, tc := range []struct {
		name, fields string
		taken        bool
	}{
		{"singular", `"user_message_uuid":{},"user_message_uuids":["` + recordedInput + `"],"num_turns":1`, true},
		{"plural", `"user_message_uuid":"` + recordedInput + `","user_message_uuids":{},"num_turns":1`, false},
		{"turn count", `"user_message_uuids":["` + recordedInput + `"],"num_turns":"unknown"`, false},
		{"frame uuid", `"uuid":42,"user_message_uuids":["` + recordedInput + `"],"num_turns":1`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			input, answer := identitySendOn(b, "input", inOrder)
			identityStart(b, input)
			identityLine(b, input, `{"type":"result","subtype":"success",`+tc.fields+`}`)
			identityEnded(t, b, input, answer, tc.taken, inOrder)
			if b.turn != "" {
				t.Fatal("an unexpected identity field prevented step completion")
			}
		})
	}
}

func TestNativeLateRowsAndStopDoNotAffectNextTurn(t *testing.T) {
	onEachConnection(t, lateRowsAndStopDoNotAffectNextTurn)
}

func lateRowsAndStopDoNotAffectNextTurn(t *testing.T, inOrder bool) {
	b := identityBridge()
	first, a := identitySendOn(b, "first", inOrder)
	turn := b.turn
	identityStart(b, first)
	identityEcho(b, first)
	identityAnswer(t, a, true)
	identityOwnResult(b, first)
	if b.turn != "" {
		t.Fatal("first turn did not end")
	}
	second, answer := identitySendOn(b, "second", inOrder)
	current := b.turn
	identityRow(b, first, "completed")
	b.fromClaude([]byte(`{"type":"tool_progress","tool_use_id":"old-tool","elapsed_time_seconds":10}`))
	stopped := make(chan InboxAnswer, 1)
	b.requestStop(stopRequest{id: "late-stop", turn: turn, answer: stopped}, false)
	select {
	case got := <-stopped:
		if !got.OK || got.Outcome != "nothing" {
			t.Fatalf("late Stop changed the next turn: %+v", got)
		}
	default:
		t.Fatal("late Stop did not resolve immediately")
	}
	identityPending(t, answer)
	identityPending(t, a)
	if b.turn != current {
		t.Fatal("late native progress ended the next turn")
	}
	b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["other-input"]}`))
	identityPending(t, answer)
	identityStart(b, second)
	b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":1}`))
	identityUntold(t, b, second, answer, inOrder)
}

func TestNativeTakeAndStopWithdrawalAreExclusive(t *testing.T) {
	onEachConnection(t, takeAndStopWithdrawalAreExclusive)
}

func takeAndStopWithdrawalAreExclusive(t *testing.T, inOrder bool) {
	for _, positive := range []bool{false, true} {
		name := "zero_turn_not_taken"
		turns := "0"
		if positive {
			name, turns = "singleton_positive_taken", "2"
		}
		t.Run(name, func(t *testing.T) {
			b := identityBridge()
			answer := make(chan InboxAnswer, 2)
			b.deliver(delivery{id: "person", message: "dispatch-person", content: "same text", answer: answer, correlated: !inOrder})
			input := b.native.uuid
			identityStart(b, input)
			stopped := make(chan InboxAnswer, 1)
			b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: stopped}, false)
			b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","num_turns":` + turns + `,"user_message_uuids":["` + input + `"]}`))
			select {
			case got := <-answer:
				if got.OK != positive || !positive && got.Code != map[bool]string{false: "not_known", true: "withdrawn"}[inOrder] {
					t.Fatalf("delivery answer: %+v, want taken=%t", got, positive)
				}
			default:
				t.Fatal("delivery was neither taken nor withdrawn")
			}
			select {
			case got := <-stopped:
				if !got.OK || got.Outcome != "stopped" || got.Withdrawn == nil {
					t.Fatalf("Stop answer: %+v", got)
				}
				if withdrawn := !positive && inOrder; withdrawn != slices.Equal(*got.Withdrawn, []string{"dispatch-person"}) || !withdrawn && len(*got.Withdrawn) != 0 {
					t.Fatalf("taken=%t, want withdrawn=%t: %v", positive, withdrawn, got.Withdrawn)
				}
			default:
				t.Fatal("Stop was not answered")
			}
			identityEcho(b, input)
			identityPending(t, answer)
			identityPending(t, stopped)
		})
	}
}

func TestNativeStopThatEndedNoTurnWithdrawsNothingWithoutCapabilities(t *testing.T) {
	b := identityBridge()
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: "person", message: "dispatch-person", content: "same text", answer: answer})
	stopped := identityStop(b)
	identityUnsaid(b)
	identityAnswer(t, answer, false)
	select {
	case got := <-stopped:
		if !got.OK || got.Outcome != "nothing" || got.Withdrawn != nil {
			t.Fatalf("Stop answer %+v, want nothing stopped", got)
		}
	default:
		t.Fatal("Stop was not answered")
	}
}

func TestNativeForeignResultsAndStopBoundThroughRun(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"foreign-result-queued-named", "foreign-result-queued-unnamed", "foreign-result-started-named"} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--resume", sessionID)
			watch := r.idleWatch()
			delivery := r.dialInbox()
			delivery.deliver("waiting", body)
			turn := watch.turnState("watch", true)
			r.expect("agent_start", nil)
			r.sawInput(body)
			stopped := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.release("foreign-result")
			r.waitFor("the foreign result", func() bool { return strings.Contains(r.recorded(), "out foreign-result") })
			r.logged("another turn's result subtype=success")
			delivery.noAnswer()
			clock.raise(3*time.Second - time.Nanosecond)
			stopped.noAnswer()
			delivery.noAnswer()
			clock.raise(3 * time.Second)
			stopped.stopAnswer("stop", "not_taken")
			delivery.noAnswer()
			clock.raise(5 * time.Minute)
			delivery.noAnswer()
			r.release("own-result")
			delivery.deliveryAnswer("waiting", "", "")
			r.expect("agent_end", nil)
		})
	}
}

func TestNativeOwnFinalRowEndsStepThroughRun(t *testing.T) {
	t.Parallel()
	for _, final := range []string{"completed", "cancelled"} {
		for _, stop := range []bool{false, true} {
			t.Run(final+map[bool]string{false: "", true: "_with_stop"}[stop], func(t *testing.T) {
				t.Parallel()
				clock := &stopClock{}
				r := newRigOn(t, clock, "-p", "--resume", sessionID)
				watch := r.idleWatch()
				d := r.dialInbox()
				body := "background-first success started " + final
				if stop {
					body += " stop"
				}
				d.deliver("waiting", body)
				turn := watch.turnState("watch", true)
				r.expect("agent_start", nil)
				d.deliver("next", "say next")
				r.logged("Envoy delivery next waits")
				var stopped *inboxClient
				if stop {
					stopped = r.requestStop("stop", turn)
					r.waitInterrupts(1)
				}
				r.release("background")
				r.logged("another turn's result subtype=success")
				d.noAnswer()
				r.release("own")
				d.deliveryAnswer("waiting", errNotTaken.Error(), "")
				if stop {
					stopped.stopAnswer("stop", "stopped")
				}
				r.sawInput("say next")
				d.deliveryAnswer("next", "", "")
			})
		}
	}
}

func TestNativePromptAfterBackgroundFailureThroughRun(t *testing.T) {
	t.Parallel()
	for _, own := range append(append([]string(nil), finalStates...), "runs") {
		t.Run(own, func(t *testing.T) {
			t.Parallel()
			r := newReportingRig(t, "-p", "--resume", sessionID)
			body := "background-first failure queued " + own
			if own == "runs" {
				body = "background-first failure runs completed"
			}
			r.prompt("p1", body)
			r.expect("agent_start", nil)
			r.release("background")
			failure := r.expect("message_end", nil)
			message, _ := failure["message"].(map[string]any)
			errorMessage, _ := message["errorMessage"].(string)
			if message["stopReason"] != "error" || !strings.Contains(errorMessage, "background-provider-failure") {
				t.Fatalf("background failure frame: %v", failure)
			}
			if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || report.Sequence != 1 {
				t.Fatalf("background report: %+v", report)
			}
			r.release("own")
			if own != "runs" {
				r.expect("response", map[string]any{"id": "p1", "command": "prompt", "success": false, "code": shimwire.CodeSessionBusy})
			}
			r.expect("agent_end", nil)
			if own == "runs" {
				result := r.expect("prompt_result", map[string]any{"id": "p1", "status": shimwire.PromptStatusCompleted})
				if result["error"] != nil {
					t.Fatalf("clean prompt result carries an error: %v", result)
				}
				if report := r.reported(); report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
					t.Fatalf("prompt's own report: %+v", report)
				}
				return
			}
			r.quiet()
			select {
			case report := <-r.reports:
				t.Fatalf("a second report: %+v", report)
			default:
			}
		})
	}
}

func TestNativePromptThatRanIsAnsweredByItsOwnResultThroughRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, prompt, foreign string
		stop                  bool
		status                string
		outcome               string
		httpStatus            int
	}{
		{"own_clean_foreign_clean", "wait p-own", "success", false, shimwire.PromptStatusCompleted, claim.TurnClean, 0},
		{"own_clean_foreign_529", "wait p-own", "failure", false, shimwire.PromptStatusCompleted, claim.TurnClean, 0},
		{"own_529_foreign_clean", "fail-when p-own", "success", false, "error", claim.TurnRefused, 529},
		{"own_clean_stop_foreign_interrupted", "wait p-own", "aborted", true, "aborted", claim.TurnClean, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := &stopClock{}
			r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
			watch := r.idleWatch()
			r.prompt("p1", tc.prompt)
			turn := watch.turnState("watch", true)
			r.expect("agent_start", nil)
			d := r.dialInbox()
			body := "background-first " + tc.foreign + " queued cancelled"
			if tc.stop {
				body += " stop"
			}
			d.person("next", "dispatch-next", body)
			r.logged("Envoy delivery next waits")
			r.release("p-own")
			if tc.httpStatus != 0 {
				own := r.expect("message_end", nil)
				if message, _ := own["message"].(map[string]any); message["stopReason"] != "error" {
					t.Fatalf("the prompt's own failure frame: %v", own)
				}
			}
			r.sawInput("background-first")
			var stop *inboxClient
			if tc.stop {
				stop = r.requestStop("stop", turn)
				r.waitInterrupts(1)
			}
			r.release("background")
			foreignOutcome, foreignStatus := claim.TurnClean, 0
			switch tc.foreign {
			case "failure":
				frame := r.expect("message_end", nil)
				message, _ := frame["message"].(map[string]any)
				if errorMessage, _ := message["errorMessage"].(string); message["stopReason"] != "error" || !strings.Contains(errorMessage, "background-provider-failure") {
					t.Fatalf("foreign failure frame: %v", frame)
				}
				foreignOutcome, foreignStatus = claim.TurnRefused, 529
			case "aborted":
				expectAbortedFrame(t, r.rig)
			}
			if report := r.reported(); !report.Unprompted || report.Outcome != foreignOutcome || report.HTTPStatus != foreignStatus || report.Sequence != 2 {
				t.Fatalf("foreign report: %+v", report)
			}
			r.release("own")
			r.expect("agent_end", nil)
			result := r.expect("prompt_result", map[string]any{"id": "p1", "status": tc.status, "turnSequence": float64(1)})
			if tc.httpStatus == 0 && result["error"] != nil {
				t.Fatalf("prompt result carries an error: %v", result)
			}
			if tc.httpStatus != 0 {
				failure, _ := result["error"].(map[string]any)
				if failure == nil || failure["httpStatus"] != float64(tc.httpStatus) {
					t.Fatalf("prompt result error = %v, want the prompt's own %d", result["error"], tc.httpStatus)
				}
			}
			if report := r.reported(); report.Unprompted || report.Outcome != tc.outcome || report.HTTPStatus != tc.httpStatus || report.Sequence != 1 {
				t.Fatalf("the prompt's turn report: %+v", report)
			}
			if tc.stop {
				stop.stopAnswer("stop", "stopped", "dispatch-next")
				d.deliveryAnswer("next", "withdrawn by a stop of turn "+turn, "withdrawn")
			} else {
				d.deliveryAnswer("next", errNotTaken.Error(), "")
			}
			expectNoExtraReport(t, r)
			r.quiet()
		})
	}
}

func TestNativeTurnIsAnsweredByItsLastOwnResultThroughRun(t *testing.T) {
	t.Parallel()
	t.Run("prompt_own_clean_send_own_529_foreign_clean", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", "wait p-own")
		r.expect("agent_start", nil)
		d := r.dialInbox()
		d.person("s1", "dispatch-s1", "api-error-529 s1 fails")
		r.logged("Envoy delivery s1 waits")
		d.person("next", "dispatch-next", "background-first success queued cancelled")
		r.logged("Envoy delivery next waits")
		r.release("p-own")
		if frame := r.expect("message_end", nil); frame["message"].(map[string]any)["stopReason"] != "error" {
			t.Fatalf("the Send's own failure frame: %v", frame)
		}
		d.deliveryAnswer("s1", "", "")
		r.sawInput("background-first")
		r.release("background")
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
			t.Fatalf("foreign report: %+v", report)
		}
		r.release("own")
		r.expect("agent_end", nil)
		result := r.expect("prompt_result", map[string]any{"id": "p1", "status": "error", "turnSequence": float64(1)})
		failure, _ := result["error"].(map[string]any)
		message, _ := failure["message"].(string)
		if failure == nil || failure["httpStatus"] != float64(529) || !strings.Contains(message, "API Error: 529 overloaded") {
			t.Fatalf("prompt result error = %v, want the newest own step's 529 and its words", result["error"])
		}
		if report := r.reported(); report.Unprompted || report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || report.Sequence != 1 {
			t.Fatalf("the turn's report: %+v", report)
		}
		d.deliveryAnswer("next", errNotTaken.Error(), "")
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("send_own_clean_foreign_529", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		d := r.dialInbox()
		d.person("s1", "dispatch-s1", "wait s1-own")
		r.expect("agent_start", nil)
		d.person("next", "dispatch-next", "background-first failure queued cancelled")
		r.logged("Envoy delivery next waits")
		r.release("s1-own")
		d.deliveryAnswer("s1", "", "")
		r.sawInput("background-first")
		r.release("background")
		if frame := r.expect("message_end", nil); frame["message"].(map[string]any)["stopReason"] != "error" {
			t.Fatalf("foreign failure frame: %v", frame)
		}
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || report.Sequence != 2 {
			t.Fatalf("foreign report: %+v", report)
		}
		r.release("own")
		r.expect("agent_end", nil)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.HTTPStatus != 0 || report.Sequence != 1 {
			t.Fatalf("the Send's turn report: %+v", report)
		}
		d.deliveryAnswer("next", errNotTaken.Error(), "")
		expectNoExtraReport(t, r)
		r.quiet()
	})
}

func TestNativeTurnReportIsNumberedByItsNewestOwnResultThroughRun(t *testing.T) {
	t.Parallel()
	t.Run("a_newer_own_result_leaves_the_reservation_unused", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", "wait p-own")
		r.expect("agent_start", nil)
		d := r.dialInbox()
		d.person("next", "dispatch-next", "background-first success runs completed")
		r.logged("Envoy delivery next waits")
		r.release("p-own")
		r.sawInput("background-first")
		r.release("background")
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
			t.Fatalf("foreign report: %+v", report)
		}
		r.release("own")
		r.expect("agent_end", nil)
		r.expect("prompt_result", map[string]any{"id": "p1", "status": shimwire.PromptStatusCompleted, "turnSequence": float64(3)})
		if report := r.reported(); report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 3 {
			t.Fatalf("the turn's report: %+v", report)
		}
		d.deliveryAnswer("next", "", "")
		d.person("third", "dispatch-third", "say the third")
		r.expect("agent_start", nil)
		r.expect("agent_end", nil)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 4 {
			t.Fatalf("the next turn's report: %+v", report)
		}
		d.deliveryAnswer("third", "", "")
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("an_exit_with_a_reservation_reports_nothing_more", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", "wait p-own")
		r.expect("agent_start", nil)
		d := r.dialInbox()
		d.person("next", "dispatch-next", "background-first failure exit completed")
		r.logged("Envoy delivery next waits")
		r.release("p-own")
		r.sawInput("background-first")
		r.release("background")
		if frame := r.expect("message_end", nil); frame["message"].(map[string]any)["stopReason"] != "error" {
			t.Fatalf("foreign failure frame: %v", frame)
		}
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || report.Sequence != 2 {
			t.Fatalf("foreign report: %+v", report)
		}
		r.release("own")
		d.deliveryAnswer("next", errClaudeExited.Error(), "")
		r.logged("Claude Code exited with status 0")
		expectNoExtraReport(t, r)
		r.quiet()
	})
}

func expectAbortedFrame(t *testing.T, r *rig) {
	t.Helper()
	frame := r.expect("message_end", nil)
	message, _ := frame["message"].(map[string]any)
	if message["stopReason"] != "aborted" || message["errorMessage"] != nil {
		t.Fatalf("captured end frame = %v, want aborted with no errorMessage", frame)
	}
}

func expectNoExtraReport(t *testing.T, r *reportingRig) {
	t.Helper()
	select {
	case report := <-r.reports:
		t.Fatalf("unexpected extra turn report: %+v", report)
	default:
	}
}

func TestNativeStopAtHeldInterruptedResultThroughRun(t *testing.T) {
	t.Parallel()
	clock := &stopClock{}
	r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
	watch := r.idleWatch()
	d := r.dialInbox()
	d.person("waiting", "dispatch-waiting", "background-first aborted queued cancelled stop")
	turn := watch.turnState("watch", true)
	r.expect("agent_start", nil)
	d.person("next", "dispatch-next", "say next")
	r.logged("Envoy delivery next waits")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("background")
	expectAbortedFrame(t, r.rig)
	if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
		t.Fatalf("background report: %+v", report)
	}
	stop.noAnswer()
	d.noAnswer()
	r.release("own")
	r.expect("agent_end", nil)
	stop.stopAnswer("stop", "stopped", "dispatch-waiting", "dispatch-next")
	withdrawn := "withdrawn by a stop of turn " + turn
	d.deliveryAnswer("waiting", withdrawn, "withdrawn")
	d.deliveryAnswer("next", withdrawn, "withdrawn")
	expectNoExtraReport(t, r)
	r.quiet()
}

func TestNativeCapturedInterruptedDisplayThroughRun(t *testing.T) {
	t.Parallel()
	t.Run("pending_stop_own_clean", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
		watch := r.idleWatch()
		d := r.dialInbox()
		d.person("waiting", "dispatch-waiting", "background-first aborted runs completed stop")
		turn := watch.turnState("watch", true)
		r.expect("agent_start", nil)
		d.person("next", "dispatch-next", "say next")
		r.logged("Envoy delivery next waits")
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		stop.noAnswer()
		d.noAnswer()
		r.release("own")
		d.deliveryAnswer("waiting", "", "")
		r.expect("agent_end", nil)
		stop.stopAnswer("stop", "stopped", "dispatch-next")
		d.deliveryAnswer("next", "withdrawn by a stop of turn "+turn, "withdrawn")
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
			t.Fatalf("own report: %+v", report)
		}
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("expired_stop_own_clean", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
		watch := r.idleWatch()
		d := r.dialInbox()
		d.person("waiting", "dispatch-waiting", "background-first aborted runs completed stop")
		turn := watch.turnState("watch", true)
		r.expect("agent_start", nil)
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		clock.raise(3 * time.Second)
		stop.stopAnswer("stop", "not_taken")
		d.noAnswer()
		r.release("own")
		d.deliveryAnswer("waiting", "", "")
		r.expect("agent_end", nil)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
			t.Fatalf("own report: %+v", report)
		}
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("pending_stop_exit", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
		watch := r.idleWatch()
		d := r.dialInbox()
		d.person("waiting", "dispatch-waiting", "background-first aborted exit cancelled stop")
		turn := watch.turnState("watch", true)
		r.expect("agent_start", nil)
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		r.release("own")
		d.deliveryAnswer("waiting", errClaudeExited.Error(), "")
		var got stopWireAnswer
		stop.readLine(&got)
		if got.ID != "stop" || got.OK || got.Error != errClaudeExited.Error() {
			t.Fatalf("stop exit answer: %+v", got)
		}
		r.logged("Claude Code exited with status 0")
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("no_stop_keeps_error", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		d := r.dialInbox()
		d.deliver("waiting", "background-first aborted runs completed")
		r.expect("agent_start", nil)
		r.release("background")
		frame := r.expect("message_end", nil)
		message, _ := frame["message"].(map[string]any)
		errorMessage, _ := message["errorMessage"].(string)
		if message["stopReason"] != "error" || !strings.Contains(errorMessage, "background-interrupted") {
			t.Fatalf("no-stop interrupted frame = %v, want error", frame)
		}
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		r.release("own")
		d.deliveryAnswer("waiting", "", "")
		r.expect("agent_end", nil)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
			t.Fatalf("own report: %+v", report)
		}
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("clean_background_control", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		d := r.dialInbox()
		d.deliver("waiting", "background-first success runs completed")
		r.expect("agent_start", nil)
		r.release("background")
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		r.release("own")
		d.deliveryAnswer("waiting", "", "")
		r.expect("agent_end", nil)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
			t.Fatalf("own report: %+v", report)
		}
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("own_provider_failure_control", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
		watch := r.idleWatch()
		d := r.dialInbox()
		d.person("waiting", "dispatch-waiting", "background-first aborted runs-529 completed stop")
		turn := watch.turnState("watch", true)
		r.expect("agent_start", nil)
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		clock.raise(3 * time.Second)
		stop.stopAnswer("stop", "not_taken")
		r.release("own")
		d.deliveryAnswer("waiting", "", "")
		failure := r.expect("message_end", nil)
		message, _ := failure["message"].(map[string]any)
		if message["stopReason"] != "error" {
			t.Fatalf("own provider failure frame = %v, want error", failure)
		}
		r.expect("agent_end", nil)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || report.Sequence != 2 {
			t.Fatalf("own 529 report: %+v", report)
		}
		expectNoExtraReport(t, r)
		r.quiet()
	})
}

func TestNativePromptCapturedInterruptedThroughRun(t *testing.T) {
	t.Parallel()
	for _, expire := range []bool{false, true} {
		name := "pending_stop_own_clean"
		if expire {
			name = "expired_stop_own_clean"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := &stopClock{}
			r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
			watch := r.idleWatch()
			r.prompt("p1", "background-first aborted runs completed stop")
			turn := watch.turnState("watch", true)
			r.expect("agent_start", nil)
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.release("background")
			expectAbortedFrame(t, r.rig)
			if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
				t.Fatalf("background report: %+v", report)
			}
			if expire {
				clock.raise(3 * time.Second)
				stop.stopAnswer("stop", "not_taken")
			}
			r.release("own")
			r.expect("agent_end", nil)
			result := r.expect("prompt_result", map[string]any{"id": "p1", "status": shimwire.PromptStatusCompleted})
			if result["error"] != nil {
				t.Fatalf("clean prompt result carries an error: %v", result)
			}
			if !expire {
				stop.stopAnswer("stop", "nothing")
			}
			if report := r.reported(); report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 2 {
				t.Fatalf("prompt own report: %+v", report)
			}
			expectNoExtraReport(t, r)
			r.quiet()
		})
	}
	t.Run("pending_stop_own_final", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
		watch := r.idleWatch()
		r.prompt("p1", "background-first aborted queued cancelled stop")
		turn := watch.turnState("watch", true)
		r.expect("agent_start", nil)
		d := r.dialInbox()
		d.person("next", "dispatch-next", "say next")
		r.logged("Envoy delivery next waits")
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		r.release("own")
		r.expect("response", map[string]any{"id": "p1", "command": "prompt", "success": false, "code": shimwire.CodeSessionBusy})
		r.expect("agent_end", nil)
		stop.stopAnswer("stop", "stopped", "dispatch-next")
		d.deliveryAnswer("next", "withdrawn by a stop of turn "+turn, "withdrawn")
		expectNoExtraReport(t, r)
		r.quiet()
	})
	t.Run("pending_stop_exit", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
		watch := r.idleWatch()
		r.prompt("p1", "background-first aborted exit cancelled stop")
		turn := watch.turnState("watch", true)
		r.expect("agent_start", nil)
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		r.release("own")
		var got stopWireAnswer
		stop.readLine(&got)
		if got.ID != "stop" || got.OK || got.Error != errClaudeExited.Error() {
			t.Fatalf("stop exit answer: %+v", got)
		}
		r.logged("Claude Code exited with status 0")
		expectNoExtraReport(t, r)
		r.quiet()
	})
}

const nextInput = "1547e889-7355-4a40-ac5b-51e618223ee9"

const zeroTurnInterrupt = `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","num_turns":0,"user_message_uuids":["` + recordedInput + `"]}`

const twoInputInterrupt = `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","num_turns":1,"user_message_uuids":["` + recordedInput + `","other-input"]}`

const oneTurnInterrupt = `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","num_turns":1,"user_message_uuids":["` + recordedInput + `"]}`

func identityRefused(t *testing.T, ch <-chan InboxAnswer, code string) {
	t.Helper()
	select {
	case got := <-ch:
		if got.OK || got.Code != code || got.Error == "" {
			t.Fatalf("answer %+v, want code %q and a reason", got, code)
		}
	default:
		t.Fatalf("no answer, want code %q", code)
	}
}

func identityStop(b *bridge) <-chan InboxAnswer {
	stopped := make(chan InboxAnswer, 2)
	b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: stopped}, false)
	return stopped
}

func identityStopped(t *testing.T, ch <-chan InboxAnswer, withdrawn ...string) []string {
	t.Helper()
	select {
	case got := <-ch:
		if !got.OK || got.Outcome != "stopped" || got.Withdrawn == nil || got.WithdrawnInputs == nil || !slices.Equal(*got.Withdrawn, withdrawn) {
			t.Fatalf("Stop answer %+v, want stopped with %v withdrawn", got, withdrawn)
		}
		return *got.WithdrawnInputs
	default:
		t.Fatal("Stop was not answered")
		return nil
	}
}

func identityPerson(b *bridge) (string, <-chan InboxAnswer) {
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: "person", message: "dispatch-person", content: "same text", answer: answer, correlated: true})
	return b.native.uuid, answer
}

func identityStable(b *bridge, id, input string) <-chan InboxAnswer {
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: id, uuid: input, message: "dispatch-" + id, content: "same text", answer: answer, correlated: true})
	return answer
}

func identityRepeat(b *bridge, input string) <-chan InboxAnswer {
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: "repeat", message: "dispatch-person", repeats: input, content: "a card of the same text", answer: answer, correlated: true})
	return answer
}

func identityCancelled(b *bridge) {
	input := b.native.uuid
	identityRow(b, input, "cancelled")
	identityLine(b, input, zeroTurnInterrupt)
}

func identityUnsaid(b *bridge) {
	identityStart(b, b.native.uuid)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
}

func identityStoppedTurn(b *bridge) {
	running, _ := identitySend(b, "stopped")
	identityStart(b, running)
	identityStop(b)
	identityLine(b, running, oneTurnInterrupt)
}

func TestNativeStopOfARepeatedMessage(t *testing.T) {
	first := func(b *bridge) { identityStable(b, "person", recordedInput) }
	later := func(b *bridge) { identityRepeat(b, recordedInput) }
	for _, tc := range []struct {
		name      string
		earlier   []func(b *bridge)
		waits     func(b *bridge)
		during    func(b *bridge)
		withdrawn []string
		open      bool
	}{
		{name: "this bridge never had the first copy"},
		{name: "this bridge never had the first copy, and the Stop cancels the repeat", during: identityCancelled},
		{name: "the first copy waits too", waits: first, withdrawn: []string{"dispatch-person"}},
		{name: "Claude Code dropped the first copy", earlier: []func(b *bridge){first, identityCancelled}, withdrawn: []string{"dispatch-person"}},
		{name: "Claude Code dropped the first copy, and a later one waits too", earlier: []func(b *bridge){first, identityCancelled}, waits: later,
			withdrawn: []string{"dispatch-person"}},
		{name: "Claude Code dropped the first copy and a later one", earlier: []func(b *bridge){first, identityCancelled, later, identityCancelled},
			withdrawn: []string{"dispatch-person"}},
		{name: "the Stop cancels the first copy", earlier: []func(b *bridge){first}, during: identityCancelled, withdrawn: []string{"dispatch-person"}},
		{name: "Claude Code did not say whether it took the first copy", earlier: []func(b *bridge){first, identityUnsaid}, open: true},
		{name: "Claude Code dropped the first copy, and did not say whether it took a later one",
			earlier: []func(b *bridge){first, identityCancelled, later, identityUnsaid}, open: true},
		{name: "the stopped turn runs the first copy", earlier: []func(b *bridge){first},
			during: func(b *bridge) { identityLine(b, b.native.uuid, twoInputInterrupt) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			for _, step := range tc.earlier {
				step(b)
			}
			during := tc.during
			if during == nil {
				running, _ := identitySend(b, "running")
				identityStart(b, running)
				during = func(b *bridge) { identityLine(b, running, oneTurnInterrupt) }
			}
			if tc.waits != nil {
				tc.waits(b)
			}
			repeat := identityRepeat(b, recordedInput)
			stopped := identityStop(b)
			if tc.open {
				identityRefused(t, repeat, "not_known")
				during(b)
				if inputs := identityStopped(t, stopped); len(inputs) != 0 {
					t.Fatalf("the Stop names the inputs %v as withdrawn, want none", inputs)
				}
				return
			}
			identityPending(t, repeat)
			during(b)
			code := "not_known"
			if tc.withdrawn != nil {
				code = "withdrawn"
			}
			identityRefused(t, repeat, code)
			inputs := identityStopped(t, stopped, tc.withdrawn...)
			if !slices.Equal(inputs, slices.Repeat([]string{recordedInput}, len(tc.withdrawn))) {
				t.Fatalf("the Stop names the inputs %v as withdrawn, want the message's first one", inputs)
			}
			if b.turn != "" || len(b.queue) != 0 {
				t.Fatalf("turn %q runs after the Stop, with %d waiting", b.turn, len(b.queue))
			}
		})
	}
}

func TestNativeLaterCopyOfAWaitingMessageThatAStopWithdrewDoesNotRun(t *testing.T) {
	b := identityBridge()
	running, _ := identitySend(b, "running")
	identityStart(b, running)
	first := identityStable(b, "person", recordedInput)
	stopped := identityStop(b)
	identityLine(b, running, oneTurnInterrupt)
	identityRefused(t, first, "withdrawn")
	identityStopped(t, stopped, "dispatch-person")
	written := len(b.toClaude.pending)
	identityRefused(t, identityRepeat(b, recordedInput), "withdrawn")
	if b.turn != "" || len(b.queue) != 0 || len(b.toClaude.pending) != written {
		t.Fatal("a later copy of a message that a Stop withdrew went to Claude Code")
	}
}

func TestNativeLaterCopyOfAMessageThatAStopCalledNotKnownDoesNotRun(t *testing.T) {
	first := func(b *bridge) <-chan InboxAnswer { return identityStable(b, "person", recordedInput) }
	for _, tc := range []struct {
		name string
		stop func(b *bridge) <-chan InboxAnswer
	}{
		{name: "in the turn that the Stop ended", stop: func(b *bridge) <-chan InboxAnswer {
			answer := first(b)
			identityStart(b, recordedInput)
			identityStop(b)
			identityLine(b, recordedInput, zeroTurnInterrupt)
			return answer
		}},
		{name: "open from an earlier turn", stop: func(b *bridge) <-chan InboxAnswer {
			answer := first(b)
			identityUnsaid(b)
			identityStoppedTurn(b)
			return answer
		}},
		{name: "a copy of an input that this bridge never had", stop: func(b *bridge) <-chan InboxAnswer {
			running, _ := identitySend(b, "running")
			identityStart(b, running)
			answer := identityRepeat(b, recordedInput)
			identityStop(b)
			identityLine(b, running, oneTurnInterrupt)
			return answer
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			identityRefused(t, tc.stop(b), "not_known")
			written := len(b.toClaude.pending)
			identityRefused(t, identityRepeat(b, recordedInput), "not_known")
			if b.turn != "" || len(b.queue) != 0 || len(b.toClaude.pending) != written {
				t.Fatal("a later copy of a message that a Stop called not known went to Claude Code")
			}
		})
	}
}

func TestNativeFirstLineReadAfterItsLaterCopyGivesWayToIt(t *testing.T) {
	running := func(b *bridge) {
		input, _ := identitySend(b, "running")
		identityStart(b, input)
	}
	for _, tc := range []struct {
		name          string
		before, after func(b *bridge)
		code          string
		later         func(t *testing.T, b *bridge, later <-chan InboxAnswer)
	}{
		{name: "the copy waits", before: running, code: "repeat_pending", later: func(t *testing.T, b *bridge, later <-chan InboxAnswer) {
			identityPending(t, later)
			identityOwnResult(b, b.native.uuid)
			identityStart(b, b.native.uuid)
			identityEcho(b, b.native.uuid)
			identityAnswer(t, later, true)
		}},
		{name: "Claude Code has the copy", code: "repeat_pending", later: func(t *testing.T, b *bridge, later <-chan InboxAnswer) {
			identityPending(t, later)
			identityStart(b, b.native.uuid)
			identityEcho(b, b.native.uuid)
			identityAnswer(t, later, true)
		}},
		{name: "the copy is open past its step", after: identityUnsaid, code: "repeat_pending", later: func(t *testing.T, b *bridge, later <-chan InboxAnswer) {
			identityPending(t, later)
		}},
		{name: "the copy ran", after: func(b *bridge) {
			input := b.native.uuid
			identityStart(b, input)
			identityEcho(b, input)
			identityOwnResult(b, input)
		}, code: "repeat_pending", later: func(t *testing.T, b *bridge, later <-chan InboxAnswer) {
			identityAnswer(t, later, true)
		}},
		{name: "a Stop answered the copy", after: func(b *bridge) {
			input := b.native.uuid
			identityStart(b, input)
			identityStop(b)
			identityLine(b, input, zeroTurnInterrupt)
		}, code: "not_known", later: func(t *testing.T, b *bridge, later <-chan InboxAnswer) {
			identityRefused(t, later, "not_known")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			if tc.before != nil {
				tc.before(b)
			}
			written := len(b.toClaude.pending)
			later := identityRepeat(b, recordedInput)
			if tc.after != nil {
				tc.after(b)
			}
			first := identityStable(b, "person", recordedInput)
			identityRefused(t, first, tc.code)
			tc.later(t, b, later)
			inputs := 0
			for _, line := range b.toClaude.pending[written:] {
				if strings.Contains(string(line.data), `"type":"user"`) {
					inputs++
				}
			}
			if inputs != 1 {
				t.Fatalf("Claude Code got the message %d times", inputs)
			}
		})
	}
}

func TestNativeFirstLineOfADroppedLaterCopyRuns(t *testing.T) {
	b := identityBridge()
	later := identityRepeat(b, recordedInput)
	identityCancelled(b)
	identityAnswer(t, later, false)
	first := identityStable(b, "person", recordedInput)
	identityPending(t, first)
	if b.native.uuid != recordedInput {
		t.Fatal("the first line did not go to Claude Code, which dropped its later copy")
	}
}

func TestNativeEarlyEchoStartsAnInputWithoutCapabilities(t *testing.T) {
	b := identityBridge()
	input, answer := identitySendOn(b, "input", true)
	identityRow(b, input, "queued")
	identityEcho(b, input)
	identityAnswer(t, answer, true)
	stopped := identityStop(b)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming"}`))
	identityStopped(t, stopped)
	if b.turn != "" {
		t.Fatalf("turn %q still runs", b.turn)
	}
}

func TestNativeStopWithdrawsARetryBesideAnOpenFirstAttempt(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "person", recordedInput)
	identityUnsaid(b)
	identityOpen(t, b, recordedInput, first)
	running, _ := identitySend(b, "running")
	identityStart(b, running)
	retry := identityStable(b, "person", nextInput)
	stopped := identityStop(b)
	identityRefused(t, first, "not_known")
	identityLine(b, running, oneTurnInterrupt)
	identityRefused(t, retry, "withdrawn")
	if inputs := identityStopped(t, stopped, "dispatch-person"); !slices.Equal(inputs, []string{nextInput}) {
		t.Fatalf("the Stop names the inputs %v as withdrawn, want the Retry's alone", inputs)
	}
}

func TestNativeLaterCopyTakesThePlaceOfAWaitingOne(t *testing.T) {
	for _, tc := range []struct {
		name    string
		earlier []func(b *bridge)
		waits   func(b *bridge) <-chan InboxAnswer
	}{
		{name: "the first copy waits", waits: func(b *bridge) <-chan InboxAnswer { return identityStable(b, "person", recordedInput) }},
		{name: "a second copy took the first one's place", waits: func(b *bridge) <-chan InboxAnswer {
			identityStable(b, "person", recordedInput)
			return identityRepeat(b, recordedInput)
		}},
		{name: "Claude Code dropped the first copy, and a second one waits",
			earlier: []func(b *bridge){func(b *bridge) { identityStable(b, "person", recordedInput) }, identityCancelled},
			waits:   func(b *bridge) <-chan InboxAnswer { return identityRepeat(b, recordedInput) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			for _, step := range tc.earlier {
				step(b)
			}
			running, _ := identitySend(b, "running")
			identityStart(b, running)
			written := len(b.toClaude.pending)
			waiting := tc.waits(b)
			behind := identityStable(b, "behind", nextInput)
			later := identityRepeat(b, recordedInput)
			identityRefused(t, waiting, "repeat_pending")
			identityPending(t, later)
			identityOwnResult(b, running)
			input := b.native.uuid
			if input == nextInput {
				t.Fatal("the later copy went behind the messages that came after the waiting one")
			}
			identityStart(b, input)
			identityEcho(b, input)
			identityAnswer(t, later, true)
			identityOwnResult(b, input)
			if b.native.uuid != nextInput {
				t.Fatalf("input %s runs after the message, want the one behind it", b.native.uuid)
			}
			identityStart(b, nextInput)
			identityOwnResult(b, nextInput)
			identityAnswer(t, behind, true)
			identityPending(t, waiting)
			identityPending(t, later)
			if b.turn != "" || len(b.toClaude.pending) != written+2 {
				t.Fatalf("Claude Code got %d inputs, want the message and the one behind it once each", len(b.toClaude.pending)-written)
			}
		})
	}
}

func TestNativeLaterCopyTakesThePlaceOfASentOne(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(map[bool]string{false: "before Claude Code starts it", true: "before Claude Code echoes it"}[started], func(t *testing.T) {
			b := identityBridge()
			first := identityStable(b, "person", recordedInput)
			written := len(b.toClaude.pending)
			if started {
				identityStart(b, recordedInput)
			}
			later := identityRepeat(b, recordedInput)
			identityRefused(t, first, "repeat_pending")
			identityPending(t, later)
			if !started {
				identityStart(b, recordedInput)
			}
			identityEcho(b, recordedInput)
			identityAnswer(t, later, true)
			identityOwnResult(b, recordedInput)
			identityPending(t, first)
			identityPending(t, later)
			if b.turn != "" || len(b.toClaude.pending) != written {
				t.Fatalf("Claude Code got %d more inputs, want the first copy alone", len(b.toClaude.pending)-written)
			}
		})
	}
}

func TestNativeLaterCopyOfASentOneThatAStopCancelsIsWithdrawn(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "person", recordedInput)
	stopped := identityStop(b)
	later := identityRepeat(b, recordedInput)
	identityRefused(t, first, "repeat_pending")
	identityCancelled(b)
	identityRefused(t, later, "withdrawn")
	if inputs := identityStopped(t, stopped, "dispatch-person"); !slices.Equal(inputs, []string{recordedInput}) {
		t.Fatalf("the Stop names the inputs %v as withdrawn, want the message's first one once", inputs)
	}
	if b.turn != "" || len(b.queue) != 0 {
		t.Fatalf("turn %q runs after the Stop, with %d waiting", b.turn, len(b.queue))
	}
}

func TestNativeLaterCopyOfAConfirmedOneIsRefused(t *testing.T) {
	first := func(b *bridge) { identityStable(b, "person", recordedInput) }
	starts := func(b *bridge) { identityStart(b, b.native.uuid) }
	echoes := func(b *bridge) { identityEcho(b, b.native.uuid) }
	ends := func(b *bridge) { identityOwnResult(b, b.native.uuid) }
	for _, tc := range []struct {
		name    string
		earlier []func(b *bridge)
	}{
		{name: "its turn runs", earlier: []func(b *bridge){first, starts, echoes}},
		{name: "its turn is over", earlier: []func(b *bridge){first, starts, echoes, ends}},
		{name: "its own result alone confirmed it", earlier: []func(b *bridge){first, starts, ends}},
		{name: "a second copy was the confirmed one",
			earlier: []func(b *bridge){first, identityCancelled, func(b *bridge) { identityRepeat(b, recordedInput) }, starts, echoes}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			for _, step := range tc.earlier {
				step(b)
			}
			written := len(b.toClaude.pending)
			identityRefused(t, identityRepeat(b, recordedInput), "repeat_pending")
			if len(b.queue) != 0 || len(b.toClaude.pending) != written {
				t.Fatalf("%d copies wait and Claude Code got %d more inputs, want none", len(b.queue), len(b.toClaude.pending)-written)
			}
		})
	}
}

func TestNativeLaterCopyOfAnOpenMessageWaitsWithIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		ends func(t *testing.T, b *bridge, later <-chan InboxAnswer)
	}{
		{name: "until Claude Code names its input", ends: func(t *testing.T, b *bridge, later <-chan InboxAnswer) {
			identityEcho(b, recordedInput)
			identityAnswer(t, later, true)
		}},
		{name: "until a Stop", ends: func(t *testing.T, b *bridge, later <-chan InboxAnswer) {
			identityStoppedTurn(b)
			identityRefused(t, later, "not_known")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			first := identityStable(b, "person", recordedInput)
			identityUnsaid(b)
			written := len(b.toClaude.pending)
			second := identityRepeat(b, recordedInput)
			identityRefused(t, first, "repeat_pending")
			later := identityRepeat(b, recordedInput)
			identityRefused(t, second, "repeat_pending")
			if len(b.queue) != 0 || len(b.toClaude.pending) != written {
				t.Fatalf("%d copies wait and Claude Code got %d more inputs, want none", len(b.queue), len(b.toClaude.pending)-written)
			}
			identityOpen(t, b, recordedInput, later)
			next := identityStable(b, "next", nextInput)
			identityStart(b, nextInput)
			identityEcho(b, nextInput)
			identityAnswer(t, next, true)
			identityOwnResult(b, nextInput)
			identityOpen(t, b, recordedInput, later)
			tc.ends(t, b, later)
			if len(b.unsettled) != 0 {
				t.Fatalf("the message stayed open: %+v", b.unsettled)
			}
		})
	}
}

func TestNativeStopWithdrawsAnEchoedInputThatClaudeCodeDropped(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "person", recordedInput)
	identityRow(b, recordedInput, "queued")
	identityEcho(b, recordedInput)
	identityPending(t, first)
	stopped := identityStop(b)
	identityCancelled(b)
	identityRefused(t, first, "withdrawn")
	if inputs := identityStopped(t, stopped, "dispatch-person"); !slices.Equal(inputs, []string{recordedInput}) {
		t.Fatalf("the Stop names the inputs %v as withdrawn, want the message's own once", inputs)
	}
	written := len(b.toClaude.pending)
	identityRefused(t, identityRepeat(b, recordedInput), "withdrawn")
	if b.turn != "" || len(b.toClaude.pending) != written {
		t.Fatal("a later copy of a message that a Stop withdrew went to Claude Code")
	}
	retry := identityStable(b, "person", nextInput)
	identityStart(b, nextInput)
	identityEcho(b, nextInput)
	identityAnswer(t, retry, true)
}

func TestNativeLaterCopyOfAConfirmedOneThatAStopDroppedRuns(t *testing.T) {
	onEachConnection(t, laterCopyOfAConfirmedCardThatAStopDroppedRuns)
}

func laterCopyOfAConfirmedCardThatAStopDroppedRuns(t *testing.T, inOrder bool) {
	b := identityBridge()
	input, first := identitySendOn(b, "card", inOrder)
	identityRow(b, input, "queued")
	identityEcho(b, input)
	if inOrder {
		identityAnswer(t, first, true)
	}
	stopped := identityStop(b)
	identityPending(t, first)
	identityCancelled(b)
	if !inOrder {
		identityAnswer(t, first, false)
	}
	identityStopped(t, stopped)
	written := len(b.toClaude.pending)
	again, later := identitySendOn(b, "card", inOrder)
	if again == input || len(b.toClaude.pending) != written+1 {
		t.Fatal("a card that Claude Code confirmed and then dropped did not go to it again under an input of its own")
	}
	identityStart(b, again)
	identityEcho(b, again)
	identityAnswer(t, later, true)
}

func TestNativeLaterCopyOfAnEchoedOneThatClaudeCodeDroppedRuns(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "person", recordedInput)
	identityRow(b, recordedInput, "queued")
	identityEcho(b, recordedInput)
	identityCancelled(b)
	identityAnswer(t, first, false)
	written := len(b.toClaude.pending)
	again := identityRepeat(b, recordedInput)
	if b.native.uuid == recordedInput || len(b.toClaude.pending) != written+1 {
		t.Fatal("a message that Claude Code echoed and then dropped with no Stop did not go to it again")
	}
	identityStart(b, b.native.uuid)
	identityEcho(b, b.native.uuid)
	identityAnswer(t, again, true)
}

func TestNativeEchoBeforeTheStartCountsOnlyWithATurn(t *testing.T) {
	unnamed := `{"type":"result","subtype":"error_during_execution","is_error":true}`
	for _, tc := range []struct {
		name                     string
		person, started, stopped bool
		result                   string
		taken                    bool
		code                     string
	}{
		{name: "its result ran a turn", person: true, result: oneTurnInterrupt, taken: true},
		{name: "it started, and its result ran a turn", person: true, started: true, result: oneTurnInterrupt, taken: true},
		{name: "a merged result ran a turn", person: true, started: true, result: twoInputInterrupt, taken: true},
		{name: "a message with no turn", person: true, result: zeroTurnInterrupt},
		{name: "a card with no turn", result: zeroTurnInterrupt},
		{name: "a started message with an unnamed result", person: true, started: true, result: unnamed},
		{name: "a stopped message with no turn", person: true, stopped: true, result: zeroTurnInterrupt, code: "not_known"},
		{name: "a stopped message that started, with no turn", person: true, started: true, stopped: true, result: zeroTurnInterrupt, code: "not_known"},
		{name: "a stopped card with no turn", stopped: true, result: zeroTurnInterrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			var answer <-chan InboxAnswer
			if tc.person {
				answer = identityStable(b, "person", recordedInput)
			} else {
				_, answer = identitySend(b, "card")
			}
			input := b.native.uuid
			identityRow(b, input, "queued")
			identityEcho(b, input)
			if tc.started {
				identityRow(b, input, "started")
			}
			identityPending(t, answer)
			if tc.stopped {
				identityStop(b)
			}
			identityLine(b, input, tc.result)
			switch {
			case tc.taken:
				identityAnswer(t, answer, true)
			case tc.code != "":
				identityRefused(t, answer, tc.code)
			default:
				identityOpen(t, b, input, answer)
			}
			if b.turn != "" {
				t.Fatalf("the echoed input holds turn %q", b.turn)
			}
		})
	}
}

func TestNativeEchoBeforeTheStartWaitsForItsOwnEnd(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(fmt.Sprintf("started=%t", started), func(t *testing.T) {
			b := identityBridge()
			input, answer := identitySend(b, "card")
			identityRow(b, input, "queued")
			identityEcho(b, input)
			if started {
				identityRow(b, input, "started")
			}
			identityOwnResult(b, "other-input")
			identityPending(t, answer)
			identityRow(b, input, "completed")
			if started {
				identityPending(t, answer)
				identityOwnResult(b, input)
			}
			identityAnswer(t, answer, true)
			if b.turn != "" {
				t.Fatalf("turn %q runs on after the input's end", b.turn)
			}
		})
	}
}

func TestNativeLaterCopyOfAnEchoedMessageWithNoTurnWaits(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "person", recordedInput)
	identityRow(b, recordedInput, "queued")
	identityEcho(b, recordedInput)
	identityUnsaid(b)
	identityOpen(t, b, recordedInput, first)
	later := identityRepeat(b, recordedInput)
	identityRefused(t, first, "repeat_pending")
	identityPending(t, later)
}

func TestNativeOpenInputThatClaudeCodeDropsIsNotTaken(t *testing.T) {
	for _, started := range []bool{false, true} {
		for _, state := range finalStates {
			t.Run(fmt.Sprintf("%s, started=%t", state, started), func(t *testing.T) {
				b := identityBridge()
				input, answer := identitySend(b, "card")
				identityRow(b, input, "queued")
				if started {
					identityRow(b, input, "started")
				}
				identityStop(b)
				identityLine(b, input, zeroTurnInterrupt)
				identityOpen(t, b, input, answer)
				identityRow(b, input, state)
				if started || state == "completed" {
					identityOpen(t, b, input, answer)
					return
				}
				identityAnswer(t, answer, false)
				if len(b.unsettled) != 0 {
					t.Fatalf("the dropped input stays open: %+v", b.unsettled)
				}
			})
		}
	}
}

func TestNativeMessageComesAgainAfterClaudeCodeDropsItsMergedCopies(t *testing.T) {
	b := identityBridge()
	running, _ := identitySend(b, "running")
	identityStart(b, running)
	identityStable(b, "person", recordedInput)
	later := identityRepeat(b, recordedInput)
	identityOwnResult(b, running)
	identityCancelled(b)
	identityAnswer(t, later, false)
	written := len(b.toClaude.pending)
	again := identityRepeat(b, recordedInput)
	if b.native.uuid == recordedInput || len(b.toClaude.pending) != written+1 {
		t.Fatal("a message that Claude Code dropped did not go to it again under an input of its own")
	}
	identityStart(b, b.native.uuid)
	identityOwnResult(b, b.native.uuid)
	identityAnswer(t, again, true)
}

func TestNativeLaterCopyEchoedBeforeItIsQueuedWaitsForItsEnd(t *testing.T) {
	copied := func(t *testing.T) (*bridge, string, <-chan InboxAnswer) {
		b := identityBridge()
		identityStable(b, "person", recordedInput)
		identityCancelled(b)
		later := identityRepeat(b, recordedInput)
		input := b.native.uuid
		identityEcho(b, input)
		identityPending(t, later)
		return b, input, later
	}
	t.Run("it runs", func(t *testing.T) {
		b, input, later := copied(t)
		identityStart(b, input)
		identityOwnResult(b, input)
		identityAnswer(t, later, true)
		identityRefused(t, identityRepeat(b, recordedInput), "repeat_pending")
	})
	t.Run("only its result names it", func(t *testing.T) {
		b, input, later := copied(t)
		identityOwnResult(b, input)
		identityAnswer(t, later, true)
	})
	for _, queued := range []bool{true, false} {
		t.Run(fmt.Sprintf("Claude Code drops it, queued=%t", queued), func(t *testing.T) {
			b, input, later := copied(t)
			if queued {
				identityRow(b, input, "queued")
			}
			identityCancelled(b)
			identityAnswer(t, later, false)
			again := identityRepeat(b, recordedInput)
			identityPending(t, again)
			if b.native.uuid == "" || b.native.uuid == input {
				t.Fatal("a message whose copies Claude Code dropped did not go to it again")
			}
		})
	}
}

func TestNativeFirstLineEchoedBeforeItIsQueuedStaysWithClaudeCode(t *testing.T) {
	echoed := func(t *testing.T) *bridge {
		b := identityBridge()
		first := identityStable(b, "person", recordedInput)
		identityEcho(b, recordedInput)
		identityRefused(t, first, "repeat_pending")
		if b.turn != "" {
			t.Fatal("an echo with no other word keeps the turn")
		}
		return b
	}
	waits := func(t *testing.T, b *bridge) <-chan InboxAnswer {
		t.Helper()
		written := len(b.toClaude.pending)
		later := identityRepeat(b, recordedInput)
		identityPending(t, later)
		if len(b.toClaude.pending) != written {
			t.Fatal("Claude Code got a message again that it still has")
		}
		return later
	}
	t.Run("it runs after its later copy came", func(t *testing.T) {
		b := echoed(t)
		later := waits(t, b)
		identityStart(b, recordedInput)
		if b.turn == "" {
			t.Fatal("the bridge shows no turn while Claude Code runs the message")
		}
		identityOwnResult(b, recordedInput)
		identityAnswer(t, later, true)
		if b.turn != "" {
			t.Fatalf("turn %q runs on after the message's result", b.turn)
		}
	})
	t.Run("it ran before its later copy came", func(t *testing.T) {
		b := echoed(t)
		identityStart(b, recordedInput)
		identityOwnResult(b, recordedInput)
		identityRefused(t, identityRepeat(b, recordedInput), "repeat_pending")
	})
	t.Run("Claude Code drops it", func(t *testing.T) {
		b := echoed(t)
		later := waits(t, b)
		identityRow(b, recordedInput, "queued")
		identityRow(b, recordedInput, "cancelled")
		identityLine(b, recordedInput, zeroTurnInterrupt)
		identityAnswer(t, later, false)
		identityPending(t, identityRepeat(b, recordedInput))
		if b.native.uuid == "" || b.native.uuid == recordedInput {
			t.Fatal("a message that Claude Code dropped did not go to it again")
		}
	})
	t.Run("Claude Code queues it and drops it with no result", func(t *testing.T) {
		b := echoed(t)
		later := waits(t, b)
		identityRow(b, recordedInput, "queued")
		if b.turn != "" {
			t.Fatal("the bridge shows a turn for a message that Claude Code has not started")
		}
		identityRow(b, recordedInput, "cancelled")
		identityAnswer(t, later, false)
	})
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("a Stop finds it beside another turn, dropped=%t", dropped), func(t *testing.T) {
			b := identityBridge()
			first := identityStable(b, "person", recordedInput)
			b.fromClaude([]byte(`{"type":"system","subtype":"init"}`))
			stopped := identityStop(b)
			identityEcho(b, recordedInput)
			identityPending(t, first)
			if dropped {
				identityRow(b, recordedInput, "queued")
				identityCancelled(b)
				identityRefused(t, first, "withdrawn")
				identityStopped(t, stopped, "dispatch-person")
				identityRefused(t, identityRepeat(b, recordedInput), "withdrawn")
				return
			}
			b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","num_turns":1}`))
			identityRefused(t, first, "not_known")
			identityStopped(t, stopped)
			identityRefused(t, identityRepeat(b, recordedInput), "not_known")
		})
	}
	t.Run("it runs behind the next message's step", func(t *testing.T) {
		b := echoed(t)
		next := identityStable(b, "next", nextInput)
		later := waits(t, b)
		identityRow(b, nextInput, "queued")
		identityStart(b, recordedInput)
		identityOwnResult(b, recordedInput)
		identityAnswer(t, later, true)
		identityPending(t, next)
		identityStart(b, nextInput)
		identityOwnResult(b, nextInput)
		identityAnswer(t, next, true)
		if b.turn != "" || len(b.unsettled) != 0 {
			t.Fatalf("turn %q, open %+v after both ran", b.turn, b.unsettled)
		}
	})
}

func TestNativeLaterCopyHearsOfADropThatFollowedTheStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		runs func(b *bridge)
		code string
	}{
		{"it never ran", func(*bridge) {}, "withdrawn"},
		{"it started", func(b *bridge) { identityRow(b, recordedInput, "started") }, "not_known"},
		{"another turn took it", func(b *bridge) { identityAnotherTurn(b); identityTakenIntoIt(b, recordedInput) }, "not_known"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			first := identityStable(b, "person", recordedInput)
			identityRow(b, recordedInput, "queued")
			identityStop(b)
			identityLine(b, recordedInput, zeroTurnInterrupt)
			identityRefused(t, first, "not_known")
			tc.runs(b)
			identityRow(b, recordedInput, "cancelled")
			identityRefused(t, identityRepeat(b, recordedInput), tc.code)
		})
	}
}

func TestNativeOpenInputIsTakenAtItsLateCompletionOnceItWasEchoed(t *testing.T) {
	for _, echoed := range []bool{true, false} {
		for _, copied := range []bool{false, true} {
			t.Run(fmt.Sprintf("echoed=%t, a later copy waits=%t", echoed, copied), func(t *testing.T) {
				b := identityBridge()
				answer := identityStable(b, "person", recordedInput)
				identityRow(b, recordedInput, "queued")
				if echoed {
					identityEcho(b, recordedInput)
				}
				identityUnsaid(b)
				identityOpen(t, b, recordedInput, answer)
				if copied {
					later := identityRepeat(b, recordedInput)
					identityRefused(t, answer, "repeat_pending")
					answer = later
				}
				identityRow(b, recordedInput, "completed")
				if !echoed {
					identityOpen(t, b, recordedInput, answer)
					return
				}
				identityAnswer(t, answer, true)
				identityRefused(t, identityRepeat(b, recordedInput), "repeat_pending")
				if len(b.unsettled) != 0 {
					t.Fatalf("the completed input stays open: %+v", b.unsettled)
				}
			})
		}
	}
}

func TestALaterCopyFromAnotherConnectionRunsOnceThroughRun(t *testing.T) {
	t.Parallel()
	for _, broken := range []bool{true, false} {
		t.Run(map[bool]string{true: "the first link is broken", false: "the first request is open"}[broken], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, "-p", "--resume", sessionID)
			r.dialInbox().deliver("busy", "wait turn")
			r.sawInput("wait turn")
			first := r.dialInbox()
			first.negotiate("capabilities")
			first.stable("person", recordedInput, "say it once")
			r.logged("Envoy delivery person waits")
			if broken {
				_ = first.conn.Close()
			}
			later := r.dialInbox()
			later.negotiate("capabilities")
			later.writeLine(map[string]string{"id": "again", "message": "dispatch-person", "repeats": recordedInput, "content": "say it twice"})
			r.logged("Envoy delivery again takes the place of person")
			if !broken {
				first.deliveryAnswer("person", "a later copy of the message took its place", "repeat_pending")
			}
			r.release("turn")
			later.deliveryAnswer("again", "", "")
			later.deliver("next", "say next")
			later.deliveryAnswer("next", "", "")
			if !broken {
				first.noAnswer()
			}
			if recorded := r.recorded(); strings.Count(recorded, "say it once") != 1 || strings.Contains(recorded, "say it twice") {
				t.Fatalf("Claude Code did not get the message once:\n%s", recorded)
			}
		})
	}
}

func TestAStopNamesTheInputItWithdrewThroughRun(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.startWatchedPrompt(r.idleWatch(), toolStop)
	inbox := r.dialInbox()
	inbox.stable("person", recordedInput, "say must not run")
	r.logged("Envoy delivery person waits")
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	inbox.deliveryAnswer("person", "withdrawn by a stop of turn "+turn, "withdrawn")
	var got struct {
		Withdrawn []string `json:"withdrawn"`
		Inputs    []string `json:"withdrawnInputs"`
	}
	c.readLine(&got)
	if !slices.Equal(got.Withdrawn, []string{"dispatch-person"}) || !slices.Equal(got.Inputs, []string{recordedInput}) {
		t.Fatalf("Stop answer %+v, want the message and its first input", got)
	}
}

func TestNativeStopRequiresExactNotRunEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, state, result string
		started, foreign    bool
		withdrawn           []string
	}{
		{name: "cancelled before start", state: "cancelled", withdrawn: []string{"dispatch-person"}},
		{name: "discarded before start", state: "discarded", withdrawn: []string{"dispatch-person"}},
		{name: "refused before start", state: "refused", withdrawn: []string{"dispatch-person"}},
		{name: "completed is not cancellation", state: "completed"},
		{name: "cancelled after start", state: "cancelled", started: true},
		{name: "cancelled, but its own result ran turns", state: "cancelled", result: twoInputInterrupt},
		{name: "other input cancelled", state: "cancelled", foreign: true},
		{name: "generic interrupt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			input, answer := identityPerson(b)
			identityRow(b, input, "queued")
			if tc.started {
				identityStart(b, input)
			}
			stopped := identityStop(b)
			if tc.state != "" {
				named := input
				if tc.foreign {
					named = "other-input"
				}
				identityRow(b, named, tc.state)
			}
			identityLine(b, input, cmp.Or(tc.result, zeroTurnInterrupt))
			code := "not_known"
			if tc.withdrawn != nil {
				code = "withdrawn"
			}
			identityRefused(t, answer, code)
			identityStopped(t, stopped, tc.withdrawn...)
			identityEcho(b, input)
			identityPending(t, answer)
		})
	}
}

func TestNativeStopNamesAnInputCancelledBehindAnotherTurnsCleanResult(t *testing.T) {
	b := identityBridge()
	input, answer := identityPerson(b)
	identityRow(b, input, "queued")
	stopped := identityStop(b)
	b.fromClaude([]byte(e6Recorded[45]))
	identityPending(t, answer)
	identityPending(t, stopped)
	identityRow(b, input, "cancelled")
	identityRefused(t, answer, "withdrawn")
	identityStopped(t, stopped, "dispatch-person")
}

func TestNativeStopTimeoutKeepsRunOccupied(t *testing.T) {
	for _, positive := range []bool{true, false} {
		t.Run(map[bool]string{true: "own result", false: "late interrupt"}[positive], func(t *testing.T) {
			b := identityBridge()
			input, answer := identityPerson(b)
			turn := b.turn
			identityStart(b, input)
			stopped := identityStop(b)
			b.cfg.Clock.(*stopClock).raise(turnStopTimeout)
			b.expireStopIfReady()
			select {
			case got := <-stopped:
				if !got.OK || got.Outcome != "not_taken" || got.Withdrawn != nil {
					t.Fatalf("timed-out Stop %+v", got)
				}
			default:
				t.Fatal("Stop was not answered at its bound")
			}
			identityPending(t, answer)
			if b.turn != turn || b.native.uuid != input {
				t.Fatal("a timeout cleared a running Claude turn")
			}
			_, next := identitySend(b, "next")
			identityPending(t, next)
			if positive {
				identityOwnResult(b, input)
				identityAnswer(t, answer, true)
			} else {
				identityLine(b, input, zeroTurnInterrupt)
				identityRefused(t, answer, "not_known")
			}
			if b.native.uuid == input || len(b.toClaude.pending) != 3 {
				t.Fatal("the actual result did not release the next input")
			}
		})
	}
}

func identityInbox(t *testing.T, b *bridge) (*inboxClient, <-chan event) {
	t.Helper()
	client, server := net.Pipe()
	events, stop, served := make(chan event), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		serveInbox(server, events, stop, b.cfg.clock(), b.log)
	}()
	t.Cleanup(func() {
		_ = client.Close()
		close(stop)
		<-served
	})
	return &inboxClient{t: t, conn: client, answers: bufio.NewReader(client)}, events
}

func TestOpenMessagesDoNotStopTheMailOfTheirConnection(t *testing.T) {
	b := identityBridge()
	c, events := identityInbox(t, b)
	c.negotiate("capabilities")
	input := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	hear := func(n int) {
		t.Helper()
		select {
		case ev := <-events:
			b.deliver(*ev.delivery)
		case <-time.After(waitBound(t)):
			t.Fatalf("the bridge does not read line %d of the connection", n)
		}
	}
	send := func(n int, line map[string]string) {
		t.Helper()
		c.writeLine(line)
		hear(n)
	}
	for n := range 2*inboxPending + 1 {
		send(n, map[string]string{"id": fmt.Sprint("open-", n), "inputUuid": input(n), "content": "same text"})
		identityRow(b, input(n), "queued")
		identityEcho(b, input(n))
		identityUnsaid(b)
	}
	if len(b.unsettled) != 2*inboxPending+1 {
		t.Fatalf("%d messages are open, want %d", len(b.unsettled), 2*inboxPending+1)
	}
	for n := range inboxPending + 1 {
		send(n, map[string]string{"id": fmt.Sprint("again-", n), "repeats": input(n), "content": "same text"})
		c.deliveryAnswer(fmt.Sprint("open-", n), "a later copy of the message took its place", "repeat_pending")
	}
	identityRow(b, input(0), "completed")
	c.deliveryAnswer("again-0", "", "")
	identityEcho(b, input(2*inboxPending))
	c.deliveryAnswer(fmt.Sprint("open-", 2*inboxPending), "", "")
	c.noAnswer()
}

func TestWaitingMessagesKeepTheirPlacesAtTheirConnection(t *testing.T) {
	b := identityBridge()
	c, events := identityInbox(t, b)
	c.negotiate("capabilities")
	for n := range inboxPending {
		c.writeLine(map[string]string{"id": fmt.Sprint("waits-", n), "content": "same text"})
		b.deliver(*(<-events).delivery)
	}
	c.writeLine(map[string]string{"id": "beyond", "content": "same text"})
	select {
	case ev := <-events:
		t.Fatalf("the bridge read %s beside %d messages that wait for it", ev.delivery.id, inboxPending)
	case <-time.After(50 * time.Millisecond):
	}
	identityStart(b, b.native.uuid)
	identityEcho(b, b.native.uuid)
	c.deliveryAnswer("waits-0", "", "")
	if ev := <-events; ev.delivery.id != "beyond" {
		t.Fatalf("the bridge read %s, want the line behind the full connection", ev.delivery.id)
	}
}

func TestInboxLineNamesTheInputItRepeats(t *testing.T) {
	c, events := identityInbox(t, identityBridge())
	c.writeLine(map[string]string{"id": "repeat", "message": "dispatch-person", "repeats": recordedInput, "content": "same text"})
	select {
	case ev := <-events:
		if ev.delivery.message != "dispatch-person" || ev.delivery.repeats != recordedInput || ev.delivery.uuid != "" {
			t.Fatalf("delivery %+v, want one of dispatch-person that repeats %s and has no input of its own", *ev.delivery, recordedInput)
		}
	case <-time.After(waitBound(t)):
		t.Fatal("the inbox handed on no delivery")
	}
}

func TestBridgeRepeatEchoDoesNotBlockNextDelivery(t *testing.T) {
	t.Run("same process", func(t *testing.T) {
		b := identityBridge()
		first := identityStable(b, "first", recordedInput)
		repeat := identityStable(b, "repeat", recordedInput)
		identityRefused(t, repeat, "repeat_pending")
		next := identityStable(b, "next", nextInput)
		identityEcho(b, recordedInput)
		identityRefused(t, first, "repeat_pending")
		if b.native.uuid != nextInput {
			t.Fatal("a replay-only step blocked the next distinct input")
		}
		identityStart(b, nextInput)
		identityOwnResult(b, nextInput)
		identityAnswer(t, next, true)
		identityPending(t, first)
		identityPending(t, repeat)
		if len(b.toClaude.pending) != 2 || b.turn != "" {
			t.Fatal("a repeat wrote another input or kept the turn")
		}
	})
	t.Run("ordered single inbox connection", func(t *testing.T) {
		b := identityBridge()
		c, events := identityInbox(t, b)
		for _, line := range [][2]string{{"first", recordedInput}, {"repeat", recordedInput}, {"next", nextInput}} {
			c.stable(line[0], line[1], "same text")
			select {
			case ev := <-events:
				b.deliver(*ev.delivery)
			case <-time.After(waitBound(t)):
				t.Fatalf("the inbox handed on no delivery %s", line[0])
			}
		}
		identityEcho(b, recordedInput)
		c.deliveryAnswer("first", "Claude Code only echoed input "+recordedInput, "repeat_pending")
		c.deliveryAnswer("repeat", "the bridge already has input "+recordedInput, "repeat_pending")
		identityStart(b, nextInput)
		identityEcho(b, nextInput)
		c.deliveryAnswer("next", "", "")
		identityOwnResult(b, nextInput)
		if len(b.toClaude.pending) != 2 || b.turn != "" {
			t.Fatal("the next delivery did not complete behind the repeat")
		}
	})
}

func TestNativeStableInputUUIDKeepsRealRunOccupied(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "first", recordedInput)
	identityStart(b, recordedInput)
	turn := b.turn
	identityRefused(t, identityStable(b, "repeat", recordedInput), "repeat_pending")
	next := identityStable(b, "next", nextInput)
	identityEcho(b, recordedInput)
	identityAnswer(t, first, true)
	if b.turn != turn || b.native.uuid != recordedInput || len(b.toClaude.pending) != 1 {
		t.Fatal("a replay echo cleared an actual running turn")
	}
	identityOwnResult(b, recordedInput)
	identityPending(t, next)
	if b.native.uuid != nextInput || len(b.toClaude.pending) != 2 {
		t.Fatal("the actual result did not release the next distinct input")
	}
	identityRefused(t, identityStable(b, "ended-repeat", recordedInput), "repeat_pending")
	if len(b.toClaude.pending) != 2 {
		t.Fatal("an ended UUID was issued again")
	}
}

func TestNativeReplayOnlyEchoLeavesAnotherRunningTurn(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "first", recordedInput)
	turn := b.turn
	b.fromClaude([]byte(e6Recorded[43]))
	next := identityStable(b, "next", nextInput)
	identityEcho(b, recordedInput)
	identityRefused(t, first, "repeat_pending")
	if b.turn != turn || len(b.toClaude.pending) != 1 {
		t.Fatal("a replay-only echo ended the turn Claude Code runs")
	}
	b.fromClaude([]byte(e6Recorded[45]))
	if b.native.uuid != nextInput || len(b.toClaude.pending) != 2 {
		t.Fatal("the running turn's result did not release the next input")
	}
	identityPending(t, next)
}

func TestNativeStableInputWithdrawnUnsentCanBeSentLater(t *testing.T) {
	b := identityBridge()
	b.prompt(shimwire.Prompt{ID: "task", Message: "task"})
	prompt := b.native.uuid
	identityStart(b, prompt)
	unsent := identityStable(b, "person", recordedInput)
	identityRefused(t, identityStable(b, "repeat", recordedInput), "repeat_pending")
	stopped := identityStop(b)
	identityLine(b, prompt, zeroTurnInterrupt)
	identityRefused(t, unsent, "withdrawn")
	identityStopped(t, stopped, "dispatch-person")
	later := identityStable(b, "later", recordedInput)
	identityPending(t, later)
	if b.native.uuid != recordedInput {
		t.Fatal("an input Claude Code never got was held as a repeat")
	}
}

func identityCardLeftOpen(t *testing.T, b *bridge) <-chan InboxAnswer {
	t.Helper()
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: "card", uuid: recordedInput, content: "a card", answer: answer, correlated: true})
	identityRow(b, recordedInput, "queued")
	identityStop(b)
	identityLine(b, recordedInput, zeroTurnInterrupt)
	identityOpen(t, b, recordedInput, answer)
	return answer
}

func TestNativeEchoOfAnInputThatHasNotStartedConfirmsNothing(t *testing.T) {
	t.Run("its step has ended", func(t *testing.T) {
		b := identityBridge()
		answer := identityCardLeftOpen(t, b)
		identityEcho(b, recordedInput)
		identityPending(t, answer)
		identityRow(b, recordedInput, "cancelled")
		identityAnswer(t, answer, false)
		identityPending(t, identityRepeat(b, recordedInput))
		if b.native.uuid == "" {
			t.Fatal("no later copy of a dropped card goes to Claude Code")
		}
	})
	t.Run("it names no input, and is not queued yet", func(t *testing.T) {
		b, answer := identityBridge(), make(chan InboxAnswer, 2)
		b.deliver(delivery{id: "notice", content: "a notice", answer: answer, correlated: true})
		identityEcho(b, b.native.uuid)
		identityPending(t, answer)
		identityCancelled(b)
		identityAnswer(t, answer, false)
	})
}

func TestNativeEchoAfterADropLeavesTheInputDropped(t *testing.T) {
	b := identityBridge()
	first := identityStable(b, "person", recordedInput)
	identityRow(b, recordedInput, "queued")
	identityCancelled(b)
	identityAnswer(t, first, false)
	identityEcho(b, recordedInput)
	identityPending(t, identityRepeat(b, recordedInput))
	if b.native.uuid == "" {
		t.Fatal("no later copy of a dropped message goes to Claude Code")
	}
}

func TestNativeEchoAfterTheStepCountsOnceTheInputRan(t *testing.T) {
	echo := func(b *bridge) { identityEcho(b, recordedInput) }
	row := func(state string) func(*bridge) { return func(b *bridge) { identityRow(b, recordedInput, state) } }
	itsResult := func(b *bridge) { identityTakenIntoIt(b, recordedInput) }
	for _, order := range []struct {
		name  string
		steps []func(b *bridge)
	}{
		{"started, then the echo", []func(*bridge){row("started"), echo}},
		{"the echo, then completed", []func(*bridge){echo, row("completed")}},
		{"completed, then the echo", []func(*bridge){row("completed"), echo}},
		{"the echo, then its own turn", []func(*bridge){echo, func(b *bridge) { identityStart(b, recordedInput) }, func(b *bridge) { identityOwnResult(b, recordedInput) }}},
		{"another turn took it", []func(*bridge){identityAnotherTurn, echo, itsResult}},
		{"another turn took it, then the echo", []func(*bridge){identityAnotherTurn, itsResult, echo}},
		{"another turn took it, a late cancel, then the echo", []func(*bridge){identityAnotherTurn, itsResult, row("cancelled"), echo}},
	} {
		t.Run(order.name, func(t *testing.T) {
			b := identityBridge()
			answer := identityCardLeftOpen(t, b)
			for _, step := range order.steps {
				identityPending(t, answer)
				step(b)
			}
			identityAnswer(t, answer, true)
			identityRefused(t, identityRepeat(b, recordedInput), codeRepeatPending)
		})
	}
	t.Run("completed in its step, then the echo", func(t *testing.T) {
		b := identityBridge()
		answer := identityStable(b, "person", recordedInput)
		identityRow(b, recordedInput, "queued")
		identityRow(b, recordedInput, "completed")
		identityLine(b, recordedInput, `{"type":"result","subtype":"success","num_turns":0,"user_message_uuids":["`+recordedInput+`"]}`)
		identityPending(t, answer)
		identityEcho(b, recordedInput)
		identityAnswer(t, answer, true)
	})
}
