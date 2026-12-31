package codex

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
)

type row struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		ID      string `json:"id"`
		Role    string `json:"role"`
		Content []part `json:"content"`
		Passed  struct {
			Kinds []string `json:"content_item_kinds"`
		} `json:"internal_chat_message_metadata_passthrough"`
	} `json:"payload"`
}

type part struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Picture string `json:"image_url"`
}

// Shows reads each file of the conversation, because Codex begins a new one when a message is taken back.
func (c *Codex) Shows(id string, sought agentrun.Sought) (bool, error) {
	files, err := c.files(id)
	found := false
	for i := len(files) - 1; i >= 0 && !found && err == nil; i-- {
		_, err = rows.Read(files[i], 0, marks, func(line row) bool {
			found = line.is(sought)
			return !found
		})
	}
	return found, err
}

// Place looks only into the newest file and after its last compaction. The model can still see an older
// message, and the runner then gives it the whole message again.
func (c *Codex) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	files, err := c.files(id)
	if err != nil || len(files) == 0 {
		return agentrun.Place{}, err
	}
	var place agentrun.Place
	_, err = rows.Read(files[len(files)-1], 0, marks, func(line row) bool {
		switch {
		case line.Type == "compacted":
			place = agentrun.Place{}
		case line.is(sought):
			place = agentrun.Place{Row: line.Payload.ID}
		case place.Row != "" && line.isMessage():
			place.Later++
		}
		return true
	})
	return place, err
}

func (c *Codex) files(id string) ([]string, error) { return Files(c.settings.Home, id) }

const sessionsDir = "sessions"

// Files are the files of a conversation in the home of a Codex, the oldest first.
func Files(home, id string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(home, sessionsDir, "*", "*", "*", "rollout-*-"+id+"*.jsonl"))
	slices.Sort(files)
	return files, err
}

func bringConversation(settings Settings) error {
	if settings.ConversationFile == "" {
		return nil
	}
	if held, err := Files(settings.Home, settings.Conversation); err != nil || len(held) != 0 {
		return err
	}
	_, name, inside := strings.Cut(settings.ConversationFile, "/"+sessionsDir+"/")
	if !inside || !filepath.IsLocal(name) {
		return errors.New("it is not in the sessions of a home of Codex")
	}
	content, err := os.ReadFile(settings.ConversationFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	file := filepath.Join(settings.Home, sessionsDir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return os.WriteFile(file, content, 0o600)
}

func (r row) isMessage() bool {
	return r.Type == "response_item" && r.Payload.Role == "user" && len(r.Payload.Passed.Kinds) > 0 &&
		strings.HasPrefix(r.Payload.Passed.Kinds[0], "user.")
}

func (r row) is(sought agentrun.Sought) bool {
	switch {
	case !r.isMessage():
		return false
	case sought.ID != "":
		return r.Payload.ID == sought.ID
	case !sought.At(r.Timestamp):
		return false
	}
	want, held := written(sought.Blocks), r.Payload.Content
	if len(want) == 0 || len(held) < len(want) || len(held) > len(want) && !sought.More {
		return false
	}
	return slices.Equal(held[:len(want)], want)
}

func written(blocks []acp.ContentBlock) []part {
	content := make([]part, 0, len(blocks))
	for _, block := range blocks {
		switch {
		case block.Text != nil:
			content = append(content, part{Type: "input_text", Text: block.Text.Text})
		case block.ResourceLink != nil:
			content = append(content, part{Type: "input_text", Text: link(block.ResourceLink.Name, block.ResourceLink.Uri)})
		case block.Image != nil:
			content = append(content, picture(block.Image.MimeType, block.Image.Data))
		case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
			file := block.Resource.Resource.TextResourceContents
			content = append(content, part{Type: "input_text", Text: link("", file.Uri) + "\n<context ref=\"" + file.Uri + "\">\n" + file.Text + "\n</context>"})
		case block.Resource != nil && block.Resource.Resource.BlobResourceContents != nil && block.Resource.Resource.BlobResourceContents.MimeType != nil:
			file := block.Resource.Resource.BlobResourceContents
			content = append(content, picture(*file.MimeType, file.Blob))
		default:
			return nil
		}
	}
	return content
}

func picture(kind, data string) part {
	return part{Type: "input_image", Picture: "data:" + kind + ";base64," + data}
}

func link(name, uri string) string {
	path, isFile := strings.CutPrefix(uri, "file://")
	switch {
	case name != "":
		return "[@" + name + "](" + uri + ")"
	case isFile:
		return "[@" + path[strings.LastIndexByte(path, '/')+1:] + "](" + uri + ")"
	default:
		return uri
	}
}

var marks = []string{`"role":"user"`, `"type":"compacted"`}
