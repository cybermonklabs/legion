package claudebridge

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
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

func TestDispatchSendNativeLifecycleRunsTheNextQueuedDelivery(t *testing.T) {
	rig := newRig(t, "-p", "--resume", sessionID)
	inbox := rig.dialInbox()
	if err := json.NewEncoder(inbox.conn).Encode(InboxDelivery{ID: "first", UUID: dispatchUUID, Content: "wait first-result"}); err != nil {
		t.Fatal(err)
	}
	rig.expect("agent_start", nil)
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "first", OK: true}) {
		t.Fatalf("first native input: %+v", answer)
	}
	inbox.deliver("next", "say next delivery")
	rig.logged("Envoy delivery next waits for the next step")
	rig.release("first-result")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "next", OK: true}) {
		t.Fatalf("delivery after the native input: %+v", answer)
	}
	rig.expect("agent_end", nil)
	rig.quiet()
}
