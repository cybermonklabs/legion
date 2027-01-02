package acpview

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/legionacp"
)

type line struct {
	number  int64
	at      int64
	came    int64
	size    int
	session string
	update  update
}

type update struct {
	Kind              string          `json:"sessionUpdate"`
	MessageID         string          `json:"messageId"`
	Content           json.RawMessage `json:"content"`
	ToolCallID        string          `json:"toolCallId"`
	Name              string          `json:"name"`
	Title             string          `json:"title"`
	ToolKind          string          `json:"kind"`
	Status            string          `json:"status"`
	RawInput          json.RawMessage `json:"rawInput"`
	RawOutput         json.RawMessage `json:"rawOutput"`
	Locations         []toolPlace     `json:"locations"`
	Entries           []planEntry     `json:"entries"`
	Plan              planContent     `json:"plan"`
	Used              int64           `json:"used"`
	Size              int64           `json:"size"`
	ConfigOptions     []configOption  `json:"configOptions"`
	AvailableCommands []command       `json:"availableCommands"`
	SessionID         string          `json:"sessionId"`
	Cursor            string          `json:"cursorId"`
	Capabilities      *capabilities   `json:"capabilities"`
	Description       string          `json:"description"`
	State             json.RawMessage `json:"state"`
	Prompt            []block         `json:"prompt"`
	Reason            string          `json:"reason"`
	CompactionID      string          `json:"compactionId"`
	Summary           []block         `json:"summary"`
	Severity          string          `json:"severity"`
	Sender            string          `json:"senderSessionId"`
	Recipient         string          `json:"recipientSessionId"`
	Turn              string          `json:"turn"`
	StopReason        string          `json:"stopReason"`
	Command           string          `json:"command"`
	legionacp.ShellResult
	Meta updateMeta `json:"_meta"`
}

type sending struct{ message, delivery, writer string }

func (u update) sending() sending {
	return sending{u.MessageID, u.Meta.DeliveryID, u.Meta.ActingFor}
}

type updateMeta struct {
	ActingFor  string   `json:"dev.theorem.legion/actingFor"`
	DeliveryID string   `json:"dev.theorem.legion/deliveryId"`
	Turn       string   `json:"dev.theorem.legion/turn"`
	From       int64    `json:"dev.theorem.legion/from"`
	Gone       []string `json:"dev.theorem.legion/deliveryIds"`
	Model      string   `json:"_claude/model"`
	Claude     struct {
		ToolName string `json:"toolName"`
	} `json:"claudeCode"`
	TaskEnded string `json:"dev.theorem.legion/taskEnded"`
	Output    *struct {
		Data string `json:"data"`
	} `json:"terminal_output_delta"`
	Whole *struct {
		Data string `json:"data"`
	} `json:"terminal_output"`
	Terminal struct {
		Cwd string `json:"cwd"`
	} `json:"terminal_info"`
	Exit *struct {
		Code *int `json:"exit_code"`
	} `json:"terminal_exit"`
	Omp struct {
		ToolCallID string `json:"toolCallId"`
		ToolCount  *int64 `json:"toolCount"`
	} `json:"omp"`
}

type capabilities struct {
	Rewind json.RawMessage `json:"rewind"`
}

type planEntry struct {
	Content string        `json:"content"`
	Status  string        `json:"status"`
	Phase   string        `json:"phase,omitempty"`
	Meta    planEntryMeta `json:"_meta,omitzero"`
}

type planEntryMeta struct {
	Omp struct {
		Phase string `json:"phase"`
	} `json:"omp"`
}

func (u update) plan() ([]planEntry, bool) {
	entries := u.Entries
	if u.Kind == "plan_update" {
		entries = u.Plan.Entries
	}
	plan := append([]planEntry{}, entries...)
	for i := range plan {
		plan[i].Phase, plan[i].Meta = plan[i].Meta.Omp.Phase, planEntryMeta{}
	}
	return plan, u.Kind == "plan" || u.Plan.Type == "items"
}

type planContent struct {
	Type    string      `json:"type"`
	Entries []planEntry `json:"entries"`
}

type configOption struct {
	ID           string                          `json:"id"`
	Category     acp.SessionConfigOptionCategory `json:"category"`
	CurrentValue any                             `json:"currentValue"`
	Options      []configChoice                  `json:"options"`
}

type configChoice struct {
	Value       string         `json:"value"`
	Description string         `json:"description"`
	Options     []configChoice `json:"options"`
}

type command struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source"`
}

type block struct {
	Type     string  `json:"type"`
	Text     string  `json:"text"`
	Data     string  `json:"data"`
	MimeType string  `json:"mimeType"`
	URI      string  `json:"uri"`
	Content  *block  `json:"content"`
	Path     string  `json:"path"`
	OldText  *string `json:"oldText"`
	NewText  string  `json:"newText"`
	Meta     struct {
		Kind string `json:"kind"`
	} `json:"_meta"`
}

