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
	prompts map[string]bool
}

type row struct {
	Type      string    `json:"type"`
	Subtype   string    `json:"subtype"`
	ID        string    `json:"uuid"`
	Timestamp time.Time `json:"timestamp"`
	Hidden    bool      `json:"isMeta"`
	Sidechain bool      `json:"isSidechain"`
	Failed    bool      `json:"isApiErrorMessage"`
	Origin    origin    `json:"origin"`
	Cost      float64   `json:"totalCostUSD"`
	Message   struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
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
func (c *Claude) Shows(id string, sought agentrun.Sought) ([]agentrun.Place, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return nil, err
	}
	if sought.ID != "" {
		if took, err := c.took(path, sought.ID); !took || err != nil {
			return nil, err
		}
	}
	kinds := marks
	if sought.Seen {
		kinds = append(slices.Clone(marks), `"type":"assistant"`)
	}
	var places []agentrun.Place
	seen, answer := 0, ""
	_, err = rows.Read(path, 0, kinds, func(line row) bool {
		if line.answers() {
			if line.Message.ID == "" || line.Message.ID != answer {
				seen = len(places)
			}
			answer = line.Message.ID
			return true
		}
		prompt := line.prompt()
		if prompt == "" || sought.ID != "" && prompt != sought.ID {
			return true
		}
		held := line.places(sought)
		if len(held) == 0 && sought.ID != "" {
			held = []agentrun.Place{{Row: line.ID, Message: prompt}}
		}
		places = append(places, held...)
		return true
	})
	if sought.Seen {
		places = places[:seen]
	}
	return places, err
}

// answers says whether the row is an answer of the model, or a part of one: all parts have the same Message.ID. Claude
// Code writes rows of an assistant by itself too, when a request failed and when it loads a conversation after a death,
// with the model "<synthetic>".
func (r row) answers() bool {
	return r.Type == "assistant" && !r.Sidechain && !r.Failed && r.Message.Model != "<synthetic>"
}

// Place looks for the newest such row after the last compaction, because the model sees no older one.
func (c *Claude) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	path, err := c.path(id)
	if err != nil || path == "" {
		return agentrun.Place{}, err
	}
	var place agentrun.Place
	_, err = rows.Read(path, 0, marks, func(line row) bool {
		held := line.places(sought)
		switch {
		case line.Subtype == "compact_boundary":
			place = agentrun.Place{}
		case len(held) > 0:
			place = held[0]
		case sought.ID != "" && (line.ID == sought.ID || line.prompt() == sought.ID):
			place = agentrun.Place{Row: line.ID}
			place.Message, _ = line.message()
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
	read, err := rows.Read(path, c.kept.read, marks, func(line row) bool {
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

func (r row) places(sought agentrun.Sought) (places []agentrun.Place) {
	want, whole := written(sought.Blocks)
	if !whole || !sought.At(r.Timestamp) {
		return nil
	}
	place := agentrun.Place{Row: r.ID}
	place.Message, _ = r.message()
	held, before := r.content(), beforeAnother(want)
	for first := range len(held) - len(want) + 1 {
		end := first + len(want)
		if shown := held[first:end]; !slices.EqualFunc(shown, want, shows) && (end == len(held) || !slices.EqualFunc(shown, before, shows)) {
			continue
		}
		if len(held) > len(want) {
			place.Block, place.Blocks = first, len(want)
		}
		places = append(places, place)
	}
	return places
}

func shows(held, wanted any) bool {
	block, _ := held.(map[string]any)
	words, _ := block["text"].(string)
	return reflect.DeepEqual(held, wanted) || strings.HasPrefix(words, lostPicture) && reflect.DeepEqual(wanted, picture)
}

func beforeAnother(message []any) []any {
	last, _ := message[len(message)-1].(map[string]any)
	words, ends := last["text"].(string)
	if !ends {
		return message
	}
	return append(slices.Clone(message[:len(message)-1]), text(words+"\n"))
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

// lostPicture begins the text that Claude Code 2.1.355 writes in the place of a picture that it cannot use.
const lostPicture = "[Image could not be processed: "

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
