package claudebridge

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// recordedInput is the input UUID of the recorded lines below (stop-310/stdout.jsonl), which
// identityLine replaces with the UUID the bridge wrote.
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
	answer := make(chan InboxAnswer, 2)
	b.deliver(delivery{id: id, content: "same text", answer: answer})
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

// identityReports points b's turn reports at a stub daemon and returns what it receives.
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

// identityFrames is every frame b wrote for the shim.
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

// The two results are stop-310/stdout.jsonl:14 and :392, cut to the fields the bridge reads.
func TestNativeNamingResultsDistinguishPromptCheck(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		taken        bool
	}{
		{"stopped before prompt check", `{"type":"result","is_error":true,"subtype":"error_during_execution","terminal_reason":"aborted_streaming","num_turns":0,"errors":["prompt_check: the turn was stopped before its prompt was checked"],"user_message_uuid":"` + recordedInput + `","user_message_uuids":["` + recordedInput + `"]}`, false},
		{"taken without echo before cancellation", `{"type":"result","is_error":true,"subtype":"error_during_execution","terminal_reason":"aborted_streaming","num_turns":2,"errors":["[ede_diagnostic] result_type=user last_content_type=n/a stop_reason=null"],"user_message_uuid":"` + recordedInput + `","user_message_uuids":["` + recordedInput + `"]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			uuid, answer := identitySend(b, "input")
			identityStart(b, uuid)
			identityLine(b, uuid, tc.result)
			identityAnswer(t, answer, tc.taken)
			identityRow(b, uuid, "cancelled")
			identityPending(t, answer)
			if b.turn != "" {
				t.Fatal("the input's own result did not end its turn")
			}
		})
	}
}

// A kept fold's echo precedes its final lifecycle row, but its consuming result follows it.
func TestNativeFinalLifecycleSettlesOnlyItsDroppedInput(t *testing.T) {
	for _, kept := range []bool{false, true} {
		t.Run(map[bool]string{false: "hook dropped", true: "kept fold control"}[kept], func(t *testing.T) {
			b := identityBridge()
			uuid, answer := identitySend(b, "fold")
			identityRow(b, uuid, "queued")
			identityRow(b, "unrelated", "completed")
			identityPending(t, answer)
			if kept {
				identityEcho(b, uuid)
				identityAnswer(t, answer, true)
			}
			_, next := identitySend(b, "next")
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
				identityAnswer(t, answer, false)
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
	b := identityBridge()
	uuid, answer := identitySend(b, "stopped")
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
	identityAnswer(t, answer, false)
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
	input := b.input.uuid
	identityRow(b, input, "queued")
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	if b.promptRun != "task" || b.turn == "" || b.input.initialized {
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
	uuid, answer := identitySend(b, "unknown-end")
	identityStart(b, uuid)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["throw without input attribution"]}`))
	identityAnswer(t, answer, false)
	if b.turn != "" {
		t.Fatal("an unattributed result after the input started must end its turn")
	}
}

