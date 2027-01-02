package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/envoy/agenthost/abi"
)

const (
	sourcesSearch     = 50 * time.Millisecond
	searchChunk       = 1 << 20
	transcriptSuffix  = ".jsonl"
	keptSuffix        = ".envoy-sources.ndjson"
	sourcesMax        = 100
	sourceCharsMax    = 200
	sourcesNone       = "none"
	sourcesSessions   = "sessions"
	sourcesIncomplete = "incomplete"
)

var (
	cloudRow        = []byte(`"remoteSourced":true`)
	nativeSessionID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

type transcriptSearch struct {
	mu     sync.Mutex
	served cloudSearch
}

type cloudSearch struct {
	id         string
	transcript string
	inode      uint64
	read       int64
	found      bool
}

type keptSources struct {
	complete bool
	sessions []string
}

// Sources states from which other sessions the current Claude Code transcript comes, from the sources file SessionStart keeps beside it.
func (s *Sink) Sources(_ context.Context) ([]abi.Source, error) {
	l := s.link
	id := cmp.Or(l.sessionID(), l.namedSession(), l.options.SessionID)
	own := cmp.Or(l.options.EnvoySessionID, id)
	return []abi.Source{s.sources.stated(configDir(l.options.Getenv), id, own)}, nil
}

func configDir(getenv func(string) string) string {
	if configured := getenv("CLAUDE_CONFIG_DIR"); configured != "" {
		return configured
	}
	return filepath.Join(getenv("HOME"), ".claude")
}

func (t *transcriptSearch) stated(config, id, own string) abi.Source {
	t.mu.Lock()
	defer t.mu.Unlock()
	served := &t.served
	if served.id != id || served.transcript == "" || !exists(served.transcript) {
		found := served.id == id && served.found
		*served = cloudSearch{id: id, transcript: placeOf(config, id), found: found}
	}
	kept, known := readKept(served.transcript)
	complete := known && kept.complete
	if complete {
		complete = served.holdsNoCloudRow(time.Now().Add(sourcesSearch))
	}
	return transcriptSources(slices.DeleteFunc(kept.sessions, func(session string) bool { return session == own }), complete)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func keptFile(transcript string) string {
	return strings.TrimSuffix(transcript, transcriptSuffix) + keptSuffix
}

func placeOf(config, id string) string {
	if !nativeSessionID.MatchString(id) {
		return ""
	}
	projects := filepath.Join(config, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		return ""
	}
	var written, kept []string
	for _, entry := range entries {
		candidate := filepath.Join(projects, entry.Name(), id+transcriptSuffix)
		if exists(candidate) {
			written = append(written, candidate)
		} else if exists(keptFile(candidate)) {
			kept = append(kept, candidate)
		}
	}
	places := written
	if len(places) == 0 {
		places = kept
	}
	if len(places) != 1 {
		return ""
	}
	return places[0]
}

func readKept(transcript string) (keptSources, bool) {
	if transcript == "" {
		return keptSources{}, false
	}
	text, err := os.ReadFile(keptFile(transcript))
	if err != nil {
		return keptSources{}, false
	}
	lines := strings.Split(string(text), "\n")
	cutOff := lines[len(lines)-1] != ""
	lines = lines[:len(lines)-1]
	type start struct {
		Session  *string   `json:"session"`
		Complete *bool     `json:"complete"`
		Sources  *[]string `json:"sources"`
	}
	var starts []start
	for _, line := range lines {
		var s start
		if json.Unmarshal([]byte(line), &s) != nil || s.Session == nil || s.Complete == nil || s.Sources == nil {
			return keptSources{}, false
		}
		starts = append(starts, s)
	}
	if len(starts) == 0 {
		return keptSources{}, false
	}
	slices.Reverse(starts)
	kept := keptSources{complete: !cutOff}
	for _, s := range starts {
		kept.complete = kept.complete && *s.Complete
		kept.sessions = append(kept.sessions, *s.Session)
	}
	for _, s := range starts {
		kept.sessions = append(kept.sessions, *s.Sources...)
	}
	seen := map[string]bool{}
	kept.sessions = slices.DeleteFunc(kept.sessions, func(session string) bool {
		again := seen[session]
		seen[session] = true
		return again
	})
	return kept, true
}

func (t *cloudSearch) holdsNoCloudRow(deadline time.Time) bool {
	if t.found {
		return false
	}
	file, err := os.Open(t.transcript)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false
	}
	var inode uint64
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		inode = stat.Ino
	}
	size := info.Size()
	if inode != t.inode || size < t.read {
		t.read = 0
	}
	t.inode = inode
	for !t.found && t.read < size {
		if time.Now().After(deadline) {
			return false
		}
		from := max(0, t.read-int64(len(cloudRow))+1)
		chunk := make([]byte, min(searchChunk, size-from))
		n, err := file.ReadAt(chunk, from)
		if err != nil && !errors.Is(err, io.EOF) {
			return false
		}
		end := from + int64(n)
		if end <= t.read {
			return false
		}
		t.found = bytes.Contains(chunk[:n], cloudRow)
		t.read = end
	}
	return !t.found
}

func transcriptSources(nearestFirst []string, complete bool) abi.Source {
	sessions := []string{}
	whole := complete
	for _, id := range nearestFirst {
		if slices.Contains(sessions, id) {
			continue
		}
		if id == "" || len(utf16.Encode([]rune(id))) > sourceCharsMax || len(sessions) == sourcesMax {
			whole = false
			continue
		}
		sessions = append(sessions, id)
	}
	switch {
	case !whole:
		return abi.Source{Kind: sourcesIncomplete, Sessions: sessions}
	case len(sessions) == 0:
		return abi.Source{Kind: sourcesNone}
	}
	return abi.Source{Kind: sourcesSessions, Sessions: sessions}
}
