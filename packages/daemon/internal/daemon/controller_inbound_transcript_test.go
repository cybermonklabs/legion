package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The controller proofs' transcript and feed-card readers, and their checks. They read text and start no
// service, so this file has no e2e build tag: daemon_test runs the checks on every change, and the live
// proofs (controller_inbound_observer_test.go) read through the same code.

type controllerInboundInput struct {
	Text      string
	EventID   string
	DedupeKey string
	Card      bool
	Turns     int
}

func controllerInboundFeedText(card string) string {
	inPayload := false
	for line := range strings.SplitSeq(card, "\n") {
		if line == "    payload:" {
			inPayload = true
			continue
		}
		if !inPayload {
			continue
		}
		if !strings.HasPrefix(line, "      ") {
			break
		}
		value, ok := strings.CutPrefix(line, "      text: ")
		if !ok {
			continue
		}
		if !strings.HasPrefix(value, `"`) {
			return value
		}
		var decoded string
		if err := json.Unmarshal([]byte(value), &decoded); err == nil {
			return decoded
		}
		break
	}
	return ""
}

func readControllerInboundTranscript(body []byte, session, model string) ([]controllerInboundInput, error) {
	type node struct {
		parent    string
		input     int
		assistant bool
	}
	tree := map[string]node{}
	var inputs []controllerInboundInput
	lineNumber := 0
	header := false
	for line := range bytes.SplitSeq(body, []byte{'\n'}) {
		lineNumber++
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var entry struct {
			Type       string          `json:"type"`
			Version    int             `json:"v"`
			ID         string          `json:"id"`
			Parent     string          `json:"parentId"`
			CustomType string          `json:"customType"`
			Display    *bool           `json:"display"`
			Content    json.RawMessage `json:"content"`
			Details    json.RawMessage `json:"details"`
			Message    *struct {
				Role       string          `json:"role"`
				Provider   string          `json:"provider"`
				Model      string          `json:"model"`
				StopReason string          `json:"stopReason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			if len(body) != 0 && body[len(body)-1] != '\n' && bytes.HasSuffix(body, line) {
				break
			}
			return nil, fmt.Errorf("line %d: %w", lineNumber, err)
		}
		if !header {
			if lineNumber == 1 && entry.Type == "title" && entry.Version == 1 {
				continue
			}
			if entry.Type != "session" || entry.ID != session {
				return nil, fmt.Errorf("transcript starts with %s %q, want session %s", entry.Type, entry.ID, session)
			}
			header = true
			continue
		}
		n := node{parent: entry.Parent, input: -1}
		if entry.Parent != "" {
			if _, ok := tree[entry.Parent]; !ok {
				return nil, fmt.Errorf("line %d names an unknown transcript parent %q", lineNumber, entry.Parent)
			}
		}
		if entry.Type == "custom_message" && entry.CustomType == "envoy-message" && (entry.Display == nil || *entry.Display) {
			var details struct {
				EventID   string `json:"event_id"`
				DedupeKey string `json:"dedupe_key"`
			}
			if len(entry.Details) != 0 {
				if err := json.Unmarshal(entry.Details, &details); err != nil {
					return nil, fmt.Errorf("read Envoy card details on line %d: %w", lineNumber, err)
				}
			}
			n.input = len(inputs)
			inputs = append(inputs, controllerInboundInput{
				Text: sessionsText(entry.Content), EventID: details.EventID, DedupeKey: details.DedupeKey, Card: true,
			})
		} else if entry.Type == "message" && entry.Message != nil {
			m := entry.Message
			switch m.Role {
			case "user":
				n.input = len(inputs)
				inputs = append(inputs, controllerInboundInput{Text: sessionsText(m.Content)})
			case "assistant":
				n.assistant = m.Provider+"/"+m.Model == model && (m.StopReason == "stop" || m.StopReason == "toolUse" || m.StopReason == "length")
				if n.assistant {
					for id := entry.Parent; id != ""; {
						previous, ok := tree[id]
						if !ok || previous.assistant {
							break
						}
						if previous.input >= 0 {
							inputs[previous.input].Turns++
							break
						}
						id = previous.parent
					}
				}
			}
		}
		if entry.ID != "" {
			if _, repeated := tree[entry.ID]; repeated || entry.ID == entry.Parent {
				return nil, fmt.Errorf("invalid transcript entry %q on line %d", entry.ID, lineNumber)
			}
			tree[entry.ID] = n
		}
	}
	if !header {
		return nil, fmt.Errorf("no transcript header for %s", session)
	}
	return inputs, nil
}

// sessionsText reads the text of a transcript entry's content: a string, or the text of each of its parts.
func sessionsText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &parts)
	said := make([]string, 0, len(parts))
	for _, part := range parts {
		said = append(said, part.Text)
	}
	return strings.Join(said, "\n")
}

func TestControllerInboundTranscriptSeparatesReceiptsAndTurns(t *testing.T) {
	t.Parallel()
	const transcript = `{"type":"title","v":1,"title":"Controller","updatedAt":"2026-11-20T00:00:00.000Z","pad":"   "}
{"type":"session","id":"controller"}
{"type":"custom_message","id":"a","parentId":null,"customType":"envoy-message","content":[{"type":"text","text":"first line\nsecond line"}],"details":{"event_id":"dispatch-42","dedupe_key":"one","handOver":"idle"}}
{"type":"message","id":"b","parentId":"a","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop","content":[{"type":"text","text":"Answered"}]}}
{"type":"custom_message","id":"c","parentId":"b","customType":"envoy-message","content":"waiting"}
{"type":"message","id":"d","parentId":"b","message":{"role":"user","content":"typed input in a different branch"}}
{"type":"message","id":"e","parentId":"d","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop","content":[]}}
{"type":"custom_message","id":"f","parentId":"e","customType":"envoy-message","content":"internal wake","display":false}
{"type":"custom_message","id":"g","parentId":"f","customType":"envoy-message","content":"card with no successful model request"}
{"type":"message","id":"h","parentId":"g","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"error"}}
{"type":"message"`
	inputs, err := readControllerInboundTranscript([]byte(transcript), "controller", "rig-provider/rig-model")
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 4 {
		t.Fatalf("read %d inputs, want 4: %+v", len(inputs), inputs)
	}
	if got := inputs[0]; got.Text != "first line\nsecond line" || got.EventID != "dispatch-42" || got.DedupeKey != "one" || !got.Card || got.Turns != 1 {
		t.Fatalf("answered card = %+v", got)
	}
	if got := inputs[1]; got.Text != "waiting" || !got.Card || got.Turns != 0 {
		t.Fatalf("a model answer on another branch was attributed to the quiet card: %+v", got)
	}
	if got := inputs[2]; got.Text != "typed input in a different branch" || got.Card || got.Turns != 1 {
		t.Fatalf("typed input = %+v", got)
	}
	if got := inputs[3]; got.Text != "card with no successful model request" || !got.Card || got.Turns != 0 {
		t.Fatalf("a failed model request counted as a successful turn: %+v", got)
	}
	if _, err := readControllerInboundTranscript([]byte(transcript), "architect", "rig-provider/rig-model"); err == nil {
		t.Fatal("a different session's transcript satisfied the read")
	}
	if _, err := readControllerInboundTranscript(nil, "controller", "rig-provider/rig-model"); err == nil {
		t.Fatal("an unreadable transcript satisfied the read")
	}
	if _, err := readControllerInboundTranscript([]byte(`{"type":"title","v":1,"title":"Controller"}`), "controller", "rig-provider/rig-model"); err == nil {
		t.Fatal("title metadata alone satisfied the session identity check")
	}
}

func TestControllerInboundTranscriptDoesNotCountTwoInputsAsTwoTurns(t *testing.T) {
	t.Parallel()
	const transcript = `{"type":"session","id":"controller"}
{"type":"custom_message","id":"a","customType":"envoy-message","content":"queued first"}
{"type":"custom_message","id":"b","parentId":"a","customType":"envoy-message","content":"started the request"}
{"type":"message","id":"c","parentId":"b","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop"}}`
	inputs, err := readControllerInboundTranscript([]byte(transcript), "controller", "rig-provider/rig-model")
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 2 || inputs[0].Turns != 0 || inputs[1].Turns != 1 {
		t.Fatalf("one request must not count as two turns: %+v", inputs)
	}
}

func TestControllerInboundTranscriptCountsRepeatedTurnsFromOneInput(t *testing.T) {
	t.Parallel()
	const transcript = `{"type":"session","id":"controller"}
{"type":"custom_message","id":"a","customType":"envoy-message","content":"one input"}
{"type":"message","id":"b","parentId":"a","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop"}}
{"type":"message","id":"c","parentId":"a","message":{"role":"assistant","provider":"rig-provider","model":"rig-model","stopReason":"stop"}}`
	inputs, err := readControllerInboundTranscript([]byte(transcript), "controller", "rig-provider/rig-model")
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 1 || inputs[0].Turns != 2 {
		t.Fatalf("two turns from one input must count twice: %+v", inputs)
	}
}

func TestControllerInboundFeedTextReadsTheQuotedCardField(t *testing.T) {
	t.Parallel()
	card := "envoy:\n  dispatch:\n    type: controller.feed\n    payload:\n      write:\n        text: not the feed\n      text: \"Created BRK-3: \\\"Write the guide\\\"\\nAdded one priority\"\n"
	want := "Created BRK-3: \"Write the guide\"\nAdded one priority"
	if got := controllerInboundFeedText(card); got != want {
		t.Fatalf("read feed text %q, want %q", got, want)
	}
}
