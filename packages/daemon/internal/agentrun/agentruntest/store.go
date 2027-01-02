package agentruntest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
)

type store struct {
	directory    string
	conversation string
}

type row struct {
	Type   string `json:"type"`
	ID     string `json:"uuid"`
	Origin struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	At      time.Time `json:"timestamp"`
	From    string    `json:"from"`
	Parent  string    `json:"parent_tool_use_id"`
	Cost    float64   `json:"totalCostUSD"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment struct {
		Type   string             `json:"type"`
		ID     string             `json:"source_uuid"`
		Prompt []acp.ContentBlock `json:"prompt"`
	} `json:"attachment"`
}

type part struct {
	Type  string         `json:"type"`
	Text  string         `json:"text"`
	ID    string         `json:"id"`
	Call  string         `json:"tool_use_id"`
	Input map[string]any `json:"input"`

	Source struct {
		Data string `json:"data"`
		Kind string `json:"media_type"`
	} `json:"source"`
	Resource struct {
		Text string `json:"text"`
	} `json:"resource"`
}

func (r row) parts() []part {
	var parts []part
	_ = json.Unmarshal(r.Message.Content, &parts)
	return parts
}

func (r row) texts() (texts []string) {
	for _, part := range r.parts() {
		if part.Type == "text" {
			texts = append(texts, part.Text)
		}
	}
	return texts
}

func (r row) text() string { return strings.Join(r.texts(), "\n") }

func (r row) joined() (blocks []acp.ContentBlock) {
	var texts []string
	for _, part := range r.parts() {
		switch part.Type {
		case "text":
			texts = append(texts, part.Text)
		case "resource":
			texts = append(texts, part.Resource.Text)
		case "image":
			blocks = append(blocks, acp.ImageBlock(part.Source.Data, part.Source.Kind))
		}
	}
	if text := strings.TrimSpace(strings.Join(texts, "\n\n")); text != "" {
		blocks = append([]acp.ContentBlock{acp.TextBlock(text)}, blocks...)
	}
	return blocks
}

func (s store) path() string {
	return filepath.Join(s.directory, "projects", "-scripted", s.conversation+".jsonl")
}

func (s store) answer() {
	s.write(map[string]any{
		"type": "assistant", "uuid": uuid.NewString(),
		"message": map[string]any{"role": "assistant", "model": Model, "content": []any{}},
	})
}

func (s store) write(row map[string]any) {
	row["sessionId"] = s.conversation
	row["timestamp"] = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	line, err := json.Marshal(row)
	if err != nil {
		panic(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path()), 0o700); err != nil {
		panic(err)
	}
	file, err := os.OpenFile(s.path(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	defer func() { _ = file.Close() }()
	if held, err := os.ReadFile(s.path()); err != nil {
		panic(err)
	} else if len(held) > 0 && held[len(held)-1] != '\n' {
		line = append([]byte("\n"), line...)
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		panic(err)
	}
}

func (s store) rows() ([]row, error) {
	data, err := os.ReadFile(s.path())
	if err != nil {
		return nil, err
	}
	var rows []row
	for line := range bytes.Lines(data) {
		var read row
		if json.Unmarshal(line, &read) != nil {
			continue
		}
		if read.Type == "rewound" {
			rows = rows[:slices.IndexFunc(rows, func(row row) bool { return row.ID == read.From })]
			continue
		}
		rows = append(rows, read)
	}
	return rows, nil
}

// Shown gives the text of each prompt that the conversation shows, oldest first.
func (a *Agent) Shown(conversation string) []string {
	rows, err := store{directory: a.ConfigDir, conversation: conversation}.rows()
	if err != nil {
		return nil
	}
	var texts []string
	for _, row := range rows {
		switch {
		case row.Type == "user" && row.Origin.Kind == "human":
			texts = append(texts, row.text())
		case len(row.Attachment.Prompt) > 0:
			texts = append(texts, textOf(row.Attachment.Prompt))
		}
	}
	return texts
}

// SentAt gives the IDs that the client gave the prompts that the conversation shows, each under the cursor before it.
func (a *Agent) SentAt(conversation string) (map[string]string, error) {
	rows, err := store{directory: a.ConfigDir, conversation: conversation}.rows()
	sent := map[string]string{}
	for _, row := range rows {
		if row.Type == "user" && row.Origin.Kind == "human" {
			sent["before:"+row.ID] = row.ID
		}
	}
	return sent, err
}

// Put writes a message into the conversation, as the Envoy plugin does that gives a message to a
// running turn, and gives the ID of its row. Claude Code 2.1.355 wrote this row for a message that
// the plugin sent with prompt.submit during a turn, and it names the plugin, not a person.
func (a *Agent) Put(conversation, text string) string {
	id := uuid.NewString()
	store{directory: a.ConfigDir, conversation: conversation}.write(map[string]any{
		"type": "attachment",
		"uuid": id,
		"attachment": map[string]any{
			"type": "queued_command", "prompt": text, "source_uuid": uuid.NewString(),
			"delivery_id": uuid.NewString(), "commandMode": "prompt", "sentAs": "system",
			"origin": map[string]any{"kind": "plugin", "name": "claude-envoy", "asUser": true},
		},
	})
	return id
}

// CallWithoutID writes a tool call without an ID into the conversation.
func (a *Agent) CallWithoutID(conversation, command string) {
	store{directory: a.ConfigDir, conversation: conversation}.write(map[string]any{
		"type": "assistant", "uuid": uuid.NewString(),
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": command}}}},
	})
}

func written(blocks []acp.ContentBlock) []any {
	content := []any{}
	for _, block := range blocks {
		if block.Image != nil {
			content = append(content, map[string]any{"type": "image", "source": map[string]any{
				"type": "base64", "data": block.Image.Data, "media_type": block.Image.MimeType,
			}})
			continue
		}
		content = append(content, block)
	}
	return content
}
