package claudecode

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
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
	unread  []string // the prompts after which the model gave no answer yet
}

type row struct {
	Type      string    `json:"type"`
	Subtype   string    `json:"subtype"`
	ID        string    `json:"uuid"`
	Merged    []string  `json:"mergedSendUuids"`
	Timestamp time.Time `json:"timestamp"`
	Hidden    bool      `json:"isMeta"`
	Sidechain bool      `json:"isSidechain"`
	Failed    bool      `json:"isApiErrorMessage"`
	Stopped   bool      `json:"interruptedByCancel"`
	Origin    origin    `json:"origin"`
	Cost      float64   `json:"totalCostUSD"`
	Message   struct {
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

// Shows reads the file in which Claude Code keeps the conversation. A prompt has its ID in its row, and one that
// went into a running turn in the attachment. Of several prompts in one row, Claude Code 2.1.355 gives the row
// the ID of the last one, and the others stand in Merged, in their order.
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
	c.kept.read, err = rows.Read(path, c.kept.read, answers, func(line row) bool {
		if line.seen() {
			for _, prompt := range c.kept.unread {
				shown := c.kept.prompts[prompt]
				shown.Read = true
				c.kept.prompts[prompt] = shown
			}
			c.kept.unread = nil
		}
		last := line.prompt()
		if last == "" {
			return true
		}
		ids := append(slices.Clone(line.Merged), last)
		for i, prompt := range ids {
			c.kept.prompts[prompt] = agentrun.Shown{ID: prompt, Message: last, Blocks: line.loads(), After: ids[i+1:]}
		}
		c.kept.unread = append(c.kept.unread, ids...)
		return true
	})
	if err != nil {
		return agentrun.Shown{}, err
	}
	for _, prompt := range slices.Backward(sent) {
		if shown, there := c.kept.prompts[prompt]; there {
			if err := c.disk.Keep(path, prompt, maps.Keys(c.kept.prompts)); err != nil {
				return agentrun.Shown{}, err
			}
			return shown, nil
		}
	}
	return agentrun.Shown{}, nil
}

// seen says whether the model had each message before this row: it gave an answer after it, or a person stopped the
// request. Claude Code writes rows of an assistant by itself too, when a request failed and when it loads a
// conversation after a death, with the model "<synthetic>".
func (r row) seen() bool {
	return r.Type == "assistant" && !r.Sidechain && !r.Failed && r.Message.Model != "<synthetic>" || r.Stopped
}

// loads counts the blocks of the row that a load of the conversation sends: all but the content of a PDF. A load also
// leaves out some texts. In a row of one message they count, as in Size: it has the lines to the end of its row. When
// several messages share a row with such a text, nobody can tell where each of them begins, and loads gives 0.
func (r row) loads() int {
	count := 0
	for _, block := range r.content() {
		fields, _ := block.(map[string]any)
		text, _ := fields["text"].(string)
		switch {
		case fields["type"] == "document":
		case fields["type"] == "text" && len(r.Merged) > 0 && unspoken.MatchString(text):
			return 0
		default:
			count++
		}
	}
	return count
}

// unspoken finds a text that a load can leave out: a blank one, or one that begins with a tag of Claude Code's own.
var unspoken = regexp.MustCompile(`^[\s\v\p{Z}\x{feff}]*($|<(command-|local-command-|system-reminder>|task-notification>))`)

// Size counts the blocks of a message as loads does. The adapter makes two of a file, a link and its content, and a
// load leaves out the content of a PDF. A picture that has neither its data nor an address on the web never gets into
// the conversation.
func (*Claude) Size(blocks []acp.ContentBlock) int {
	size := 0
	for _, block := range blocks {
		switch {
		case block.Resource != nil && !isPDF(block.Resource):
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
	if !whole || !sought.At(r.Timestamp) {
		return false
	}
	held, before := r.content(), beforeAnother(want)
	for first := range len(held) - len(want) + 1 {
		end := first + len(want)
		if slices.EqualFunc(held[first:end], want, same) || end < len(held) && slices.EqualFunc(held[first:end], before, same) {
			return true
		}
	}
	return false
}

// same says whether a block of a row is this block of a message, or the text in the place of its picture.
func same(held, want any) bool {
	block, _ := held.(map[string]any)
	words, _ := block["text"].(string)
	return reflect.DeepEqual(held, want) || reflect.DeepEqual(want, picture) && strings.HasPrefix(words, lostPicture)
}

// beforeAnother gives the message as it is in a row that another one follows in.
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
			if block, _ := block.(map[string]any); block["type"] == "image" {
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

var (
	marks   = []string{`"type":"user"`, `"type":"attachment"`, `"type":"cost-state"`, `"subtype":"compact_boundary"`}
	answers = append(slices.Clone(marks), `"type":"assistant"`)
)
