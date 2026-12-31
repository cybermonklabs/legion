package agentrun

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

type part struct {
	Message string `json:"message,omitempty"`
	Block   int    `json:"block,omitempty"`
}

// written is a line of the file of writers: who wrote the Blocks blocks from this one on, or all of them to the
// end of the row when Blocks is 0. A line without a Message says only that this one is saved.
type written struct {
	part
	Blocks   int       `json:"blocks,omitempty"`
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
	r.saved[line.Delivery] = true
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

// findWriters looks who wrote the messages that nobody had found when the last launcher ended, because the program
// sends the conversation again before anybody looks for them.
func (r *runner) findWriters(conversation string) {
	for _, id := range r.journal.Unproven(conversation) {
		message := r.journal.Message(id)
		if shown, there, _ := r.shows(id, conversation, message.Sent); there {
			line := r.partOf(shown, nil)
			line.Delivery, line.Actor, line.At = id, message.Actor, message.Went
			r.mu.Lock()
			r.remember(line)
			r.mu.Unlock()
		}
	}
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
