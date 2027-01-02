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

const namesKept = 7 * 24 * time.Hour

type names struct {
	file    string
	log     *slog.Logger
	durable bool

	mu    sync.Mutex
	known map[string]string
	torn  bool
}

type named struct {
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Names []string  `json:"names"`
}

func openNames(file string, log *slog.Logger) *names {
	n := &names{file: file, log: log, known: map[string]string{}}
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
		if json.Unmarshal(line, &one) != nil || time.Since(one.At) > namesKept {
			continue
		}
		kept.Write(line)
		for _, name := range one.Names {
			n.known[name] = one.ID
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
		n.torn = true
	}
	return n
}

func (n *names) id(e listenerwire.Envelope, own string) (string, error) {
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
		return id, nil
	}
	for _, name := range mine {
		n.known[name] = id
	}
	if n.file == "" {
		return id, nil
	}
	err := n.write(named{At: time.Now().UTC(), ID: id, Names: mine})
	if err != nil {
		n.log.Error("the names of a message are not on the disk; after a restart a second copy of it can show", "message", id, "error", err)
	}
	if err != nil && n.durable {
		for _, name := range mine {
			delete(n.known, name)
		}
	}
	return id, err
}

func (n *names) write(one named) error {
	line, err := json.Marshal(one)
	if err != nil {
		return err
	}
	if n.torn {
		line = append([]byte("\n"), line...)
	}
	err = n.append(append(line, '\n'), one.ID)
	n.torn = err != nil
	return err
}

func (n *names) append(line []byte, id string) error {
	if n.durable {
		return appendDurably(n.file, line)
	}
	if err := os.MkdirAll(filepath.Dir(n.file), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(n.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(line)
	go func() {
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			n.log.Error("a crash of the machine can lose what is known of a message", "message", id, "error", err)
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