func TestNativeBackgroundResultBeforeQueuedLifecycle(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "waiting")
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	identityPending(t, answer)
	if b.turn == "" || b.input.initialized {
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
					input, answer := identitySend(b, "first")
					identityStart(b, input)
					var next <-chan InboxAnswer
					if queued {
						_, next = identitySend(b, "next")
					}
					identityLine(b, input, `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming",`+tc.fields+`}`)
					identityAnswer(t, answer, tc.taken)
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

// A result of another turn is held while the input has not ended: before the input starts, after
// it starts, or before it starts with the start coming after it. The input's own final row ends
// the step there with errNotTaken and writes the next Send, whatever its final state.
func TestNativeOwnFinalRowEndsStepWithHeldResult(t *testing.T) {
	for _, order := range []string{"never_started", "started_after_held", "held_after_started"} {
		for _, state := range finalStates {
			t.Run(order+"/"+state, func(t *testing.T) {
				b := identityBridge()
				input, answer := identitySend(b, "first")
				_, next := identitySend(b, "next")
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
				identityAnswer(t, answer, false)
				identityPending(t, next)
				if len(b.toClaude.pending) != 2 || b.turn == "" {
					t.Fatal("the input's own final row did not write the next Send")
				}
			})
		}
	}
}

// An echoed input's consuming result follows its final row, so the final row must not release
// the next Send even when another turn's result is already held.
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

// A turn of Claude Code's own that started after the held result, and took the input in, is still
// running when the input's own final row ends the step: it goes on as a turn, and its result is
// reported rather than ignored.
func TestNativeTurnRunningAtOwnFinalRowGoesOn(t *testing.T) {
	b := identityBridge()
	reports := identityReports(t, b)
	input, answer := identitySend(b, "first")
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	if report := identityReport(t, reports); !report.Unprompted || report.Sequence != 1 {
		t.Fatalf("held result report: %+v", report)
	}
	b.fromClaude([]byte(`{"type":"system","subtype":"init","session_id":"s"}`))
	identityRow(b, input, "started")
	identityRow(b, input, "completed")
	identityAnswer(t, answer, false)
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

// A background provider failure is shown once and reported once, unprompted; ending the step
// with it at the input's final row repeats neither.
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

// The daemon's prompt whose step ends at its own final row, with no echo, on another turn's
// failure ran no turn: it is refused busy, so the daemon sends it again, and the failure is judged
// once, by its unprompted report.
func TestNativePromptEndedAtItsFinalRowIsRefusedBusy(t *testing.T) {
	for _, started := range []bool{false, true} {
		for _, state := range finalStates {
			t.Run(map[bool]string{false: "never_started", true: "started"}[started]+"/"+state, func(t *testing.T) {
				b := identityBridge()
				reports := identityReports(t, b)
				b.prompt(shimwire.Prompt{ID: "task", Message: "task"})
				input := b.input.uuid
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

// A result of another turn an interrupt ended is classified at capture: with a Stop pending it
// shows once as aborted and is never relabelled error after Stop expiry; with no Stop pending it
// keeps its error display.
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
				b.dropStop("not_taken", nil)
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
			input, answer := identitySend(b, "input")
			identityStart(b, input)
			identityLine(b, input, `{"type":"result","subtype":"success",`+tc.fields+`}`)
			identityAnswer(t, answer, tc.taken)
			if b.turn != "" {
				t.Fatal("an unexpected identity field prevented step completion")
			}
		})
	}
}

func TestNativeLateRowsAndStopDoNotAffectNextTurn(t *testing.T) {
	b := identityBridge()
	first, a := identitySend(b, "first")
	turn := b.turn
	identityEcho(b, first)
	identityAnswer(t, a, true)
	identityOwnResult(b, first)
	if b.turn != "" {
		t.Fatal("first turn did not end")
	}
	second, answer := identitySend(b, "second")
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
	identityAnswer(t, answer, false)
}

func TestNativeTakeAndStopWithdrawalAreExclusive(t *testing.T) {
	for _, positive := range []bool{false, true} {
		name := "zero_turn_withdrawn"
		turns := "0"
		if positive {
			name, turns = "singleton_positive_taken", "2"
		}
		t.Run(name, func(t *testing.T) {
			b := identityBridge()
			answer := make(chan InboxAnswer, 2)
			// A line of the current plugin (take_receipts): a stop withdraws it at once, where an
			// unmarked line waits for its withdrawal's record (recordsFirst).
			b.deliver(delivery{id: "person", message: "dispatch-person", content: "same text", receipts: true, answer: answer})
			input := b.input.uuid
			identityStart(b, input)
			stopped := make(chan InboxAnswer, 1)
			b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: stopped}, false)
			b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","num_turns":` + turns + `,"user_message_uuids":["` + input + `"]}`))
			select {
			case got := <-answer:
				if got.OK != positive || !positive && got.Code != "withdrawn" {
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
				if positive && len(*got.Withdrawn) != 0 || !positive && (len(*got.Withdrawn) != 1 || (*got.Withdrawn)[0] != "dispatch-person") {
					t.Fatalf("taken=%t but withdrawn=%v", positive, got.Withdrawn)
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

// Through Run, on Config.Clock: a result of another turn ends no step, the Stop is answered
// not_taken at its line's bound, the Send stays pending past 5 minutes, and its own echo takes it.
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
			clock.raise(stopBound - time.Nanosecond)
			stopped.noAnswer()
			delivery.noAnswer()
			clock.raise(stopBound)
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

// Through Run, on Config.Clock that never moves: a background result before the Send starts, then
// the Send's own start and final row with no result of its own. The final row ends the step and
// writes the next Send; the Send itself has no evidence of its own, so it stays undecided and is
// not answered before its bound (evidence.go). A Stop pending meanwhile is answered there, not at
// its bound.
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
					// The Send is written before the stop, so its step, not its handover's record, is
					// what the stop meets.
					r.sawInput("background-first")
					stopped = r.requestStop("stop", turn)
					r.waitInterrupts(1)
				}
				r.release("background")
				r.logged("another turn's result subtype=success")
				d.noAnswer()
				r.release("own")
				if stop {
					stopped.stopAnswer("stop", "stopped")
				}
				r.sawInput("say next")
				// The waiting Send stays undecided, unanswered, and the inbox writes each answer in the
				// order of its lines, so the next Send's take is read from the log: its answer is
				// written behind the waiting one's.
				r.takenByEchoOrRow("next")
				d.noAnswer()
			})
		}
	}
}

// Through Run: the daemon's prompt waits behind a background provider failure (one unprompted
// refused report). When its own final row comes with no turn of its own, it is refused busy and
// gets no prompt_result; when it runs its own clean turn, it gets a clean completed result.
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

// Through Run: the daemon's prompt ends its own step (clean, or failed by the provider), a queued
// person's Send continues the same turn, and another turn's result comes before the Send's own
// final row. The prompt is never refused busy: the turn's end answers it and reports the turn
// from the prompt's own result, while the other turn's result stays reported once as unprompted.
// The prompt's own result ended first, so the turn's report is numbered before the other turn's
// (sequence 1, then 2), and the prompt_result names that number. A Stop that ends the turn on a
// held interrupted result keeps the turn aborted, with no error.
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
			r.queued("next")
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
			// The Send's own final row, with no echo and no result naming it, is no evidence of a
			// take or of none (evidence.go): a final row after a result naming another input leaves
			// it undecided at once, refused as a held line, and after one naming no input it is not
			// answered before its bound. Under the Stop, its cancelled row after the Stop's cancel
			// is positive evidence that its frame never ran (frameLifecycle), so the Stop withdraws it.
			switch {
			case tc.stop:
				stop.stopAnswer("stop", "stopped", "dispatch-next")
				d.deliveryAnswer("next", "withdrawn by a stop of turn "+turn, "withdrawn")
			case tc.foreign == "failure":
				d.deliveryAnswer("next", errHeldLine.Error(), "")
			default:
				d.noAnswer()
			}
			expectNoExtraReport(t, r)
			r.quiet()
		})
	}
}

