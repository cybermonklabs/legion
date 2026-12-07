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

func TestNativeWritesIgnoresOnlyUnterminatedRows(t *testing.T) {
	complete := `{"type":"user","uuid":"` + dispatchUUID + `","message":{"role":"user"}}`
	for _, row := range []struct {
		name    string
		text    string
		written bool
		wantErr bool
	}{
		{name: "empty"},
		{name: "complete row", text: complete + "\n", written: true},
		{name: "complete row before fragment", text: complete + "\n" + `{"type":`, written: true},
		{name: "fragment alone", text: `{"type":`},
		{name: "valid JSON without newline", text: complete},
		{name: "malformed completed row", text: "{invalid}\n", wantErr: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			written := make(map[string]struct{})
			err := readNativeWrites(strings.NewReader(row.text), written)
			if (err != nil) != row.wantErr {
				t.Fatalf("readNativeWrites error = %v, want error %t", err, row.wantErr)
			}
			_, found := written[dispatchUUID]
			if found != row.written || len(written) > 1 {
				t.Fatalf("native UUIDs = %v, want target written %t", written, row.written)
			}
		})
	}
}

func TestDispatchSendReconcilesCompleteNativeRowsWhileTheFinalRowIsBeingWritten(t *testing.T) {
	complete := `{"type":"user","uuid":"` + dispatchUUID + `","message":{"role":"user"}}`
	for _, row := range []struct {
		name    string
		text    string
		written bool
	}{
		{name: "written before fragment", text: complete + "\n" + `{"type":`, written: true},
		{name: "partial fragment alone", text: `{"type":"user","uuid":"` + dispatchUUID},
		{name: "valid JSON without newline", text: complete},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := nativeFixture(t, row.text)
			bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
			answer := make(chan InboxAnswer, 1)
			bridge.deliver(delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
			if row.written {
				select {
				case got := <-answer:
					if !got.OK {
						t.Fatal(got.Error)
					}
				default:
					t.Fatal("a complete native write was not acknowledged")
				}
				if len(bridge.queue) != 0 || len(bridge.taking) != 0 {
					t.Fatal("a complete native write was injected again")
				}
			} else {
				select {
				case got := <-answer:
					t.Fatalf("a final fragment settled an unwritten Send: %+v", got)
				default:
				}
				if len(bridge.queue) != 1 || bridge.queue[0].uuid != dispatchUUID {
					t.Fatal("a final fragment prevented the unwritten Send from being queued")
				}
			}
		})
	}
}

func TestDispatchSendWrittenNativeUUIDSuppressesAReplayCardAfterRestart(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"`+dispatchUUID+`","message":{"role":"user","content":"original words"}}`+"\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	answer := make(chan InboxAnswer, 1)
	bridge.deliver(delivery{id: "new-envelope-id", uuid: dispatchUUID, content: "envoy: a replay card with other text", answer: answer})
	if got := <-answer; !got.OK {
		t.Fatal(got.Error)
	}
	if len(bridge.queue) != 0 || len(bridge.taking) != 0 {
		t.Fatal("the native turn was queued a second time as a card")
	}
}

func TestDispatchSendWithoutItsNativeUUIDStillArrivesAndOnlyItsExactEchoAcknowledgesIt(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"another-native-turn","message":{"role":"user","content":"same words"}}`+"\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	answer := make(chan InboxAnswer, 1)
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
	if got := <-answer; !got.OK {
		t.Fatal(got.Error)
	}
	if len(bridge.taking) != 0 {
		t.Fatal("the exact native echo did not settle its Send")
	}
}

func TestDispatchSendDoesNotSuppressOrInjectWhenNativeReconciliationFails(t *testing.T) {
	cfg := nativeFixture(t, "{incomplete native row\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	answer := make(chan InboxAnswer, 1)
	bridge.deliver(delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
	if got := <-answer; got.OK {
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
