package claudecode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

type conversation struct {
	path    string
	read    int64
	prompts map[string]bool
}

type row struct {
	Type      string    `json:"type"`
	ID        string    `json:"uuid"`
	Timestamp time.Time `json:"timestamp"`
	Hidden    bool      `json:"isMeta"`
	Origin    origin    `json:"origin"`
	Cost      float64   `json:"totalCostUSD"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment json.RawMessage `json:"attachment"`
}

type origin struct {
	Kind string `json:"kind"`
}

type queued struct {
	Type   string `json:"type"`
	Prompt string `json:"source_uuid"`
	Origin origin `json:"origin"`
}

// Shows reads the file in which Claude Code keeps the conversation. The ID that Claude Code gave to
// a prompt is the ID of the row, or stands in the row of a prompt that went into a running turn.
func (c *Claude) Shows(id string, sought agentrun.Sought) (bool, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return false, err
	}
	if sought.ID != "" {
		return c.took(path, sought.ID)
	}
	since := sought.Since.Truncate(time.Millisecond)
	found := false
	_, err = readRows(path, 0, func(line row) bool {
		if line.Timestamp.Before(since) {
			return true
		}
		if len(sought.Blocks) > 0 {
			found = line.holds(sought.Blocks)
		} else {
			found = line.prompt() != ""
		}
		return !found
	})
	return found, err
}

func (c *Claude) path(id string) (string, error) {
	found, err := filepath.Glob(filepath.Join(c.settings.ConfigDir, "projects", "*", id+".jsonl"))
	if err != nil || len(found) == 0 {
		return "", err
	}
	return found[0], nil
}

func (c *Claude) took(path, id string) (bool, error) {
	if c.kept.path != path {
		c.kept = conversation{path: path, prompts: make(map[string]bool)}
	}
	read, err := readRows(path, c.kept.read, func(line row) bool {
		if prompt := line.prompt(); prompt != "" {
			c.kept.prompts[prompt] = true
		}
		return true
	})
	c.kept.read = read
	return c.kept.prompts[id], err
}

func (c *Claude) spent(id string) (float64, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return 0, err
	}
	spent := 0.0
	_, err = readRows(path, 0, func(line row) bool {
		if line.Type == "cost-state" {
			spent = line.Cost
		}
		return true
	})
	return spent, err
}

func (r row) prompt() string {
	switch r.Type {
	case "user":
		if r.Origin.Kind == "human" && !r.Hidden {
			return r.ID
		}
	case "attachment":
		var command queued
		if json.Unmarshal(r.Attachment, &command) == nil && command.Type == "queued_command" && command.Origin.Kind == "human" {
			return command.Prompt
		}
	}
	return ""
}

func (r row) holds(blocks []acp.ContentBlock) bool {
	var held strings.Builder
	switch r.Type {
	case "user":
		texts(r.Message.Content, &held)
	case "attachment":
		texts(r.Attachment, &held)
	default:
		return false
	}
	any := false
	for _, block := range blocks {
		if block.Text == nil || strings.TrimSpace(block.Text.Text) == "" {
			continue
		}
		if !strings.Contains(held.String(), strings.TrimSpace(block.Text.Text)) {
			return false
		}
		any = true
	}
	return any
}

func texts(raw json.RawMessage, held *strings.Builder) {
	var value any
	if json.Unmarshal(raw, &value) == nil {
		collect(value, held)
	}
}

func collect(value any, held *strings.Builder) {
	switch value := value.(type) {
	case string:
		held.WriteString(value)
		held.WriteByte('\n')
	case []any:
		for _, item := range value {
			collect(item, held)
		}
	case map[string]any:
		if value["type"] == "tool_result" {
			return
		}
		for _, item := range value {
			collect(item, held)
		}
	}
}

var kinds = [][]byte{[]byte(`"type":"user"`), []byte(`"type":"attachment"`), []byte(`"type":"cost-state"`)}

func readRows(path string, from int64, visit func(row) bool) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return from, err
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return from, err
	}
	reader := bufio.NewReaderSize(file, 1<<16)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return from, nil
		}
		if err != nil {
			return from, err
		}
		from += int64(len(line))
		if !slices.ContainsFunc(kinds, func(kind []byte) bool { return bytes.Contains(line, kind) }) {
			continue
		}
		var read row
		if json.Unmarshal(line, &read) == nil && !visit(read) {
			return from, nil
		}
	}
}
