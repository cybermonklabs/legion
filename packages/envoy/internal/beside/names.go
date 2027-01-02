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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const namesKept = 7 * 24 * time.Hour

const givenKept = bus.KnownSessionBucketMaxAge

type names struct {
	file string
	log  *slog.Logger

	mu    sync.Mutex
	known map[string]string
	given map[string]bool
}

type named struct {
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Names []string  `json:"names"`
	Given []string  `json:"given,omitempty"`
}

func openNames(file string, log *slog.Logger) *names {
	n := &names{file: file, log: log, known: map[string]string{}, given: map[string]bool{}}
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
			break
		}
		var one named
		if json.Unmarshal(line, &one) != nil || time.Since(one.At) > one.kept() {
			continue
		}
		kept.Write(line)
		for _, name := range one.Names {
			n.known[name] = one.ID
		}
		for _, name := range one.Given {
			n.given[name] = true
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

func (one named) kept() time.Duration {
	if len(one.Given) > 0 {
		return givenKept
	}
	return namesKept
}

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
	if err := n.write(named{At: time.Now().UTC(), ID: id, Names: mine}, false); err != nil {
		n.log.Error("the names of a message are not on the disk; after a restart a second copy of it can show", "message", id, "error", err)
	}
	return id
}

func (n *names) isGiven(once string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_, given := n.given[once]
	return given
}

func (n *names) give(once, id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.given[once] {
		return
	}
	if n.file == "" {
		n.given[once] = true
		return
	}
	err := n.write(named{At: time.Now().UTC(), ID: id, Given: []string{once}}, true)
	n.given[once] = err == nil
	if err != nil {
		n.log.Error("that the agent has a message is not on the disk; after a restart another copy of it can show", "message", id, "error", err)
	}
}

func onceOf(e listenerwire.Envelope) string {
	var payload map[string]json.RawMessage
	var once string
	if json.Unmarshal([]byte(e.Payload), &payload) != nil || json.Unmarshal(payload["once"], &once) != nil || once == "" {
		return ""
	}
	text, _ := json.Marshal([]string{"once", e.Source, e.SourceSession, once})
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:16])
}

func (n *names) write(one named, synced bool) error {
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
	if synced {
		return errors.Join(err, file.Sync(), file.Close())
	}
	go func() {
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			n.log.Error("a crash of the machine can lose what is known of a message", "message", one.ID, "error", err)
		}
	}()
	return err
}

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
