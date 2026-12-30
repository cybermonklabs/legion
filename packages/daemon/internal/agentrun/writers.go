package agentrun

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const updateUserMessage = "user_message_chunk"

type part struct {
	Message string `json:"message"`
	Block   int    `json:"block,omitempty"`
}

type written struct {
	part
	Blocks       int       `json:"blocks,omitempty"`
	Conversation string    `json:"conversation"`
	Delivery     string    `json:"delivery,omitempty"`
	Actor        string    `json:"actor,omitempty"`
	At           time.Time `json:"at,omitzero"`
}

func (r *runner) writersFile() string {
	return filepath.Join(filepath.Dir(r.settings.Journal), "writers.jsonl")
}

func (r *runner) readWriters() {
	r.writers = make(map[part]written)
	_, err := rows.Read(r.writersFile(), 0, []string{r.settings.Conversation}, func(line written) bool {
		if line.Conversation == r.settings.Conversation {
			r.writers[line.part] = line
		}
		return true
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.log.Error("the clients do not see who wrote the earlier messages", "error", err)
	}
}

func (r *runner) keepWriter(message written, sought Sought) {
	if backoff.Sleep(r.life, firstLook) != nil {
		return
	}
	place, err := r.program.Place(message.Conversation, sought)
	if err == nil && place.Message != "" {
		message.part, message.Blocks = part{place.Message, place.Block}, place.Blocks
		err = r.addWriter(message)
	}
	if err != nil {
		r.log.Error("after a new start the clients do not see who wrote a message", "message", message.Delivery, "error", err)
	}
}

func (r *runner) addWriter(message written) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if known, found := r.writers[message.part]; found && known.Delivery != message.Delivery {
		message.Delivery, message.Actor = "", ""
	}
	r.writers[message.part] = message
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(r.writersFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	return errors.Join(err, file.Close())
}

func (r *runner) again(update acpclient.Update) bool {
	if update.Typed == nil || update.Typed.Update.UserMessageChunk == nil || update.Typed.Update.UserMessageChunk.MessageId == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if id := string(*update.Typed.Update.UserMessageChunk.MessageId); id == r.played.Message {
		r.played.Block++
	} else {
		r.played = part{Message: id}
	}
	known := r.wrote(r.played)
	if r.session != nil || known.Delivery == "" {
		return false
	}
	r.hub.Again(update.Raw, acphub.Message{ID: known.Delivery, Actor: known.Actor}, known.At)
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
