package agentrun

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

type part struct {
	Message string `json:"message,omitempty"`
	Block   int    `json:"block,omitempty"`
}

type written struct {
	part
	Blocks   int       `json:"blocks,omitempty"`
	Text     string    `json:"text,omitempty"`
	Ahead    int       `json:"ahead,omitempty"`
	Delivery string    `json:"delivery"`
	Actor    string    `json:"actor,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

func (r *runner) writersFile(conversation string) string {
	if strings.HasPrefix(conversation, "NEVER") && r.settings.Writers != nil && conversation != "" {
		return r.settings.Writers(conversation)
	}
	return filepath.Join(filepath.Dir(r.settings.Journal), "writers.jsonl")
}

func (r *runner) heldConversation() string {
	held, _ := r.journal.Conversation()
	return held.ID
}

func (r *runner) readWriters() {
	var files []string
	for _, conversation := range []string{"", r.heldConversation(), r.settings.Conversation} {
		if file := r.writersFile(conversation); !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	for _, file := range files {
		_, err := rows.Read(file, 0, []string{`"delivery"`}, func(line written) bool {
			r.remember(line)
			return true
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			r.log.Error("the clients do not see who wrote the earlier messages", "file", file, "error", err)
		}
	}
}

func (r *runner) remember(line written) {
	if line.Text != "" {
		r.texts[line.Message] = line
		return
	}
	r.saved[line.Delivery] = true
	if line.Message != "" {
		r.writers[line.part] = line
	}
}

func (r *runner) claim(conversation string, line written) error {
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	path := r.writersFile(conversation)
	if path != r.writersFile("") {
		if err := rolefile.MakeDirectories(filepath.Dir(path), 0o700); err != nil {
			return err
		}
	}
	file, err := rolefile.OpenFile(path, unix.O_APPEND|unix.O_CREAT|unix.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString("\n" + string(data) + "\n")
	if err = errors.Join(err, file.Sync(), file.Close()); err == nil {
		r.remember(line)
	}
	return err
}

func (r *runner) sends(id string, note, blocks []acp.ContentBlock) {
	if !r.program.Joins() {
		return
	}
	line := written{part: part{Message: id}, Text: digest(Joined(append(slices.Clone(note), blocks...)))}
	if len(note) > 0 {
		line.Ahead = len(Joined(note))
	}
	if err := r.claim(r.heldConversation(), line); err != nil {
		r.log.Error("after a new start the clients do not see who wrote a message", "sent", id, "error", err)
	}
}

// Joined gives the one text that a program whose Joins is true makes of the texts of a request.
func Joined(blocks []acp.ContentBlock) string {
	var texts []string
	for _, block := range blocks {
		switch {
		case block.Text != nil:
			texts = append(texts, block.Text.Text)
		case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
			texts = append(texts, block.Resource.Resource.TextResourceContents.Text)
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n\n"))
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (r *runner) findWriters(conversation string) {
	for _, id := range r.journal.Unproven(conversation) {
		message := r.journal.Message(id)
		if shown, there, _ := r.shows(id, conversation, message.Sent); there {
			r.mu.Lock()
			line := r.partOf(shown, nil)
			line.Delivery, line.Actor, line.At = id, message.Actor, message.Went
			r.remember(line)
			r.readShellsIn(message.Turn)
			r.mu.Unlock()
		}
	}
}

func (r *runner) again(update acpclient.Update) bool {
	behind := r.sentBehind(update)
	r.mu.Lock()
	defer r.mu.Unlock()
	_, renames := r.program.(Renamer)
	message := messageOf(update)
	waits := renames && r.session == nil && message != "" && sentAs(*update.Typed, "") == message
	if !waits || len(r.unnamed) > 0 && message != messageOf(r.unnamed[0]) {
		r.playUnnamed(behind)
	}
	if waits {
		r.unnamed = append(r.unnamed, update)
		return true
	}
	return r.playAgain(update, "")
}

func (r *runner) sentBehind(update acpclient.Update) string {
	program, renames := r.program.(Renamer)
	if !renames || update.Kind != legionacp.UpdateCursor {
		return ""
	}
	var line struct {
		Update struct {
			Cursor string `json:"cursorId"`
			Anchor struct {
				Message string `json:"messageId"`
			} `json:"anchor"`
		} `json:"update"`
	}
	if err := json.Unmarshal(update.Raw, &line); err != nil {
		return ""
	}
	r.mu.Lock()
	known := len(r.unnamed) > 0 && line.Update.Anchor.Message == messageOf(r.unnamed[0])
	r.mu.Unlock()
	if !known {
		return ""
	}
	if r.sentAt == nil {
		r.sentAt = map[string]string{}
		if sentAt, err := program.SentAt(r.settings.Conversation); err != nil {
			r.log.Error("the clients do not see who wrote the earlier messages", "error", err)
		} else {
			maps.Copy(r.sentAt, sentAt)
		}
	}
	return r.sentAt[line.Update.Cursor]
}

func (r *runner) playUnnamed(behind string) {
	for _, update := range r.unnamed {
		if !r.playAgain(update, behind) {
			r.hub.Update(update.Raw)
		}
	}
	r.unnamed = nil
}

func messageOf(update acpclient.Update) string {
	if update.Typed == nil || update.Typed.Update.UserMessageChunk == nil || update.Typed.Update.UserMessageChunk.MessageId == nil {
		return ""
	}
	return string(*update.Typed.Update.UserMessageChunk.MessageId)
}

func (r *runner) playAgain(update acpclient.Update, behind string) bool {
	if messageOf(update) == "" {
		return false
	}
	if id := sentAs(*update.Typed, behind); id == r.played.Message {
		r.played.Block++
	} else {
		r.played = part{Message: id}
	}
	if r.session != nil {
		return false
	}
	if !r.program.Joins() || r.played.Block > 0 {
		return r.play(update.Raw)
	}
	text := Joined([]acp.ContentBlock{update.Typed.Update.UserMessageChunk.Content})
	sent := r.texts[r.played.Message]
	if digest(text) != sent.Text || sent.Ahead < 0 || sent.Ahead > len(text) {
		r.played = part{}
		return false
	}
	if sent.Ahead == 0 {
		return r.play(update.Raw)
	}
	r.playText(*update.Typed, text[:sent.Ahead])
	if message := strings.TrimPrefix(text[sent.Ahead:], "\n\n"); message != "" {
		r.played.Block++
		r.playText(*update.Typed, message)
	}
	return true
}

func sentAs(again acp.SessionNotification, behind string) string {
	var id string
	if again.Meta.Get(legionacp.KeyMessageID, &id) == nil && id != "" {
		return id
	}
	return cmp.Or(behind, string(*again.Update.UserMessageChunk.MessageId))
}

func (r *runner) playText(again acp.SessionNotification, text string) {
	chunk := *again.Update.UserMessageChunk
	chunk.Content = acp.TextBlock(text)
	again.Update.UserMessageChunk = &chunk
	if params := r.encoded(again); !r.play(params) {
		r.hub.Update(params)
	}
}

func (r *runner) play(params json.RawMessage) bool {
	known := r.wrote(r.played)
	if known.Delivery == "" {
		return false
	}
	r.hub.Again(params, acphub.Message{ID: known.Delivery, Actor: known.Actor}, known.At)
	return true
}

func (r *runner) wrote(played part) written {
	for first := played; first.Block >= 0; first.Block-- {
		known, found := r.writers[first]
		if found && (known.Blocks == 0 || played.Block < first.Block+known.Blocks) {
			return known
		}
	}
	return written{}
}
