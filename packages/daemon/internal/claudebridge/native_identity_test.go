package claudebridge

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const recordedInput = "0547e889-7355-4a40-ac5b-51e618223ee9"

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
	if uuid != "" {
		recorded = strings.ReplaceAll(recorded, recordedInput, uuid)
	}
	b.fromClaude([]byte(recorded))
}

func identityStart(b *bridge, uuid string) {
	identityLine(b, uuid, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"queued"}`)
	identityLine(b, uuid, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"started"}`)
	identityLine(b, uuid, `{"type":"system","subtype":"init","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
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

func TestNativeInputsHaveDistinctIdentities(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "first")
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(uuid) {
		t.Errorf("native input UUID = %q, want a version 4 UUID", uuid)
	}
	b.fromClaude([]byte(`{"type":"user","isReplay":true,"uuid":"different-input","message":{"content":[{"type":"text","text":"same text"}]}}`))
	identityPending(t, answer)
	identityLine(b, uuid, `{"type":"user","isReplay":true,"uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","message":{"content":[{"type":"text","text":"different text after hooks"}]}}`)
	identityAnswer(t, answer, true)
	identityLine(b, uuid, `{"type":"result","subtype":"success","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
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
		{"stopped before prompt check", `{"type":"result","is_error":true,"subtype":"error_during_execution","terminal_reason":"aborted_streaming","num_turns":0,"errors":["prompt_check: the turn was stopped before its prompt was checked"],"user_message_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`, false},
		{"taken without echo before cancellation", `{"type":"result","is_error":true,"subtype":"error_during_execution","terminal_reason":"aborted_streaming","num_turns":2,"errors":["[ede_diagnostic] result_type=user last_content_type=n/a stop_reason=null"],"user_message_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityBridge()
			uuid, answer := identitySend(b, "input")
			identityStart(b, uuid)
			identityLine(b, uuid, tc.result)
			identityAnswer(t, answer, tc.taken)
			identityLine(b, uuid, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"cancelled"}`)
			identityPending(t, answer)
			if b.turn != "" {
				t.Fatal("the input's own result did not end its turn")
			}
		})
	}
}

