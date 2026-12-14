package claudebridge

import (
	"encoding/json"
	"io"
	"log"
	"regexp"
	"strings"
	"testing"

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
	if uuid == "" && strings.Contains(recorded, `"type":"command_lifecycle"`) {
		return
	}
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

func TestNativeThrowWithoutTerminalKeepsMainPolicy(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "throwing")
	identityStart(b, uuid)
	identityPending(t, answer)
	if b.turn == "" || len(b.taking) != 1 {
		t.Fatal("a started input with no end must remain pending as it does on main")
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
	if b.promptRun != "task" || b.turn == "" || b.stepInitialized {
		t.Fatal("background turn ended or initialized the daemon's pending prompt")
	}
	b.commandLifecycle("plugin-command", "started")
	identityLine(b, in.UUID, `{"type":"system","subtype":"init","user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
	identityLine(b, in.UUID, `{"type":"result","subtype":"success","num_turns":1,"user_message_uuids":["0547e889-7355-4a40-ac5b-51e618223ee9"]}`)
	if b.promptRun != "" || b.turn != "" {
		t.Fatal("the input's named result was mistaken for a plugin command's result")
	}
}

func TestNativeUnnamedStartedResultKeepsMainPolicy(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "unknown-end")
	identityStart(b, uuid)
	b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["throw without input attribution"]}`))
	identityAnswer(t, answer, false)
	if b.turn != "" {
		t.Fatal("an unattributed end after start must end the turn as on main")
	}
}

func TestNativeBackgroundResultBeforeQueuedLifecycle(t *testing.T) {
	b := identityBridge()
	uuid, answer := identitySend(b, "waiting")
	b.fromClaude([]byte(e6Recorded[43]))
	b.fromClaude([]byte(e6Recorded[45]))
	identityPending(t, answer)
	if b.turn == "" || b.stepInitialized {
		t.Fatal("a background turn initialized or ended an input native has not started")
	}
	identityStart(b, uuid)
	identityLine(b, uuid, `{"type":"user","isReplay":true,"uuid":"0547e889-7355-4a40-ac5b-51e618223ee9","message":{"content":[{"type":"text","text":"same text"}]}}`)
	identityAnswer(t, answer, true)
}

func TestNativeInputIdentityIsPerWrite(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	c := r.dialInbox()
	c.writeLine(map[string]string{"id": "provided", "uuid": recordedInput, "content": "say native identity"})
	c.deliveryAnswer("provided", "", "")
	for _, line := range strings.Split(r.recorded(), "\n") {
		if !strings.HasPrefix(line, "in ") {
			continue
		}
		var input fakeClaudeInput
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "in ")), &input); err != nil || input.Type != "user" {
			continue
		}
		if input.UUID == "" || input.UUID == recordedInput {
			t.Fatalf("native UUID = %q; want a fresh per-write identity, not an inbox field", input.UUID)
		}
		return
	}
	t.Fatal("no native user input recorded")
}
