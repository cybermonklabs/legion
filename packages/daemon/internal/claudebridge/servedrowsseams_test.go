//go:build linux && e2e

package claudebridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

// servedSeams is the bridge side of the served rows' seam rows (scripts/e2e/claude-served-rows.ts):
// it wires five of Config's test seams to a control socket the driver drives, for the local
// faults no release bridge can be given from outside: journalFile, whose syncs of the journal's
// local file (and of a rewrite's new file, apart) it fails or holds; syncTranscript, whose fsyncs
// of the native transcript it fails or holds; rewriteEvery, which makes the journal rewrite
// itself every SERVED_ROWS_REWRITE_EVERY appends; journalReady, which gives it the journal, so
// that holding the rewrite seam also starts a rewrite; and answeringStop, which it holds while the
// answer seam is held, so a stop's answer waits until the driver lets it go or kills the bridge.
// Each act goes to seams.jsonl in its directory.
type servedSeams struct {
	dir     string
	mu      sync.Mutex
	log     *os.File
	mode    map[string]string
	free    map[string]chan struct{}
	journal *Journal
}

func (s *servedSeams) event(kind string, fields map[string]any) {
	fields["event"], fields["at_ms"] = kind, time.Now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = json.NewEncoder(s.log).Encode(fields)
}

// wait is what a sync of the seam `seam` meets: nil to go on, an error to fail with, or a wait
// until the driver sets the seam's mode back to pass.
func (s *servedSeams) wait(seam, file string) error {
	s.mu.Lock()
	mode, free := s.mode[seam], s.free[seam]
	s.mu.Unlock()
	switch mode {
	case "fail":
		s.event("sync_failed", map[string]any{"seam": seam, "file": file})
		return errors.New("served rows seam: the sync fails")
	case "hold":
		s.event("sync_held", map[string]any{"seam": seam, "file": file})
		<-free
		s.event("sync_released", map[string]any{"seam": seam, "file": file})
	}
	return nil
}

// hold is what a stop's answer meets: while the driver holds the seam `seam`, a wait until it sets
// the seam back to pass.
func (s *servedSeams) hold(seam string) {
	s.mu.Lock()
	mode, free := s.mode[seam], s.free[seam]
	s.mu.Unlock()
	if mode != "hold" {
		return
	}
	s.event("held", map[string]any{"seam": seam})
	<-free
	s.event("released", map[string]any{"seam": seam})
}

// control serves one request: {"seam": "journal"|"rewrite"|"transcript"|"answer", "mode": "pass"|"fail"|"hold"}.
// A request that holds the rewrite seam also starts a rewrite of the journal (rewrite).
func (s *servedSeams) control(conn net.Conn) {
	defer conn.Close()
	var req struct{ Seam, Mode string }
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	s.mu.Lock()
	was := s.mode[req.Seam]
	s.mode[req.Seam] = req.Mode
	if was == "hold" && req.Mode != "hold" {
		close(s.free[req.Seam])
	}
	if req.Mode == "hold" && was != "hold" {
		s.free[req.Seam] = make(chan struct{})
	}
	journal := s.journal
	s.mu.Unlock()
	s.event("mode", map[string]any{"seam": req.Seam, "mode": req.Mode, "was": was})
	if req.Seam == "rewrite" && req.Mode == "hold" && was != "hold" {
		s.rewrite(journal)
	}
	_ = json.NewEncoder(conn).Encode(map[string]any{"ok": true})
}

// rewrite starts a rewrite of the journal now, with the bridge's own holds, so a row that holds
// the rewrite seam meets a rewrite in progress at a moment it chooses: the journal's own rewrites
// wait for a count of appends no row can time against a press. Unlike those, it records no read
// of the transcript first, a record only a later start of the bridge reads, and no row that holds
// this seam starts the session's bridge again.
func (s *servedSeams) rewrite(j *Journal) {
	if j == nil {
		s.event("rewrite_refused", map[string]any{"error": "the bridge has no open journal"})
		return
	}
	s.event("rewrite_started", map[string]any{})
	go func() {
		err := j.Rewrite(j.holds)
		s.event("rewrite_ended", map[string]any{"error": fmt.Sprint(err)})
	}()
}

type servedFile struct {
	*os.File
	seams *servedSeams
	seam  string
}

func (f *servedFile) Sync() error {
	// A rewrite renames its new file over the journal and appends to that same handle from then
	// on, so its syncs are the journal's once the rewrite's path no longer names this file.
	if f.seam == "rewrite" {
		mine, err := f.File.Stat()
		named, nameErr := os.Stat(f.Name())
		if err == nil && (nameErr != nil || !os.SameFile(mine, named)) {
			f.seam = "journal"
		}
	}
	if err := f.seams.wait(f.seam, f.Name()); err != nil {
		return err
	}
	return f.seams.timed(f.seam, f.Name(), f.File.Sync)
}

