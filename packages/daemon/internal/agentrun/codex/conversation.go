package codex

import (
	"errors"
	"maps"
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
		Type    string `json:"type"`
		ID      string `json:"id"`
		Author  string `json:"author"`
		Role    string `json:"role"`
		Content []part `json:"content"`
		Passed  struct {
			Kinds []string `json:"content_item_kinds"`
		} `json:"internal_chat_message_metadata_passthrough"`
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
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
// message, and the runner then gives it the whole message again. When Codex sends the conversation again,
// it names a message by the ID of the item in the row after the message's own.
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
			place = line.place(sought)
		case place.Row != "" && place.Message == "" && place.Later == 0 && line.Payload.Item.ID != "":
			place.Message = line.Payload.Item.ID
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
	return begins(held, want, sought.More) || r.noted() && begins(held[1:], want, sought.More)
}

func (r row) noted() bool {
	return len(r.Payload.Content) > 0 && strings.HasPrefix(r.Payload.Content[0].Text, agentrun.StoppedNote)
}

func (r row) place(sought agentrun.Sought) agentrun.Place {
	place, want := agentrun.Place{Row: r.Payload.ID}, written(sought.Blocks)
	if len(want) > 0 && len(r.Payload.Content) > len(want) {
		place.Blocks = len(want)
		if r.noted() && !begins(r.Payload.Content, want, true) {
			place.Block = 1
		}
	}
	return place
}

func begins(held, want []part, more bool) bool {
	return len(want) > 0 && (len(held) == len(want) || more && len(held) > len(want)) && slices.Equal(held[:len(want)], want)
}

// knows says whether the model has this many results of a subagent from after since, as the agent's own
// files show it. Codex puts such a result into the conversation as a row whose author is the subagent's path,
// which the first row of the subagent's own file gives. The row alone does not say that the model saw it: at
// the end of a turn, Codex writes what waits and asks the model nothing more. An answer after the row does
// say it, and so does a person's stop after it, because the next request then has the row too.
func (c *Codex) knows(agent, thread string, since time.Time, ends int) bool {
	own, err := c.files(thread)
	if err != nil || len(own) == 0 {
		return false
	}
	type head struct {
		Payload struct {
			Path string `json:"agent_path"`
		} `json:"payload"`
	}
	var path string
	_, err = rows.Read(own[0], 0, []string{`"type":"session_meta"`}, func(first head) bool {
		path = first.Payload.Path
		return false
	})
	if err != nil || path == "" {
		return false
	}
	files, err := c.files(agent)
	waiting, seen := make(map[string]bool), make(map[string]bool)
	for _, file := range files {
		if err != nil {
			return false
		}
		_, err = rows.Read(file, 0, results, func(line row) bool {
			switch {
			case line.Type == "token_usage_record", line.Payload.Type == "turn_aborted":
				maps.Copy(seen, waiting)
			case line.Payload.Type == "agent_message" && line.Payload.Author == path && line.Timestamp.After(since) &&
				len(line.Payload.Content) > 0 && strings.HasPrefix(line.Payload.Content[0].Text, "Message Type: FINAL_ANSWER"):
				waiting[line.Payload.ID] = true
			}
			return true
		})
	}
	return err == nil && len(seen) >= ends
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

var (
	marks   = []string{`"role":"user"`, `"type":"compacted"`, `"type":"UserMessage"`}
	results = []string{`"type":"agent_message"`, `"type":"token_usage_record"`, `"type":"turn_aborted"`}
)