// fold-withheld-310 and fold-withheld-311 have the same order: kept echo at :21,
// started at :22, completed at :24, result at :25; dropped started/completed at :47-48.
func TestNativeFinalLifecycleSettlesOnlyItsDroppedInput(t *testing.T) {
	for _, kept := range []bool{false, true} {
		t.Run(map[bool]string{false: "hook dropped", true: "kept fold control"}[kept], func(t *testing.T) {
			b := identityBridge()
			uuid, answer := identitySend(b, "fold")
			identityLine(b, uuid, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"queued"}`)
			b.fromClaude([]byte(`{"type":"command_lifecycle","command_uuid":"unrelated","state":"completed"}`))
			identityPending(t, answer)
			if kept {
				identityLine(b, uuid, `{"type":"user","isReplay":true,"uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","message":{"content":[{"type":"text","text":"same text"}]}}`)
				identityAnswer(t, answer, true)
			}
			_, next := identitySend(b, "next")
			identityLine(b, uuid, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"started"}`)
			identityLine(b, uuid, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"completed"}`)
			identityPending(t, answer)
			identityPending(t, next)
			if b.turn == "" || len(b.toClaude.pending) != 1 {
				t.Fatal("a fold's lifecycle ended its consuming turn or released the next Send before the result")
			}
			result := `{"type":"result","subtype":"success","num_turns":2,"user_message_uuids":["earlier-input"]}`
			if kept {
				result = `{"type":"result","subtype":"success","num_turns":2,"user_message_uuids":["earlier-input","0547e889-7355-4a40-ac5b-51e618223ee9"]}`
			}
			identityLine(b, uuid, result)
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
	identityLine(b, uuid, `{"type":"user","isReplay":true,"uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","message":{"content":[{"type":"text","text":"same text"}]}}`)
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
	identityLine(b, uuid, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"queued"}`)
	stopped := make(chan InboxAnswer, 1)
	b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: stopped}, false)
	identityLine(b, uuid, e6Recorded[43])
	identityLine(b, uuid, e6Recorded[45])
	identityPending(t, answer)
	identityPending(t, stopped)
	if b.pendingStop == nil {
		t.Fatal("background result settled the input's Stop")
	}
	identityStart(b, uuid)
	identityLine(b, uuid, `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"terminal_reason":"aborted_streaming","errors":["prompt_check: the turn was stopped before its prompt was checked"],"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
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
	var in struct {
		UUID string `json:"uuid"`
	}
	_ = json.Unmarshal(b.toClaude.pending[0].data, &in)
	identityLine(b, in.UUID, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"queued"}`)
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	if b.promptRun != "task" || b.turn == "" || b.native.initialized {
		t.Fatal("background turn ended or initialized the daemon's pending prompt")
	}
	b.commandLifecycle("plugin-command", "started")
	identityLine(b, in.UUID, `{"type":"system","subtype":"init","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
	identityLine(b, in.UUID, `{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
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
	if b.turn == "" || b.native.initialized {
		t.Fatal("a background turn initialized or ended an input native has not started")
	}
	identityStart(b, uuid)
	identityLine(b, uuid, `{"type":"user","isReplay":true,"uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","message":{"content":[{"type":"text","text":"same text"}]}}`)
	identityAnswer(t, answer, true)
}

func TestNativeInboxDeliveryIsWrittenWithANativeUUID(t *testing.T) {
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
		{"plural alone", `"num_turns":2,"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]`, true},
		{"zero turn plural alone", `"num_turns":0,"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]`, false},
		{"singular only", `"num_turns":2,"user_message_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9"`, false},
		{"plural and singular name only this input", `"num_turns":2,"user_message_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]`, true},
		{"own input listed first", `"num_turns":2,"user_message_uuid":"other-input","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9","other-input"]`, false},
		{"own input listed second", `"num_turns":2,"user_message_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","user_message_uuids":["other-input","0547e889-7355-4a40-ac5b-51e618223ee9"]`, false},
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
					if input != "" {
						identityStart(b, input)
					}
					var next <-chan InboxAnswer
					if queued {
						_, next = identitySend(b, "next")
					}
					line := `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming",` + tc.fields + `}`
					identityLine(b, input, line)
					identityAnswer(t, answer, tc.taken && input != "")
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

func TestNativeFinalStateCompletesUnstartedDeferredResult(t *testing.T) {
	for _, state := range []string{"completed", "cancelled", "discarded", "refused"} {
		t.Run(state, func(t *testing.T) {
			b := identityBridge()
			input, answer := identitySend(b, "unstarted")
			_, next := identitySend(b, "next")
			b.fromClaude([]byte(e6Recorded[45]))
			baseline := input == ""
			if baseline {
				identityAnswer(t, answer, false)
			} else {
				identityPending(t, answer)
			}
			identityLine(b, input, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"`+state+`"}`)
			if !baseline {
				identityAnswer(t, answer, false)
			}
			identityPending(t, next)
			if len(b.toClaude.pending) != 2 {
				t.Fatal("final state did not release the next Send using the deferred result")
			}
		})
	}
}

func TestNativeDeferredFailureReachesPaneOnce(t *testing.T) {
	b := identityBridge()
	var logText strings.Builder
	b.log = log.New(&logText, "", 0)
	input, answer := identitySend(b, "waiting")
	b.fromClaude([]byte(`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","api_error_status":529,"errors":["background-provider-failure"],"user_message_uuids":["background-input"]}`))
	baseline := input == ""
	if baseline {
		identityAnswer(t, answer, false)
	} else {
		identityPending(t, answer)
	}
	fields := []string{"success", "background-provider-failure"}
	if !baseline {
		fields = append(fields, "background-input")
	}
	for _, field := range fields {
		if !strings.Contains(logText.String(), field) {
			t.Fatalf("ignored result log lost %q: %s", field, logText.String())
		}
	}
	shown := func() int {
		count := 0
		for _, line := range b.toShim.pending {
			if strings.Contains(string(line.data), "background-provider-failure") {
				count++
			}
		}
		return count
	}
	if shown() != 1 || b.refusal != "" {
		t.Fatal("background failure was hidden or attributed to the waiting input")
	}
	identityLine(b, input, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"cancelled"}`)
	if !baseline {
		identityAnswer(t, answer, false)
	}
	if shown() != 1 {
		t.Fatal("finishing the deferred result repeated its pane failure")
	}
}

func TestNativeMalformedResultFieldDoesNotDropCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		taken        bool
	}{
		{"singular", `"user_message_uuid":{},"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"],"num_turns":1`, true},
		{"plural", `"user_message_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","user_message_uuids":{},"num_turns":1`, false},
		{"turn count", `"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"],"num_turns":"unknown"`, false},
		{"frame uuid", `"uuid":42,"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"],"num_turns":1`, true},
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

func TestNativeDeferredFailureReportsUnpromptedOnce(t *testing.T) {
	b := identityBridge()
	reports := make(chan claim.TurnOutcomeRequest, 2)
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
	input, answer := identitySend(b, "waiting")
	b.fromClaude([]byte(`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","api_error_status":529,"errors":["background-provider-failure"],"user_message_uuids":["background-input"]}`))
	if b.reports.sequence.Load() != 1 {
		t.Fatal("the background result did not produce exactly one outcome")
	}
	select {
	case report := <-reports:
		if report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || !report.Unprompted || report.Sequence != 1 {
			t.Fatalf("background outcome: %+v", report)
		}
	case <-time.After(deadlineWait(t)):
		t.Fatal("background failure was not reported")
	}
	baseline := input == ""
	if baseline {
		identityAnswer(t, answer, false)
	} else {
		identityPending(t, answer)
	}
	identityLine(b, input, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"cancelled"}`)
	if !baseline {
		identityAnswer(t, answer, false)
	}
	if b.reports.sequence.Load() != 1 {
		t.Fatal("the deferred result was reported again when the unstarted input ended")
	}
}

func TestNativeForeignResultSettlesAtFinalState(t *testing.T) {
	for _, started := range []bool{false, true} {
		name := "never_started"
		if started {
			name = "already_started"
		}
		t.Run(name, func(t *testing.T) {
			b := identityBridge()
			input, answer := identitySend(b, "waiting")
			if started && input != "" {
				identityStart(b, input)
			}
			_, next := identitySend(b, "next")
			b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["other-input"]}`))
			if input == "" {
				identityAnswer(t, answer, false)
			} else {
				identityPending(t, answer)
			}
			identityLine(b, input, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"completed"}`)
			if input != "" {
				identityAnswer(t, answer, false)
			}
			identityPending(t, next)
			if len(b.toClaude.pending) != 2 {
				t.Fatal("final lifecycle did not release the next Send after a foreign result")
			}
		})
	}
}

func TestNativeLateRowsAndStopDoNotAffectNextTurn(t *testing.T) {
	b := identityBridge()
	first, a := identitySend(b, "first")
	turn := b.turn
	identityLine(b, first, `{"type":"user","isReplay":true,"uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","message":{"content":[{"type":"text","text":"same text"}]}}`)
	identityAnswer(t, a, true)
	identityLine(b, first, `{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
	if b.turn != "" {
		t.Fatal("first turn did not end")
	}
	second, answer := identitySend(b, "second")
	current := b.turn
	identityLine(b, first, `{"type":"command_lifecycle","command_uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","state":"completed"}`)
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
	if second == "" {
		identityAnswer(t, answer, false)
		return
	}
	identityPending(t, answer)
	identityStart(b, second)
	b.fromClaude([]byte(`{"type":"result","subtype":"success","num_turns":1}`))
	identityAnswer(t, answer, false)
}

func TestNativeWrittenRowDoesNotMakeMultiMemberResultATake(t *testing.T) {
	for _, members := range []string{
		`["0547e889-7355-4a40-ac5b-51e618223ee9","other-input"]`,
		`["other-input","0547e889-7355-4a40-ac5b-51e618223ee9"]`,
	} {
		t.Run(members, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", home)
			b := identityBridge()
			b.cfg.SessionID = sessionID
			input, answer := identitySend(b, "written")
			if input != "" {
				identityStart(b, input)
			}
			rowUUID := input
			if rowUUID == "" {
				rowUUID = recordedInput
			}
			path := filepath.Join(home, "projects", "project", sessionID+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			row, err := json.Marshal(map[string]any{"type": "user", "uuid": rowUUID, "sessionId": sessionID, "message": map[string]any{"role": "user", "content": "same text"}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(row, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			identityLine(b, input, `{"type":"result","subtype":"success","num_turns":2,"user_message_uuids":`+members+`}`)
			identityAnswer(t, answer, false)
			identityPending(t, answer)
			if b.turn != "" {
				t.Fatal("multi-member result did not close the step despite the written row")
			}
		})
	}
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
			b.deliver(delivery{id: "person", message: "dispatch-person", content: "same text", answer: answer})
			var user fakeClaudeInput
			_ = json.Unmarshal(b.toClaude.pending[0].data, &user)
			if user.UUID != "" {
				identityStart(b, user.UUID)
			}
			stopped := make(chan InboxAnswer, 1)
			b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: stopped}, false)
			identityLine(b, user.UUID, `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","num_turns":`+turns+`,"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
			taken := positive && user.UUID != ""
			select {
			case got := <-answer:
				if got.OK != taken || !taken && got.Code != "withdrawn" {
					t.Fatalf("delivery answer: %+v, want taken=%t", got, taken)
				}
			default:
				t.Fatal("delivery was neither taken nor withdrawn")
			}
			select {
			case got := <-stopped:
				if !got.OK || got.Outcome != "stopped" || got.Withdrawn == nil {
					t.Fatalf("Stop answer: %+v", got)
				}
				if taken && len(*got.Withdrawn) != 0 || !taken && (len(*got.Withdrawn) != 1 || (*got.Withdrawn)[0] != "dispatch-person") {
					t.Fatalf("taken=%t but withdrawn=%v", taken, got.Withdrawn)
				}
			default:
				t.Fatal("Stop was not answered")
			}
			identityLine(b, user.UUID, `{"type":"user","isReplay":true,"uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","message":{"content":[{"type":"text","text":"same text"}]}}`)
			identityPending(t, answer)
			identityPending(t, stopped)
		})
	}
}

func TestNativeForeignResultsAndStopBoundThroughRun(t *testing.T) {
	for _, body := range []string{"review-hold-unstarted-named", "review-hold-unstarted-unnamed", "review-hold-started-named"} {
		t.Run(body, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--resume", sessionID)
			watch := r.idleWatch()
			delivery := r.dialInbox()
			delivery.deliver("waiting", body)
			turn := watch.turnState("watch", true)
			r.expect("agent_start", nil)
			r.sawInput(body)
			nativeInput := ""
			for _, line := range strings.Split(r.recorded(), "\n") {
				if !strings.HasPrefix(line, "in ") {
					continue
				}
				var input fakeClaudeInput
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "in ")), &input) == nil && input.Type == "user" {
					nativeInput = input.UUID
				}
			}
			stopped := r.requestStop("review-stop", turn)
			r.waitInterrupts(1)
			r.release("review-result")
			r.waitFor("the foreign result", func() bool { return strings.Contains(r.recorded(), "out review-foreign-result") })
			if nativeInput == "" {
				delivery.deliveryAnswer("waiting", errNotTaken.Error(), "")
				stopped.stopAnswer("review-stop", "nothing")
				r.expect("agent_end", nil)
				t.Log("main: foreign result refused the Send and ended its turn; Stop answered nothing")
			} else {
				delivery.noAnswer()
				r.logged("another turn's result subtype=success")
				clock.raise(3*time.Second - time.Nanosecond)
				stopped.noAnswer()
				delivery.noAnswer()
				clock.raise(3 * time.Second)
				stopped.stopAnswer("review-stop", "not_taken")
				delivery.noAnswer()
				clock.raise(5 * time.Minute)
				delivery.noAnswer()
				t.Log("head: foreign result decided no take; Stop answered not_taken at its 3s Config.Clock bound; Send remained pending at +5min without own evidence")
			}
			r.release("review-own")
			if nativeInput == "" {
				r.expect("agent_start", nil)
				delivery.noAnswer()
			} else {
				delivery.deliveryAnswer("waiting", "", "")
			}
			r.expect("agent_end", nil)
		})
	}
}
