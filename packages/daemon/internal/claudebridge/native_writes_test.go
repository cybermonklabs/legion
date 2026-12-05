package claudebridge

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const dispatchUUID = "33333333-3333-4333-8333-333333333333"

func nativeFixture(t *testing.T, text string) Config {
	t.Helper()
	config := t.TempDir()
	directory := filepath.Join(config, "projects", "project")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "session.jsonl"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Config{SessionID: "session", Env: []string{"CLAUDE_CONFIG_DIR=" + config}}
}

func TestDispatchSendWrittenNativeUUIDSuppressesAReplayCardAfterRestart(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"`+dispatchUUID+`","message":{"role":"user","content":"original words"}}`+"\n")
	bridge := &bridge{cfg: cfg, inRun: true, log: log.New(io.Discard, "", 0)}
	answer := make(chan error, 1)
	bridge.deliver(delivery{id: "new-envelope-id", uuid: dispatchUUID, content: "envoy: a replay card with other text", answer: answer})
	if err := <-answer; err != nil {
		t.Fatal(err)
	}
	if len(bridge.queue) != 0 || len(bridge.taking) != 0 {
		t.Fatal("the native turn was queued a second time as a card")
	}
}

func TestDispatchSendWithoutItsNativeUUIDStillArrivesAndOnlyItsExactEchoAcknowledgesIt(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"another-native-turn","message":{"role":"user","content":"same words"}}`+"\n")
	bridge := &bridge{cfg: cfg, inRun: true, log: log.New(io.Discard, "", 0)}
	answer := make(chan error, 1)
	bridge.deliver(delivery{id: "envelope", uuid: dispatchUUID, content: "same words", answer: answer})
	if len(bridge.queue) != 1 {
		t.Fatal("an unwritten Send was suppressed by matching text")
	}
	bridge.taking, bridge.queue = bridge.queue, nil
	message := json.RawMessage(`{"role":"user","content":[{"type":"text","text":"same words"}]}`)
	bridge.echoed(message, "another-native-turn")
	select {
	case <-answer:
		t.Fatal("another UUID acknowledged this Send")
	default:
	}
	bridge.echoed(message, dispatchUUID)
	if err := <-answer; err != nil {
		t.Fatal(err)
	}
	if len(bridge.taking) != 0 {
		t.Fatal("the exact native echo did not settle its Send")
	}
}

func TestDispatchSendDoesNotSuppressOrInjectWhenNativeReconciliationFails(t *testing.T) {
	cfg := nativeFixture(t, "{incomplete native row\n")
	bridge := &bridge{cfg: cfg, inRun: true, log: log.New(io.Discard, "", 0)}
	answer := make(chan error, 1)
	bridge.deliver(delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
	if err := <-answer; err == nil {
		t.Fatal("an unreadable native transcript was acknowledged")
	}
	if len(bridge.queue) != 0 {
		t.Fatal("a failed native read injected a possibly duplicated turn")
	}
}

func TestDispatchSendCarriesItsNativeUUIDThroughTheInbox(t *testing.T) {
	rig := newRig(t, "-p", "--resume", sessionID)
	inbox := rig.dialInbox()
	if err := json.NewEncoder(inbox.conn).Encode(InboxDelivery{ID: "envelope", UUID: dispatchUUID, Content: "say delivered"}); err != nil {
		t.Fatal(err)
	}
	if answer := inbox.answer(); !answer.OK {
		t.Fatalf("native write was not acknowledged: %+v", answer)
	}
	if !strings.Contains(rig.recorded(), `"uuid":"`+dispatchUUID+`"`) {
		t.Fatal("the input did not carry the native UUID")
	}
}