// Through Run: a turn whose last step ends on another turn's result is answered and reported from
// its newest own result, not its first. The daemon's prompt runs clean, a queued Send fails on the
// provider, and a second queued Send's step ends on another turn's clean result: the prompt's
// result and the turn's report carry the Send's 529. A turn no prompt started (a person's Send
// runs clean, then a queued Send's step ends on another turn's 529) still reports its own clean
// outcome once. Each turn's report is numbered before the other turn's, whose result came after
// the turn's newest own result.
func TestNativeTurnIsAnsweredByItsLastOwnResultThroughRun(t *testing.T) {
	t.Parallel()
	t.Run("prompt_own_clean_send_own_529_foreign_clean", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", "wait p-own")
		r.expect("agent_start", nil)
		d := r.dialInbox()
		d.person("s1", "dispatch-s1", "api-error-529 s1 fails")
		r.queued("s1")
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
		// Its own final row after a result naming no input is no evidence: undecided, and not
		// answered before its bound (evidence.go).
		d.noAnswer()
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
		// Its own final row after a result naming another input leaves it undecided at once: a
		// held line, refused (evidence.go).
		d.deliveryAnswer("next", errHeldLine.Error(), "")
		expectNoExtraReport(t, r)
		r.quiet()
	})
}

// Through Run: a turn's report is numbered by its newest own result. The prompt runs clean and
// another turn's clean result reaches the queued Send's step, which reserves sequence 1 for the
// prompt's turn and reports the other turn at 2; the Send's own result then ends after it, so the
// reservation goes unused and the turn reports at 3, and the next turn at 4. A turn Claude Code
// exits in reports nothing after the other turn's report.
func TestNativeTurnReportIsNumberedByItsNewestOwnResultThroughRun(t *testing.T) {
	t.Parallel()
	t.Run("a_newer_own_result_leaves_the_reservation_unused", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", "wait p-own")
		r.expect("agent_start", nil)
		d := r.dialInbox()
		d.person("next", "dispatch-next", "background-first success runs completed")
		r.queued("next")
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
		r.queued("next")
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

// Through Run: a Stop pending when an interrupted background result arrives displays aborted once
// at capture; the Send's own final row finishes the deferred step without a second aborted or error
// frame, reports no second turn, and withdraws the queued person delivery. The waiting Send's
// cancelled row after the Stop's cancel is positive evidence that its frame never ran
// (frameLifecycle), so the Stop withdraws it too.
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
	// The Send is written before the stop, so its step, not its handover's record, is what the stop
	// meets.
	r.sawInput("background-first")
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
	// On a mismatch the bridge's log gives the order of the stop's records and of the waiting Send's
	// cancelled row, and Claude Code's reads give when it read the stop's cancel.
	var got stopWireAnswer
	stop.readLine(&got)
	if got.ID != "stop" || !got.OK || got.Error != "" || got.Code != "" || got.Outcome != "stopped" || !slices.Equal(got.Withdrawn, []string{"dispatch-waiting", "dispatch-next"}) {
		t.Fatalf("stop answer %+v, want stopped withdrawing [dispatch-waiting dispatch-next]; Claude Code read:\n%s\nthe bridge logged:\n%s", got, claudeRead(r.recorded()), r.log)
	}
	d.deliveryAnswer("waiting", "withdrawn by a stop of turn "+turn, "withdrawn")
	d.deliveryAnswer("next", "withdrawn by a stop of turn "+turn, "withdrawn")
	expectNoExtraReport(t, r)
	r.quiet()
}

// A person's Stop the bridge presses before it has read Claude Code's queued row of the session's
// first frame, so before this Claude Code has shown any lifecycle state, still cancels that frame:
// its version writes those states (writesLifecycle), so a frame it holds no state of yet may be
// queued. The cancel goes before the interrupt, Claude Code drops the frame unrun, and the stop
// withdraws it with the Send still in the bridge's queue and answers stopped within 2 s, waiting
// on no read of the transcript. A stop that cancels only frames Claude Code has reported queued
// writes no cancel here, so its interrupt leaves the frame queued to run after the stopped turn,
// and its answer names only the queued Send.
func TestNativeStopBeforeTheFirstFramesQueuedRowCancelsIt(t *testing.T) {
	clock := &stopClock{}
	r := newReportingRigOn(t, clock, "-p", "--resume", sessionID)
	watch := r.idleWatch()
	d := r.dialInbox()
	d.person("waiting", "dispatch-waiting", "background-first aborted queued cancelled stop late")
	turn := watch.turnState("watch", true)
	r.expect("agent_start", nil)
	d.person("next", "dispatch-next", "say next")
	r.logged("Envoy delivery next waits")
	r.sawInput("background-first")
	pressed := time.Now()
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("background")
	expectAbortedFrame(t, r.rig)
	if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
		t.Fatalf("background report: %+v", report)
	}
	r.release("own")
	r.expect("agent_end", nil)
	var got stopWireAnswer
	stop.readLine(&got)
	answered := time.Since(pressed)
	if got.ID != "stop" || !got.OK || got.Error != "" || got.Code != "" || got.Outcome != "stopped" || !slices.Equal(got.Withdrawn, []string{"dispatch-waiting", "dispatch-next"}) {
		t.Fatalf("stop answer %+v, want stopped withdrawing [dispatch-waiting dispatch-next]; Claude Code read:\n%s\nthe bridge logged:\n%s", got, claudeRead(r.recorded()), r.log)
	}
	if answered > 2*time.Second {
		t.Fatalf("the stop answered %v after it was pressed, past 2s; the bridge logged:\n%s", answered, r.log)
	}
	read := r.recorded()
	if cancel, interrupt := strings.Index(read, "cancel_async_message"), strings.Index(read, `"subtype":"interrupt"`); cancel < 0 || cancel > interrupt {
		t.Fatalf("Claude Code read no cancel of the frame before the stop's interrupt:\n%s", claudeRead(read))
	}
	d.deliveryAnswer("waiting", "withdrawn by a stop of turn "+turn, "withdrawn")
	d.deliveryAnswer("next", "withdrawn by a stop of turn "+turn, "withdrawn")
	expectNoExtraReport(t, r)
	r.quiet()
}

