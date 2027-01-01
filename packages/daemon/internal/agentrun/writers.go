package agentrun

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/acphub"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/rows"
	"github.com/cybermonklabs/legion/packages/daemon/internal/backoff"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
	"golang.org/x/sys/unix"
)

type part struct {
	Message string
	Block   int
}

type written struct {
	Place
	Delivery string    `json:"delivery"`
	Actor    string    `json:"actor,omitempty"`
	Unsure   bool      `json:"unsure,omitempty"`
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
	if line.Row != "" {
		r.claims[line.Row] = append(slices.DeleteFunc(r.claims[line.Row], func(other written) bool { return other.Block == line.Block }), line)
	}
	if line.Message != "" {
		r.writers[part{line.Message, line.Block}] = line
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

func (r *runner) unclaimed(id string, place Place) bool {
	return !slices.ContainsFunc(r.claims[place.Row], func(line written) bool { return line.Delivery != id && line.touches(place) })
}

func (r *runner) nameRow(conversation string, line written) {
	var err error
	for wait, looks := firstLook, 0; looks < missedLooks; wait, looks = 2*wait, looks+1 {
		if backoff.Sleep(r.life, wait) != nil {
			return
		}
		var places []Place
		if places, err = r.program.Shows(conversation, Sought{ID: line.Row}); err != nil || len(places) == 0 || places[0].Message == "" {
			continue
		}
		line.Message = places[0].Message
		r.mu.Lock()
		err = r.claim(line)
		r.mu.Unlock()
		if err == nil {
			return
		}
	}
	r.log.Error("after a new start the clients do not see who wrote a message", "message", line.Delivery, "error", err)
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
	if r.session != nil || known.Delivery == "" || known.Unsure {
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
