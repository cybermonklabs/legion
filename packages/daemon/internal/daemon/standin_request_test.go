package daemon

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestStandinReadsThePromptSinceTheLastAssistantMessage(t *testing.T) {
	t.Parallel()

	const marker = "FIRST-TEST-DELIVERY"
	const subagentMark = "Subagent fixture"
	// The card and the wake line are distinct inputs to the same model request.
	const card = `{"role":"user","content":[{"type":"text","text":"envoy:\n  from: agent\n  summary: FIRST-TEST-DELIVERY\n  message:\n    task: FIRST-TEST-DELIVERY\n    delivery_id: fixture\n    claim: architect\n    generation: 2"}]}`
	const wake = `{"role":"user","content":[{"type":"text","text":"1 Envoy message above arrived with no turn to read it: read it and act on it."}]}`
	const plain = `{"role":"user","content":"Work on FIRST-TEST-DELIVERY"}`
	const assistant = `{"role":"assistant","content":"DONE"}`
	const toolCall = `{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"bash","input":{}}]}`
	const result = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"FIRST-TEST-DELIVERY result"}]}]}`
	const reminder = `{"role":"user","content":[{"type":"text","text":"<system-reminder>\nToday: fixture\n</system-reminder>"}]}`
	tests := []struct {
		name      string
		messages  string
		system    string
		subagent  string
		matches   bool
		continues bool
	}{
		{name: "folded card before the wake line", messages: card + "," + wake, matches: true},
		{name: "card after an earlier answer", messages: plain + "," + assistant + "," + card + "," + wake, matches: true},
		{name: "plain prompt", messages: plain, matches: true},
		{name: "previous turn is not the prompt", messages: card + "," + assistant + "," + wake},
		{name: "marker cannot span messages", messages: `{"role":"user","content":"FIRST-TEST-"},{"role":"user","content":"DELIVERY"}`},
		{name: "tool result is a continuation", messages: card + "," + toolCall + "," + result, continues: true},
		{name: "final tool result after a card", messages: toolCall + "," + card + "," + result, continues: true},
		{name: "reminder after a tool result", messages: card + "," + toolCall + "," + result + "," + reminder, continues: true},
		{name: "side question is not a role turn", messages: card + `,{"role":"user","content":"<btw> FIRST-TEST-DELIVERY"}`},
		{name: "subagent is not a role turn", messages: card, system: subagentMark, subagent: subagentMark},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := []byte(`{"system":"` + tt.system + `","messages":[` + tt.messages + `]}`)
			seen := readStandinRequest(body, time.Time{}, tt.subagent)
			if got := promptCarrying(marker)(seen); got != tt.matches {
				t.Errorf("prompt carries %q = %t, want %t", marker, got, tt.matches)
			}
			if tt.subagent == "" {
				if got := requestCarriesPrompt(string(body), marker); got != tt.matches {
					t.Errorf("request prompt carries %q = %t, want %t", marker, got, tt.matches)
				}
			}
			if got := turnContinuing(marker)(seen); got != tt.continues {
				t.Errorf("turn continues %q = %t, want %t", marker, got, tt.continues)
			}
		})
	}
}

// seenRequest is one Messages request as a step reads it back.
type seenRequest struct {
	at     time.Time
	prompt standinPrompt
	// conversation is the text of every message of the request. Only the rules read it, as the
	// request arrives (ruleFor), so the request kept in seen drops it.
	conversation string
	// side is the plugin's own side question (isSideQuestion), and subagent a `task` subagent's
	// own request (deepWorkerSystemLine): neither is a turn of the role's.
	side, subagent bool
}

// promptCarrying takes a role turn's request whose prompt carries marker.
func promptCarrying(marker string) func(seenRequest) bool {
	return func(seen seenRequest) bool {
		return !seen.side && !seen.subagent && seen.prompt.carries(marker)
	}
}

// turnContinuing takes a role turn's request that goes on with the turn a prompt carrying marker
// began: its last message is a tool's result.
func turnContinuing(marker string) func(seenRequest) bool {
	return func(seen seenRequest) bool {
		return len(seen.prompt) == 0 && !seen.side && !seen.subagent && strings.Contains(seen.conversation, marker)
	}
}

// readStandinRequest reads a Messages request's body as a step reads it back: a request whose
// system prompt holds subagentMark is a `task` subagent's own.
func readStandinRequest(body []byte, at time.Time, subagentMark string) seenRequest {
	seen := seenRequest{at: at}
	var request standinRequestBody
	if json.Unmarshal(body, &request) != nil {
		return seen
	}
	if subagentMark != "" {
		system, _ := contentText(request.System)
		seen.subagent = strings.Contains(system, subagentMark)
	}
	var conversation strings.Builder
	for _, message := range request.Messages {
		text, _ := contentText(message.Content)
		conversation.WriteString(text)
	}
	seen.conversation = conversation.String()
	messages := request.Messages.withoutTrailingReminders()
	seen.side, seen.prompt = messages.sideQuestion(), messages.prompt()
	return seen
}

type standinRequestBody struct {
	System   json.RawMessage `json:"system"`
	Messages standinMessages `json:"messages"`
}

type standinMessages []struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type standinPrompt []string

func (p standinPrompt) carries(marker string) bool {
	for _, text := range p {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func (messages standinMessages) withoutTrailingReminders() standinMessages {
	for len(messages) > 0 && isDateCwdReminder(messages[len(messages)-1].Content) {
		messages = messages[:len(messages)-1]
	}
	return messages
}

// A folded card and the line that wakes the pane can be separate user messages in the same turn.
// A final tool result is still a continuation, not a new prompt.
func (messages standinMessages) prompt() standinPrompt {
	last := len(messages) - 1
	if last < 0 || messages[last].Role != "user" {
		return nil
	}
	text, prompted := contentText(messages[last].Content)
	if !prompted {
		return nil
	}
	start := last
	for start > 0 && messages[start-1].Role != "assistant" {
		start--
	}
	prompt := make(standinPrompt, 0, len(messages)-start)
	for _, message := range messages[start:last] {
		if message.Role == "user" {
			if text, prompted := contentText(message.Content); prompted {
				prompt = append(prompt, text)
			}
		}
	}
	return append(prompt, text)
}

func requestCarriesPrompt(body, marker string) bool {
	var request standinRequestBody
	if json.Unmarshal([]byte(body), &request) != nil {
		return false
	}
	messages := request.Messages.withoutTrailingReminders()
	return !messages.sideQuestion() && messages.prompt().carries(marker)
}

// contentText is a message's text — its text blocks and its tools' results, each on a line — and
// whether any of it is a text block rather than a tool's result.
func contentText(content json.RawMessage) (string, bool) {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return plain, true
	}
	var blocks []struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return "", false
	}
	var text strings.Builder
	prompted := false
	for _, block := range blocks {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
			prompted = true
		case "tool_result":
			result, _ := contentText(block.Content)
			text.WriteString(result)
		}
		text.WriteString("\n")
	}
	return text.String(), prompted
}

// isSideQuestion is whether a Messages request is the plugin's own side question rather than a
// turn of the task: its newest message, past the host's own date/cwd reminders
// (isDateCwdReminder), carries the `<btw>` tag, which is how the plugins' own pane harness tells
// the two apart (packages/pi-shared/test/omp-harness.ts, `isSelfCheck`). Such a question rides
// beside the task's turns, so a proof that counts how often a task was put in front of the agent
// counts turns and not requests.
func isSideQuestion(body string) bool {
	var request standinRequestBody
	if json.Unmarshal([]byte(body), &request) != nil {
		return false
	}
	return request.Messages.withoutTrailingReminders().sideQuestion()
}

func (messages standinMessages) sideQuestion() bool {
	return len(messages) > 0 && strings.Contains(string(messages[len(messages)-1].Content), "<btw>")
}

// dateCwdReminder is Oh My Pi's date/cwd reminder when it sends it as a message of its own: the
// whole text of the message is the reminder. The host sends it so, after a request's newest
// message, when the local date or the working directory has changed since the session's previous
// request and that request holds no new user turn to prefix it to, as on a run that crosses
// midnight; ownMessages in packages/pi-shared/test/omp-harness.ts says where that was measured.
var dateCwdReminder = regexp.MustCompile(`^<system-reminder>\nToday: [^\n]*\n</system-reminder>$`)

// isDateCwdReminder is whether a message's content is one of the host's own date/cwd reminders:
// all of it is text, and that text is the reminder and nothing else.
func isDateCwdReminder(content json.RawMessage) bool {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return dateCwdReminder.MatchString(plain)
	}
	var blocks []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil || len(blocks) == 0 {
		return false
	}
	var text strings.Builder
	for _, block := range blocks {
		if block.Type != "text" || block.Text == nil {
			return false
		}
		text.WriteString(*block.Text)
	}
	return dateCwdReminder.MatchString(text.String())
}
