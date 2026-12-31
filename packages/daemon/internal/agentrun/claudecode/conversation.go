package claudecode

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudelaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

type conversation struct {
	path    string
	read    int64
	prompts map[string]bool
}

type row struct {
	Type      string    `json:"type"`
	Subtype   string    `json:"subtype"`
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
	Kind   string `json:"kind"`
	AsUser bool   `json:"asUser"`
}

type queued struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"prompt"`
	Prompt  string          `json:"source_uuid"`
	Origin  origin          `json:"origin"`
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
	found := false
	_, err = readRows(path, 0, func(line row) bool {
		found = line.prompt() != "" && line.is(sought)
		return !found
	})
	return found, err
}

// Place looks for the newest such row after the last compaction, because the model sees no older one.
func (c *Claude) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return agentrun.Place{}, err
	}
	var place agentrun.Place
	_, err = readRows(path, 0, func(line row) bool {
		switch {
		case line.Subtype == "compact_boundary":
			place = agentrun.Place{}
		case sought.ID != "" && (line.ID == sought.ID || line.prompt() == sought.ID), sought.ID == "" && line.is(sought):
			place = agentrun.Place{Row: line.ID}
		case place.Row != "":
			if _, from := line.message(); from.Kind == "human" || from.AsUser {
				place.Later++
			}
		}
		return true
	})
	return place, err
}

func (c *Claude) path(id string) (string, error) {
	if !claudelaunch.IsSessionID(id) {
		return "", fmt.Errorf("%q is no ID of a Claude Code conversation", id)
	}
	return rolefile.FindBelow(filepath.Join(c.settings.ConfigDir, "projects"), id+".jsonl")
}

func (c *Claude) took(path, id string) (bool, error) {
	c.reading.Lock()
	defer c.reading.Unlock()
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

func (c *Claude) cost(id string) (float64, error) {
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

func (r row) message() (id string, from origin) {
	switch r.Type {
	case "user":
		if !r.Hidden {
			return r.ID, r.Origin
		}
	case "attachment":
		var command queued
		if json.Unmarshal(r.Attachment, &command) == nil && command.Type == "queued_command" {
			return command.Prompt, command.Origin
		}
	}
	return "", origin{}
}

func (r row) prompt() string {
	if id, from := r.message(); from.Kind == "human" {
		return id
	}
	return ""
}

func (r row) is(sought agentrun.Sought) bool {
	at := r.Timestamp.Truncate(time.Millisecond)
	if !at.After(sought.Since.Truncate(time.Millisecond)) || !sought.Until.IsZero() && !at.Before(sought.Until.Truncate(time.Millisecond)) {
		return false
	}
	want, whole := written(sought.Blocks)
	held := r.content()
	if !whole || len(held) < len(want) || len(held) > len(want) && !sought.More {
		return false
	}
	return reflect.DeepEqual(held[:len(want)], want)
}

func (r row) content() []any {
	raw := r.Message.Content
	if r.Type == "attachment" {
		var command queued
		if json.Unmarshal(r.Attachment, &command) != nil || command.Type != "queued_command" {
			return nil
		}
		raw = command.Content
	}
	var content any
	if json.Unmarshal(raw, &content) != nil {
		return nil
	}
	switch content := content.(type) {
	case string:
		return []any{text(content)}
	case []any:
		return content
	default:
		return nil
	}
}

func text(text string) any { return map[string]any{"type": "text", "text": text} }

func written(blocks []acp.ContentBlock) (content []any, whole bool) {
	var files []any
	for _, block := range blocks {
		switch {
		case block.Text != nil:
			content = append(content, text(block.Text.Text))
		case block.ResourceLink != nil:
			content = append(content, text(link(block.ResourceLink.Uri)))
		case block.Image != nil && block.Image.Data != "":
			content = append(content, map[string]any{"type": "image", "source": map[string]any{
				"type": "base64", "data": block.Image.Data, "media_type": block.Image.MimeType,
			}})
		case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
			file := block.Resource.Resource.TextResourceContents
			content = append(content, text(link(file.Uri)))
			files = append(files, text("\n<context ref=\""+file.Uri+"\">\n"+file.Text+"\n</context>"))
		default:
			return nil, false
		}
	}
	return append(content, files...), len(content) > 0
}

func link(uri string) string {
	if !strings.HasPrefix(uri, "file://") && !strings.HasPrefix(uri, "zed://") {
		return uri
	}
	path := strings.TrimPrefix(uri, "file://")
	return "[@" + cmp.Or(path[strings.LastIndexByte(path, '/')+1:], path) + "](" + uri + ")"
}

var kinds = [][]byte{[]byte(`"type":"user"`), []byte(`"type":"attachment"`), []byte(`"type":"cost-state"`), []byte(`"subtype":"compact_boundary"`)}

func readRows(path string, from int64, visit func(row) bool) (int64, error) {
	file, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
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