// timed runs sync, a sync the seam let through, and records how long it took, which the Clock
// row reports as a diagnosis.
func (s *servedSeams) timed(seam, file string, sync func() error) error {
	began := time.Now()
	err := sync()
	s.event("synced", map[string]any{"seam": seam, "file": file, "us": time.Since(began).Microseconds(), "failed": err != nil})
	return err
}

// servedBearer presents the token DISPATCH_TOKEN_FILE names, read again for every request, as
// `legion claude-bridge` does under tmux and in a pod with no broker (cmd/legion's
// heldBearerTransport).
type servedBearer struct{ file string }

func (t servedBearer) RoundTrip(request *http.Request) (*http.Response, error) {
	data, err := os.ReadFile(t.file)
	if err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, err
	}
	presented := request.Clone(request.Context())
	presented.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(data)))
	return http.DefaultTransport.RoundTrip(presented)
}

// TestServedRowsSeamBridge runs the bridge as `legion claude-bridge` does, over the claude command
// line SERVED_ROWS_ARGV names (JSON), with the journal's store and held reports as the command
// gives them, and the seams above on a control socket in SERVED_ROWS_SEAMS. SERVED_ROWS_MANAGED_DIR,
// where set, is where the bridge reads managed settings, since the account that runs the rows
// cannot write /etc/claude-code. Run by hand, it skips.
func TestServedRowsSeamBridge(t *testing.T) {
	dir := os.Getenv("SERVED_ROWS_SEAMS")
	if dir == "" {
		t.Skip("runs only as a served rows seam bridge")
	}
	var argv []string
	if err := json.Unmarshal([]byte(os.Getenv("SERVED_ROWS_ARGV")), &argv); err != nil {
		t.Fatal(err)
	}
	if managed := os.Getenv("SERVED_ROWS_MANAGED_DIR"); managed != "" {
		managedSettingsDir = managed
	}
	cfg, err := Configure(argv, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	record, err := os.OpenFile(filepath.Join(dir, "seams.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	s := &servedSeams{dir: dir, log: record, mode: map[string]string{}, free: map[string]chan struct{}{}}
	// SERVED_ROWS_SEAM_MODES sets seams before the bridge starts ("transcript=fail,journal=hold"),
	// so a fault a row set before a restart holds from the restarted bridge's first sync.
	for _, pair := range strings.Split(os.Getenv("SERVED_ROWS_SEAM_MODES"), ",") {
		seam, mode, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		s.mode[seam] = mode
		if mode == "hold" {
			s.free[seam] = make(chan struct{})
		}
		s.event("mode", map[string]any{"seam": seam, "mode": mode, "was": "", "at_start": true})
	}
	if path, err := cfg.JournalPath(); err == nil {
		store, err := ompsessions.OpenJournalStore(cfg.Env, path)
		if err != nil {
			t.Fatal(err)
		}
		if store != nil {
			cfg.JournalSink = store
		}
	}
	if url, file := os.Getenv("DISPATCH_URL"), os.Getenv("DISPATCH_TOKEN_FILE"); url != "" && file != "" {
		cfg.Held = NewHeldReporter(HeldReporterConfig{
			DispatchURL: url, SessionID: cfg.SessionID, HTTP: &http.Client{Transport: servedBearer{file: file}},
			Log: log.New(os.Stderr, "[claude-bridge] ", 0), Clock: cfg.Clock,
		})
	}
	// A bridge killed by a row (a crash restart) leaves its socket behind, which the next start of
	// the same session would otherwise fail to listen on.
	control := filepath.Join(dir, "control.sock")
	if err := os.Remove(control); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", control)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.control(conn)
		}
	}()
	cfg.journalFile = func(name string, flag int, perm os.FileMode) (journalFile, error) {
		file, err := os.OpenFile(name, flag, perm&^0o111)
		if err != nil {
			return nil, err
		}
		seam := "journal"
		if flag&os.O_EXCL != 0 {
			seam = "rewrite"
		}
		return &servedFile{File: file, seams: s, seam: seam}, nil
	}
	cfg.syncTranscript = func(file *os.File) error {
		if err := s.wait("transcript", file.Name()); err != nil {
			return err
		}
		return s.timed("transcript", file.Name(), file.Sync)
	}
	cfg.journalReady = func(j *Journal) {
		s.mu.Lock()
		s.journal = j
		s.mu.Unlock()
	}
	cfg.answeringStop = func() { s.hold("answer") }
	if every := os.Getenv("SERVED_ROWS_REWRITE_EVERY"); every != "" {
		var n int
		if err := json.Unmarshal([]byte(every), &n); err != nil || n < 1 {
			t.Fatalf("SERVED_ROWS_REWRITE_EVERY is %q, not a positive count", every)
		}
		cfg.rewriteEvery = n
	}
	cfg.Stdin, cfg.Stdout, cfg.Log = os.Stdin, os.Stdout, os.Stderr
	code, err := Run(t.Context(), cfg)
	s.event("bridge_returned", map[string]any{"code": code, "error": fmt.Sprint(err)})
	if err != nil {
		t.Fatalf("Run returned code=%d error=%v", code, err)
	}
}