// Through Run: an interrupted foreign result captured while Stop is pending is displayed once as
// aborted across own-result (Stop pending or expired) and exit paths, never lost or relabelled
// error. No-Stop keeps error display; clean background and own 529 provider failure stay controls.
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
		// The Send is written before the stop, so its step, not its handover's record, is what the
		// stop meets.
		r.sawInput("background-first")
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
		// The Send is written before the stop, so its step, not its handover's record, is what the
		// stop meets.
		r.sawInput("background-first")
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		clock.raise(stopBound)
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
		// The Send is written before the stop, so its step, not its handover's record, is what the
		// stop meets.
		r.sawInput("background-first")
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
		// The Send is written before the stop, so its step, not its handover's record, is what the
		// stop meets.
		r.sawInput("background-first")
		stop := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("background")
		expectAbortedFrame(t, r.rig)
		if report := r.reported(); !report.Unprompted || report.Outcome != claim.TurnClean || report.Sequence != 1 {
			t.Fatalf("background report: %+v", report)
		}
		clock.raise(stopBound)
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

// Through Run: daemon-prompt counterparts of captured background interruption under Stop (pending
// or expired). The displayed background abort never becomes a false prompt_result for an unrun
// prompt; a prompt that runs cleanly gets its own clean prompt_result.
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
				clock.raise(stopBound)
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
