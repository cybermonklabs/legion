package beside

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/envoy/nativeclient"
)

const handledKept = 7 * 24 * time.Hour

type handled struct {
	file string
	log  *slog.Logger

	mu    sync.Mutex
	known map[string]handledLine
	torn  bool
	save  func(HandledRecord) error
}

// HandledRecord is the durable outcome of a message or notice delivered to a host.
type HandledRecord struct {
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Never bool      `json:"never,omitempty"`
}

type handledLine = HandledRecord

func (s Settings) handledFile() string {
	switch {
	case s.StateDir == "":
		return ""
	case s.Harness != nil:
		return filepath.Join(s.StateDir, "envoy-handled-"+s.Harness.Session+".jsonl")
	}
	return filepath.Join(s.StateDir, "envoy-handled.jsonl")
}

func openHandled(file string, log *slog.Logger) (*handled, error) {
	h := &handled{file: file, log: log, known: map[string]handledLine{}}
	if file == "" {
		return h, nil
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return nil, err
	}
	var kept bytes.Buffer
	for line := range bytes.Lines(data) {
		var one handledLine
		if json.Unmarshal(line, &one) != nil || one.ID == "" || !one.Never && time.Since(one.At) > handledKept {
			continue
		}
		kept.Write(append(bytes.TrimRight(line, "\n"), '\n'))
		h.known[one.ID] = one
	}
	if bytes.Equal(kept.Bytes(), data) {
		return h, nil
	}
	if err := writeDurably(file, kept.Bytes()); err != nil {
		log.Error("the old lines of the record of messages stay in the file", "error", err)
		h.torn = true
	}
	return h, nil
}

func (h *handled) answer(id string) (answer nativeclient.Answer, is bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	one, is := h.known[id]
	if one.Never {
		return nativeclient.Never, is
	}
	return nativeclient.Handled, is
}

func (h *handled) add(id string, never bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, is := h.known[id]; is {
		return nil
	}
	one := handledLine{At: time.Now().UTC(), ID: id, Never: never}
	if h.save != nil {
		if err := h.save(one); err != nil {
			return err
		}
	}
	if h.file != "" {
		line, err := json.Marshal(one)
		if err != nil {
			return err
		}
		if h.torn {
			line = append([]byte("\n"), line...)
		}
		err = appendDurably(h.file, append(line, '\n'))
		if h.torn = err != nil; err != nil {
			return err
		}
	}
	h.known[id] = one
	return nil
}

func writeDurably(file string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	next, err := os.OpenFile(file+".new", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = next.Write(data)
	if err := errors.Join(err, next.Sync(), next.Close()); err != nil {
		return err
	}
	if err := os.Rename(file+".new", file); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(file))
}

func appendDurably(file string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	_, err := os.Stat(file)
	isNew := errors.Is(err, os.ErrNotExist)
	end, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = end.Write(line)
	if err := errors.Join(err, end.Sync(), end.Close()); err != nil || !isNew {
		return err
	}
	return syncDirectory(filepath.Dir(file))
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
