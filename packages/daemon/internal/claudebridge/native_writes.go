package claudebridge

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// nativeSnapshot is what one read of the native transcript found (nativeWrites): the user UUIDs
// it records, or why it could not be read.
type nativeSnapshot struct {
	written map[string]struct{}
	err     error
}

// readNative starts the one read of this session's native transcript, apart from the loop, which
// takes its snapshot from reading (reconciled). A transcript is as long as its session, and even
// its open can wait, so the loop waits on it no more than on any other input, and Run ends
// without it: the read's goroutine is never waited for, and its one send cannot block.
func (b *bridge) readNative() {
	read := make(chan nativeSnapshot, 1)
	b.reading = read
	cfg := b.cfg
	go func() {
		written, err := cfg.nativeWrites()
		read <- nativeSnapshot{written: written, err: err}
	}()
}

// reconciled takes the snapshot of the read readNative started. Every queued delivery with a
// native UUID waited for it, and each is answered as deliver answers one once a snapshot is
// loaded, in the order they came, or else keeps its place in the queue. No UUID was echoed
// meanwhile, since no delivery with one is sent before a snapshot loads (sendable), so the snapshot
// is all the evidence there is. A failed read proves nothing: each of them is refused, no snapshot
// loads, and the next delivery with a UUID reads the transcript again. The stops whose turns
// ended while their withdrawals waited for the read are settled next, in order, each unless its
// bound passed first, and then the queue goes on.
func (b *bridge) reconciled(snapshot nativeSnapshot) {
	b.reading = nil
	if snapshot.err == nil {
		b.native = snapshot.written
	}
	kept := b.queue[:0]
	for _, d := range b.queue {
		switch {
		case d.uuid == "":
		case snapshot.err != nil:
			d.respond(fmt.Errorf("cannot reconcile this delivery with the native transcript: %w", snapshot.err))
			continue
		case b.answeredNatively(d, kept):
			continue
		}
		kept = append(kept, d)
	}
	clear(b.queue[len(kept):])
	b.queue = kept
	settling := b.settling
	b.settling = nil
	for _, p := range settling {
		select {
		case <-p.bound:
			b.abandonStop(p, "not_taken", nil)
		default:
			b.settleStop(p)
		}
	}
	b.startQueued()
}

// answeredNatively answers d, a delivery with a native UUID, where the loaded snapshot already
// settles it: the transcript, or an echo since, records its user row, or a delivery of that UUID
// waits ahead of it in earlier or for its echo in taking. It reports whether it answered d.
func (b *bridge) answeredNatively(d delivery, earlier []delivery) bool {
	same := func(other delivery) bool { return other.uuid == d.uuid }
	_, written := b.native[d.uuid]
	switch {
	case written:
		d.respond(nil)
	case slices.ContainsFunc(earlier, same):
		d.respond(errors.New("this native turn is already waiting for Claude Code"))
	case slices.ContainsFunc(b.taking, same):
		d.respond(errors.New("this native turn is awaiting Claude Code's write acknowledgement"))
	default:
		return false
	}
	return true
}

// nativeWrites reads only this session's native user UUIDs, from its transcript in each project
// directory, a link to a directory included, as Claude Code's own lookup reads them
// (packages/claude-envoy's readClaudeProject). A regular file, and a link to one, is no project.
// Neither the plugin's handled markers nor matching text prove that Claude wrote a turn. A failed
// read cannot prove an existing write.
func (cfg Config) nativeWrites() (map[string]struct{}, error) {
	written := make(map[string]struct{})
	if cfg.SessionID == "" || filepath.Base(cfg.SessionID) != cfg.SessionID {
		return nil, errors.New("the native transcript needs this session's id")
	}
	config := envValue(cfg.Env, "CLAUDE_CONFIG_DIR")
	if config == "" {
		home := envValue(cfg.Env, "HOME")
		if home == "" {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return nil, err
			}
		}
		config = filepath.Join(home, ".claude")
	}
	projects := filepath.Join(config, "projects")
	entries, err := os.ReadDir(projects)
	if errors.Is(err, os.ErrNotExist) {
		return written, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		link := entry.Type()&os.ModeSymlink != 0
		if !entry.IsDir() && !link {
			continue
		}
		project := filepath.Join(projects, entry.Name())
		file, err := os.Open(filepath.Join(project, cfg.SessionID+".jsonl"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if link && errors.Is(err, syscall.ENOTDIR) {
			if info, statErr := os.Stat(project); statErr == nil && info.Mode().IsRegular() {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		err = readNativeWrites(file, written)
		closeErr := file.Close()
		if err != nil {
			return nil, fmt.Errorf("read native user UUIDs: %w", err)
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	return written, nil
}

func readNativeWrites(source io.Reader, written map[string]struct{}) error {
	reader := bufio.NewReader(source)
	for {
		line, err := reader.ReadBytes('\n')
		// Claude may still be appending the last row. Only newline-terminated rows are evidence.
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var row struct {
			Type    string `json:"type"`
			UUID    string `json:"uuid"`
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		if row.Type == "user" && row.Message.Role == "user" && row.UUID != "" {
			written[row.UUID] = struct{}{}
		}
	}
}
