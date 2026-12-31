package claudecode

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

type conversation struct {
	path    string
	read    int64
	prompts map[string]agentrun.Shown
}

type row struct {
	Type      string    `json:"type"`
	Subtype   string    `json:"subtype"`
	ID        string    `json:"uuid"`
	Merged    []string  `json:"mergedSendUuids"`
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

// Shows reads the file in which Claude Code keeps the conversation. A prompt has its ID in its row, and one that
// went into a running turn in the attachment. Of several prompts in one row, Claude Code 2.1.355 gives the row
// the ID of the last one, and the others stand in Merged, in their order. It writes the row after it began the
// request to the model.
func (c *Claude) Shows(id string, sent []string) (agentrun.Shown, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return agentrun.Shown{}, err
	}
	c.reading.Lock()
	defer c.reading.Unlock()
	if c.kept.path != path {
		c.kept = conversation{path: path, prompts: make(map[string]agentrun.Shown)}
	}
	c.kept.read, err = rows.Read(path, c.kept.read, marks, func(line row) bool {
		last := line.prompt()
		if last == "" {
			return true
		}
		ids := append(slices.Clone(line.Merged), last)
		for i, prompt := range ids {
			c.kept.prompts[prompt] = agentrun.Shown{ID: prompt, Message: last, Blocks: len(line.content()), After: ids[i+1:], Read: true}
		}
		return true
	})
	if err != nil {
		return agentrun.Shown{}, err
	}
	for _, prompt := range slices.Backward(sent) {
		if shown, there := c.kept.prompts[prompt]; there {
			return shown, nil
		}
	}
	return agentrun.Shown{}, nil
}

// Size counts two blocks for a file: the adapter makes a link and its content of it. It leaves out a picture
// that has neither its data nor an address on the web.
func (*Claude) Size(blocks []acp.ContentBlock) int {
	size := 0
	for _, block := range blocks {
		switch {
		case block.Resource != nil:
			size += 2
		case block.Image == nil || block.Image.Data != "" || block.Image.Uri != nil && strings.HasPrefix(*block.Image.Uri, "http"):
			size++
		}
	}
	return size
}

// Place looks for the newest row after the last compaction, because the model sees no older one.
func (c *Claude) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return agentrun.Place{}, err
	}
	var place agentrun.Place
	_, err = rows.Read(path, 0, marks, func(line row) bool {
		switch {
		case line.Subtype == "compact_boundary":
			place = agentrun.Place{}
		case line.is(sought):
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

func (c *Claude) cost(id string) (float64, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return 0, err
	}
	spent := 0.0
	_, err = rows.Read(path, 0, marks, func(line row) bool {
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
	if sought.ID != "" {
		return r.ID == sought.ID || r.prompt() == sought.ID
	}
	want, whole := written(sought.Blocks)
	return whole && sought.At(r.Timestamp) && reflect.DeepEqual(r.content(), want)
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
		for i, block := range content {
			if block, ok := block.(map[string]any); ok && block["type"] == "image" {
				content[i] = picture
			}
		}
		return content
	default:
		return nil
	}
}

var picture any = map[string]any{"type": "image"}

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
			content = append(content, picture)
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

var marks = []string{`"type":"user"`, `"type":"attachment"`, `"type":"cost-state"`, `"subtype":"compact_boundary"`}