func readLine(params json.RawMessage) (line, bool) {
	var wire struct {
		SessionID string `json:"sessionId"`
		Update    update `json:"update"`
		Meta      struct {
			Line int64 `json:"dev.theorem.legion/line"`
			At   int64 `json:"dev.theorem.legion/at"`
		} `json:"_meta"`
	}
	var mismatch *json.UnmarshalTypeError
	if err := json.Unmarshal(params, &wire); err != nil && !errors.As(err, &mismatch) || wire.Meta.Line < 1 {
		return line{}, false
	}
	return line{number: wire.Meta.Line, at: wire.Meta.At, came: wire.Meta.At, size: len(params), session: wire.SessionID, update: wire.Update}, true
}

func readBlocks(content json.RawMessage) []block {
	var blocks []block
	if len(content) > 0 && content[0] == '{' {
		var one block
		if json.Unmarshal(content, &one) != nil {
			return nil
		}
		return []block{one}
	}
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	return blocks
}

func (b block) words() string {
	switch b.Type {
	case "content":
		if b.Content != nil {
			return b.Content.words()
		}
	case "text":
		return b.Text
	case "resource_link":
		return b.URI
	case "diff":
		return b.Path
	}
	return ""
}

func (b block) picture() (data, mimeType string, ok bool) {
	if b.Type == "content" && b.Content != nil {
		b = *b.Content
	}
	return b.Data, b.MimeType, b.Type == "image" && b.Data != ""
}

func wordsOf(blocks []block) string {
	var words []string
	for _, b := range blocks {
		if text := b.words(); text != "" {
			words = append(words, text)
		}
	}
	return strings.Join(words, "\n")
}

type toolOutput struct {
	Content []block `json:"content"`
	Details struct {
		Progress []taskProgress `json:"progress"`
		Jobs     []taskProgress `json:"jobs"`
		Async    struct {
			JobID string `json:"jobId"`
			Type  string `json:"type"`
			State string `json:"state"`
		} `json:"async"`
		WallTimeMs float64 `json:"wallTimeMs"`
	} `json:"details"`
}

type taskProgress struct {
	ID                string `json:"id"`
	Type              string `json:"type"`
	Agent             string `json:"agent"`
	Status            string `json:"status"`
	Description       string `json:"description"`
	Assignment        string `json:"assignment"`
	ToolCount         *int64 `json:"toolCount"`
	CurrentTool       string `json:"currentTool"`
	CurrentToolArgs   string `json:"currentToolArgs"`
	CurrentToolIntent string `json:"currentToolIntent"`
}

func (p taskProgress) activity() string {
	shown := p.CurrentTool
	if doing, _, _ := strings.Cut(strings.TrimSpace(cmp.Or(p.CurrentToolIntent, p.CurrentToolArgs)), "\n"); shown != "" && doing != "" {
		shown += ": " + doing
	}
	return capText(shown, contracts.AgentStreamWorkTextChars)
}

func readToolOutput(u update, ended bool) (output toolOutput, words string) {
	if len(u.RawOutput) > 0 {
		var plain string
		if json.Unmarshal(u.RawOutput, &plain) == nil && plain != "" {
			return output, plain
		}
		_ = json.Unmarshal(u.RawOutput, &output)
		if words = wordsOf(output.Content); words != "" {
			return output, words
		}
	}
	if !ended {
		return output, ""
	}
	if words = wordsOf(readBlocks(u.Content)); words != "" {
		for _, fence := range []string{"```console\n", "```\n"} {
			if inner, fenced := strings.CutPrefix(words, fence); fenced {
				words = strings.TrimSuffix(inner, "\n```")
				break
			}
		}
		return output, words
	}
	if len(output.Content) == 0 && bytes.HasPrefix(u.RawOutput, []byte("{")) && !exitCodeAlone(u.RawOutput) {
		return output, indented(u.RawOutput)
	}
	return output, ""
}

func exitCodeAlone(raw json.RawMessage) bool {
	var members map[string]json.RawMessage
	_ = json.Unmarshal(raw, &members)
	_, code := members["exit_code"]
	return code && len(members) == 1
}

func indented(raw json.RawMessage) string {
	var text bytes.Buffer
	if json.Indent(&text, raw, "", "  ") != nil {
		return ""
	}
	return text.String()
}

type capped struct {
	text  strings.Builder
	units int
	over  bool
}

func (c *capped) add(text string, limit int) {
	if c.over {
		return
	}
	end := 0
	for end < len(text) {
		r, size := utf8.DecodeRuneInString(text[end:])
		units := dispatchtext.RuneUnits16(r)
		if c.units+units > limit {
			c.over = true
			break
		}
		c.units += units
		end += size
	}
	c.text.WriteString(text[:end])
}

func (c *capped) String() string {
	if c.over {
		return c.text.String() + contracts.AgentStreamTruncationSuffix
	}
	return c.text.String()
}

func capText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	var c capped
	c.add(text, limit)
	return c.String()
}
