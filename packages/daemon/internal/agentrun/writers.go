package agentrun

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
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
	Ahead    int       `json:"ahead,omitempty"`
	Delivery string    `json:"delivery"`
	Actor    string    `json:"actor,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

func (r *runner) writersFile() string {
	return filepath.Join(filepath.Dir(r.settings.Journal), "writers.jsonl")
}

func (r *runner) readWriters() {
	_, err := rows.Read(r.writersFile(), 0, []string{`"delivery"`}, func(line written) bool {
		r.remember(line)
		return true
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.log.Error("the clients do not see who wrote the earlier messages", "error", err)
	}
}

func (r *runner) remember(line written) {
	if line.Delivery != "" {
		r.saved[line.Delivery] = true
	}
	if line.Message != "" {
		r.writers[line.part] = line
	}
}

func (r *runner) claim(line written) error {
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	file, err := rolefile.OpenFile(r.writersFile(), unix.O_APPEND|unix.O_CREAT|unix.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString("\n" + string(data) + "\n")
	if err = errors.Join(err, file.Sync(), file.Close()); err == nil {
		r.remember(line)
	}
	return err
}

func (r *runner) joinsNote(t *turn, note string) {
	if !r.program.Joins() {
		return
	}
	line := written{part: part{Message: t.id}, Blocks: 1, Ahead: len(note)}
	if err := r.claim(line); err != nil {
		r.remember(line)
		r.log.Error("after a new start the clients do not see who wrote the message behind a note of the launcher", "turn", t.id, "error", err)
	}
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
	sent := r.sentBefore(update)
	r.mu.Lock()
	defer r.mu.Unlock()
	_, renames := r.program.(Renamer)
	message := messageOf(update)
	waits := renames && r.session == nil && message != "" && sentAs(*update.Typed, "") == message
	if !waits || len(r.unnamed) > 0 && message != messageOf(r.unnamed[0]) {
		r.playUnnamed(sent)
	}
	if waits {
		r.unnamed = append(r.unnamed, update)
		return true
	}
	return r.playAgain(update, "")
}

func (r *runner) sentBefore(update acpclient.Update) string {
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
	behind := len(r.unnamed) > 0 && line.Update.Anchor.Message == messageOf(r.unnamed[0])
	r.mu.Unlock()
	if !behind {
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

func (r *runner) playUnnamed(sent string) {
	for _, update := range r.unnamed {
		if !r.playAgain(update, sent) {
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

func (r *runner) playAgain(update acpclient.Update, sent string) bool {
	if messageOf(update) == "" {
		return false
	}
	if id := sentAs(*update.Typed, sent); id == r.played.Message {
		r.played.Block++
	} else {
		r.played = part{Message: id}
	}
	if r.session != nil {
		return false
	}
	ahead := r.writers[part{Message: r.played.Message}].Ahead
	if ahead == 0 || r.played.Block > 0 {
		return r.play(update.Raw)
	}
	note, message, joined := parted(update.Typed.Update.UserMessageChunk.Content, ahead)
	if !joined {
		return false
	}
	r.playText(*update.Typed, note)
	if message != "" {
		r.played.Block++
		r.playText(*update.Typed, message)
	}
	return true
}

func parted(content acp.ContentBlock, ahead int) (note, message string, joined bool) {
	if content.Text == nil || len(content.Text.Text) < ahead {
		return "", "", false
	}
	note, message = content.Text.Text[:ahead], content.Text.Text[ahead:]
	if message == "" {
		return note, "", true
	}
	message, joined = strings.CutPrefix(message, "\n\n")
	return note, message, joined
}

func sentAs(again acp.SessionNotification, sent string) string {
	var id string
	if again.Meta.Get(legionacp.KeyMessageID, &id) == nil && id != "" {
		return id
	}
	return cmp.Or(sent, string(*again.Update.UserMessageChunk.MessageId))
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
