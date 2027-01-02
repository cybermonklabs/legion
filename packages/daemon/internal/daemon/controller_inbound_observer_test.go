//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type controllerInboundInput struct {
	Text      string
	EventID   string
	DedupeKey string
	Card      bool
	Turns     int
}

type controllerInboundObserver struct {
	session string
	file    string
	model   string
}

func (r *controllerInboundRig) observe(token claim.Token) controllerInboundObserver {
	r.t.Helper()
	c, ok := r.heldClaim(token)
	if !ok || c.Session == "" || c.SessionFile == "" {
		r.t.Fatalf("%s has no registered session transcript", token)
	}
	return controllerInboundObserver{session: c.Session, file: c.SessionFile, model: r.model}
}

func (o controllerInboundObserver) read() ([]controllerInboundInput, error) {
	body, err := os.ReadFile(o.file)
	if err != nil {
		return nil, err
	}
	return readControllerInboundTranscript(body, o.session, o.model)
}

func (o controllerInboundObserver) snapshot(t *testing.T) []controllerInboundInput {
	t.Helper()
	inputs, err := o.read()
	if err != nil {
		t.Fatalf("read the transcript of %s: %v", o.session, err)
	}
	return inputs
}

func (o controllerInboundObserver) await(t *testing.T, match func(controllerInboundInput) bool) controllerInboundInput {
	t.Helper()
	var inputs []controllerInboundInput
	var readErr error
	var found controllerInboundInput
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		inputs, readErr = o.read()
		if readErr != nil {
			return false
		}
		for _, input := range inputs {
			if match(input) {
				found = input
				return true
			}
		}
		return false
	}) {
		t.Fatalf("no matching inbound input in %s's transcript %s (read error: %v, inputs: %+v)", o.session, o.file, readErr, inputs)
	}
	t.Logf("session %s: card=%t turns=%d event=%q input=%q", o.session, found.Card, found.Turns, found.EventID, found.Text)
	return found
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

// controllerInboundCardID returns the id field of an Envoy card's header ("envoy:" and its
// two-space fields), or "" when the text is not a card or the header has no id.
func controllerInboundCardID(card string) string {
	rest, ok := strings.CutPrefix(card, "envoy:\n")
	if !ok {
		return ""
	}
	for line := range strings.SplitSeq(rest, "\n") {
		if !strings.HasPrefix(line, "  ") {
			break
		}
		value, ok := strings.CutPrefix(line, "  id: ")
		if !ok {
			continue
		}
		if !strings.HasPrefix(value, `"`) {
			return value
		}
		var decoded string
		if err := json.Unmarshal([]byte(value), &decoded); err != nil {
			return ""
		}
		return decoded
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
			text := sessionsText(entry.Content)
			eventID := details.EventID
			if eventID == "" {
				// pi-envoy writes a controller feed it tracks by receipt with no details.event_id:
				// that card's identity is its publication digest (extensions/envoy.ts deliverFrame).
				// pi-envoy then reads the card's event from the card's own id line
				// (writtenCardIdentity in src/missed-messages.ts), so the observer reads it there too.
				eventID = controllerInboundCardID(text)
			}
			inputs = append(inputs, controllerInboundInput{
				Text: text, EventID: eventID, DedupeKey: details.DedupeKey, Card: true,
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
