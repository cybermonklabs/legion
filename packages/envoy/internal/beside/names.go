package beside

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Envoy's stream holds no message for longer than this, so an older name meets no repeat.
const namesKept = 7 * 24 * time.Hour

// names knows the messages that were handed to the launcher by what Envoy calls them. The launcher
// knows a message by one ID, but Envoy can store one event two times: for two topics, or again for the
// next holder of a role. The copies share the event's ID or its key, and not always both.
type names struct {
	file string
	log  *slog.Logger

	mu      sync.Mutex
	known   map[string]string
	dropped map[string]bool
}

// named is a line of the file: the names of one message and its ID at the launcher, or that a stop
// dropped it.
type named struct {
	At      time.Time `json:"at"`
	ID      string    `json:"id"`
	Names   []string  `json:"names,omitempty"`
	Dropped bool      `json:"dropped,omitempty"`
}

// openNames reads the names of an earlier process, and drops the old ones from the file. Without a
// file, or with one that cannot be read, a repeat is found only by its own ID.
func openNames(file string, log *slog.Logger) *names {
	n := &names{file: file, log: log, known: map[string]string{}, dropped: map[string]bool{}}
	if file == "" {
		return n
	}
	data, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		log.Error("the names of earlier messages cannot be read", "error", err)
		return n
	}
	var kept bytes.Buffer
	for lines := bufio.NewReader(bytes.NewReader(data)); ; {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			break // The last line without its end was not written whole.
		}
		var one named
		if json.Unmarshal(line, &one) != nil || time.Since(one.At) > namesKept {
			continue
		}
		kept.Write(line)
		for _, name := range one.Names {
			n.known[name] = one.ID
		}
		if one.Dropped {
			n.dropped[one.ID] = true
		}
	}
	if kept.Len() == len(data) {
		return n
	}
	err = os.WriteFile(file+".new", kept.Bytes(), 0o600)
	if err == nil {
		err = os.Rename(file+".new", file)
	}
	if err != nil {
		log.Error("the old names of messages stay in the file", "error", err)
	}
	return n
}

// id is the message's ID at the launcher: that of the message that has one of its names already, or
// its own. New names are on the disk when id returns.
func (n *names) id(e listenerwire.Envelope, own string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	mine, id := namesOf(e), own
	for _, name := range mine {
		if known := n.known[name]; known != "" {
			id = known
			break
		}
	}
	mine = slices.DeleteFunc(mine, func(name string) bool { return n.known[name] != "" })
	if len(mine) == 0 {
		return id
	}
	for _, name := range mine {
		n.known[name] = id
	}
	if n.file == "" {
		return id
	}
	if err := n.write(named{At: time.Now().UTC(), ID: id, Names: mine}); err != nil {
		n.log.Error("the names of a message are not on the disk; after a restart a second copy of it can show", "message", id, "error", err)
	}
	return id
}

func (n *names) wasDropped(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.dropped[id]
}

func (n *names) drop(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.dropped[id] {
		return
	}
	n.dropped[id] = true
	if n.file == "" {
		return
	}
	if err := n.write(named{At: time.Now().UTC(), ID: id, Dropped: true}); err != nil {
		n.log.Error("a dropped message is not on the disk; after a restart it can start a turn", "message", id, "error", err)
	}
}

func (n *names) write(one named) error {
	line, err := json.Marshal(one)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(n.file), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(n.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	// The mail does not wait for a slow disk.
	go func() {
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			n.log.Error("a crash of the machine can lose what is known of a message", "message", one.ID, "error", err)
		}
	}()
	return err
}

// namesOf is the rule of the plugins (namesOf, packages/envoy-client/src/host/identity.ts): the event's
// ID, and its key where that key names one event. Both count within one source, and for a message of a
// session only with the same sender and the same words, because an agent chooses its own keys.
func namesOf(e listenerwire.Envelope) []string {
	of := []string{e.Source}
	if e.Source == "agent" || e.Source == "envoy" {
		of = []string{"session", e.SourceSession, firstOf(e.Payload, e.PayloadSummary)}
	}
	var all []string
	add := func(rule, value string) {
		text, _ := json.Marshal(append([]string{rule, value}, of...))
		sum := sha256.Sum256(text)
		all = append(all, hex.EncodeToString(sum[:16]))
	}
	if e.EventID != "" {
		add("event", e.EventID)
	}
	if e.DedupeKey != "" && contracts.DedupeKeyNamesTheUpstreamEvent(e) {
		add("key", e.DedupeKey)
	}
	return all
}
