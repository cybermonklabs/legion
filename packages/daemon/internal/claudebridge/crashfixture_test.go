//go:build linux && e2e

package claudebridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

type crashFixture struct {
	dir            string
	mu             sync.Mutex
	log            *os.File
	raw            syscall.RawConn
	armed, entered bool
	release        chan struct{}
	fault          string
	answered       chan struct{}
	storeDown      bool
	takeSynced     bool
	stdout         *crashStdout
}

func (c *crashFixture) event(kind string, fields map[string]any) {
	fields["event"], fields["at_ns"] = kind, time.Now().UnixNano()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := json.NewEncoder(c.log).Encode(fields); err != nil {
		panic(err)
	}
	if err := c.log.Sync(); err != nil {
		panic(err)
	}
}

func (c *crashFixture) control(conn net.Conn) {
	defer conn.Close()
	var req struct {
		Op string `json:"op"`
	}
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	answer := map[string]any{"ok": true}
	switch req.Op {
	case "arm_pipe":
		c.mu.Lock()
		if c.armed {
			answer["error"] = "pipe already armed"
		} else {
			c.armed, c.entered, c.release = true, false, make(chan struct{})
		}
		c.mu.Unlock()
	case "fail_evidence", "hold_evidence", "fail_evidence_after_take", "hold_evidence_after_take", "hold_take", "hold_after_take":
		c.mu.Lock()
		c.fault, c.takeSynced = req.Op, false
		c.mu.Unlock()
	case "hold_response":
		c.mu.Lock()
		c.fault, c.answered = req.Op, make(chan struct{})
		c.mu.Unlock()
	case "release_response":
		c.mu.Lock()
		if c.fault == "hold_response" {
			c.fault = ""
			close(c.answered)
		} else {
			answer["error"] = "no model answer's record is held"
		}
		c.mu.Unlock()
	case "probe_pipe", "snapshot_pipe":
		c.mu.Lock()
		raw, entered := c.raw, c.entered
		c.mu.Unlock()
		if raw == nil {
			answer["error"] = "native pipe not open"
			break
		}
		if req.Op == "snapshot_pipe" && !entered {
			answer["error"] = "reader not held before its syscall"
			break
		}
		var inner error
		err := raw.Control(func(fd uintptr) {
			var n int
			n, inner = unix.IoctlGetInt(int(fd), unix.TIOCINQ)
			answer["queued"] = n
			if inner != nil || req.Op != "snapshot_pipe" || n == 0 {
				return
			}
			var pipes [2]int
			if inner = unix.Pipe2(pipes[:], unix.O_CLOEXEC|unix.O_NONBLOCK); inner != nil {
				return
			}
			defer unix.Close(pipes[0])
			defer unix.Close(pipes[1])
			var copied int64
			copied, inner = unix.Tee(int(fd), pipes[1], n, unix.SPLICE_F_NONBLOCK)
			if inner != nil {
				return
			}
			data := make([]byte, int(copied))
			for at := 0; at < len(data); {
				var got int
				got, inner = unix.Read(pipes[0], data[at:])
				if inner != nil {
					return
				}
				if got == 0 {
					inner = io.ErrUnexpectedEOF
					return
				}
				at += got
			}
			answer["data"] = base64.StdEncoding.EncodeToString(data)
			answer["queued_after"], inner = unix.IoctlGetInt(int(fd), unix.TIOCINQ)
		})
		if err == nil {
			err = inner
		}
		if err != nil {
			answer["error"] = err.Error()
		}
	default:
		answer["error"] = "unknown control operation"
	}
	if _, ok := answer["error"]; ok {
		answer["ok"] = false
	}
	c.event("control", map[string]any{"op": req.Op, "answer": answer})
	_ = json.NewEncoder(conn).Encode(answer)
}

type crashPipe struct {
	syscall.RawConn
	owner *crashFixture
}

func (p *crashPipe) Read(f func(uintptr) bool) error {
	return p.RawConn.Read(func(fd uintptr) bool {
		c := p.owner
		c.mu.Lock()
		armed, release := c.armed, c.release
		if armed {
			c.entered = true
		}
		c.mu.Unlock()
		if armed {
			c.event("pipe_before_syscall", map[string]any{"fd": fd})
			<-release
		}
		if c.stdout != nil {
			return c.stdout.read(fd, f)
		}
		return f(fd)
	})
}

// Control hands f the copy's relay pipe while it holds bytes the bridge has not read, and Claude
// Code's pipe otherwise, under the relay's lock: the bridge's probe for unread output
// (claudeOutput.unread) then counts every byte, in one pipe or the other.
func (p *crashPipe) Control(f func(uintptr)) error {
	s := p.owner.stdout
	if s == nil {
		return p.RawConn.Control(f)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if queued, err := unix.IoctlGetInt(s.out, unix.TIOCINQ); err == nil && queued > 0 {
		f(uintptr(s.out))
		return nil
	}
	return p.RawConn.Control(f)
}

type crashStdout struct {
	mu      sync.Mutex
	file    *os.File
	out, in int
	buf     []byte
}

func newCrashStdout(path string) (*crashStdout, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	var ends [2]int
	if err := unix.Pipe2(ends[:], unix.O_CLOEXEC); err != nil {
		file.Close()
		return nil, err
	}
	size, err := unix.FcntlInt(uintptr(ends[1]), unix.F_GETPIPE_SZ, 0)
	if err == nil {
		err = unix.SetNonblock(ends[0], true)
	}
	if err != nil {
		file.Close()
		unix.Close(ends[0])
		unix.Close(ends[1])
		return nil, err
	}
	return &crashStdout{file: file, out: ends[0], in: ends[1], buf: make([]byte, size)}, nil
}

func (s *crashStdout) read(fd uintptr, f func(uintptr) bool) bool {
	s.mu.Lock()
	queued, err := unix.IoctlGetInt(s.out, unix.TIOCINQ)
	if err != nil {
		panic(fmt.Errorf("the crash fixture's copy of Claude Code's stdout: %w", err))
	}
	if queued == 0 {
		n, err := unix.Read(int(fd), s.buf)
		for errors.Is(err, unix.EINTR) {
			n, err = unix.Read(int(fd), s.buf)
		}
		switch {
		case errors.Is(err, unix.EAGAIN):
		case err != nil || n == 0:
			s.mu.Unlock()
			return f(fd)
		default:
			s.move(s.buf[:n])
		}
	}
	s.mu.Unlock()
	return f(uintptr(s.out))
}

func (s *crashStdout) move(data []byte) {
	if _, err := s.file.Write(data); err != nil {
		panic(fmt.Errorf("the crash fixture's copy of Claude Code's stdout: %w", err))
	}
	for len(data) > 0 {
		n, err := unix.Write(s.in, data)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			panic(fmt.Errorf("the crash fixture's relay of Claude Code's stdout: %w", err))
		}
		data = data[n:]
	}
}

type crashFile struct {
	*os.File
	owner   *crashFixture
	synced  int64
	rewrite bool
}

func crashEvidence(kind JournalKind) bool {
	switch kind {
	case JournalOutput, JournalFailedWrite, JournalTake, JournalObservedRow:
		return true
	}
	return false
}

// Sync fails or holds an append that carries evidence while the fault says so, and with
// fail_evidence_after_take or hold_evidence_after_take only once a sync that carried a take has
// committed; holds for good an append that carries a take while hold_take is set or a lost-row
// repair's record while hold_repair is set, holds an append that carries a model answer's record
// until release_response while hold_response is set, and otherwise syncs and copies the file whole
// to durable-<dev>-<ino>.jsonl: the image a restore after a power loss or a kill under fault keeps.
func (f *crashFile) Sync() error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	data := make([]byte, info.Size())
	if len(data) > 0 {
		if _, err = f.ReadAt(data, 0); err != nil {
			return err
		}
	}
	var added []JournalRecord
	hasEvidence, hasAnswer, hasTake, hasRepair := false, false, false, false
	for _, line := range bytes.Split(data[min(f.synced, int64(len(data))):], []byte("\n")) {
		var record JournalRecord
		if json.Unmarshal(line, &record) == nil {
			added = append(added, record)
			hasEvidence = hasEvidence || crashEvidence(record.Kind)
			hasAnswer = hasAnswer || record.Kind == JournalResponse && !record.Auxiliary
			hasTake = hasTake || record.Kind == JournalTake
			hasRepair = hasRepair || record.Kind == JournalRepairDone
		}
	}
	c := f.owner
	c.mu.Lock()
	fault, answered, afterTake := c.fault, c.answered, c.takeSynced
	c.mu.Unlock()
	phase := "append"
	if f.rewrite {
		phase, hasEvidence, hasAnswer, hasTake, hasRepair = "rewrite", false, false, false, false
	}
	stat := info.Sys().(*syscall.Stat_t)
	fields := map[string]any{
		"name":  f.Name(),
		"phase": phase,
		"dev":   stat.Dev,
		"ino":   stat.Ino,
		"bytes": len(data),
		"added": added,
	}
	if hasEvidence && (fault == "fail_evidence" || fault == "fail_evidence_after_take" && afterTake) {
		c.event("sync_failed", fields)
		return errors.New("the crash fixture fails this sync")
	}
	if hasEvidence && (fault == "hold_evidence" || fault == "hold_evidence_after_take" && afterTake) ||
		hasTake && fault == "hold_take" || hasRepair && fault == "hold_repair" {
		path := filepath.Join(c.dir, "uncommitted.jsonl")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return err
		}
		c.event("sync_held", fields)
		select {}
	}
	if hasAnswer && fault == "hold_response" {
		c.event("sync_held", fields)
		<-answered
		c.event("sync_released", fields)
	}
	if err := f.File.Sync(); err != nil {
		return err
	}
	image := filepath.Join(c.dir, fmt.Sprintf("durable-%d-%d.jsonl", stat.Dev, stat.Ino))
	if err := crashWriteImage(image, data); err != nil {
		return err
	}
	f.synced, f.rewrite = info.Size(), false
	if hasTake && (fault == "fail_evidence_after_take" || fault == "hold_evidence_after_take") {
		c.mu.Lock()
		c.takeSynced = true
		c.mu.Unlock()
	}
	fields["image"] = image
	c.event("sync_committed", fields)
	return nil
}

func crashWriteImage(path string, data []byte) error {
	file, err := os.OpenFile(path+".new", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

type crashSink struct {
	JournalSink
	owner *crashFixture
}

func (s *crashSink) Append(ctx context.Context, batch []byte) error {
	var added []JournalRecord
	hasTake, hasRepair := false, false
	for _, line := range bytes.Split(batch, []byte("\n")) {
		var record JournalRecord
		if json.Unmarshal(line, &record) == nil {
			added = append(added, record)
			hasTake = hasTake || record.Kind == JournalTake
			hasRepair = hasRepair || record.Kind == JournalRepairDone
		}
	}
	c := s.owner
	c.mu.Lock()
	fault, down := c.fault, c.storeDown
	c.mu.Unlock()
	if down {
		c.event("append_refused", map[string]any{"added": added})
		return errors.New("the crash fixture's store is down")
	}
	if err := s.JournalSink.Append(ctx, batch); err != nil {
		return err
	}
	if hasRepair && fault == "fail_repair_store" {
		c.mu.Lock()
		c.storeDown = true
		c.mu.Unlock()
		c.event("append_unanswered", map[string]any{"added": added})
		return errors.New("the crash fixture's store kept this append and went down before it answered")
	}
	if hasTake && fault == "hold_after_take" {
		c.event("append_held", map[string]any{"added": added})
		select {}
	}
	return nil
}

// TestCrashFixtureBridge runs the bridge as `legion claude-bridge` does, over the claude command
// line CF_ARGV names, with the seams above; the fixture starts this test binary as its bridge and
// kills it with SIGKILL. CF_MANAGED_DIR, where set, is where the bridge reads managed settings,
// since the account that runs the fixture cannot write /etc/claude-code. CF_FAULT, where set, is the
// journal fault from the start: the start's own repair runs before the control socket can be
// dialled. CF_COPY_STDOUT, where set, has the helper keep Claude Code's stdout from its first byte
// (crashStdout). Run by hand, it skips.
func TestCrashFixtureBridge(t *testing.T) {
	if os.Getenv("CF_ROLE") != "bridge" {
		t.Skip("runs only as the crash fixture's bridge process")
	}
	dir := os.Getenv("CF_DIR")
	var argv []string
	if err := json.Unmarshal([]byte(os.Getenv("CF_ARGV")), &argv); err != nil {
		t.Fatal(err)
	}
	if managed := os.Getenv("CF_MANAGED_DIR"); managed != "" {
		managedSettingsDir = managed
	}
	cfg, err := Configure(argv, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(filepath.Join(dir, "seams.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	c := &crashFixture{dir: dir, log: log, fault: os.Getenv("CF_FAULT")}
	if os.Getenv("CF_COPY_STDOUT") != "" {
		if c.stdout, err = newCrashStdout(filepath.Join(dir, "native.stdout")); err != nil {
			t.Fatal(err)
		}
		c.event("copy_stdout", map[string]any{"path": c.stdout.file.Name()})
	}
	if path, err := cfg.JournalPath(); err == nil {
		store, err := ompsessions.OpenJournalStore(cfg.Env, path)
		if err != nil {
			t.Fatal(err)
		}
		if store != nil {
			cfg.JournalSink = &crashSink{JournalSink: store, owner: c}
		}
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "control.sock"))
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
			go c.control(conn)
		}
	}()
	cfg.journalFile = func(name string, flag int, perm os.FileMode) (journalFile, error) {
		file, err := os.OpenFile(name, flag, perm&^0o111)
		if err != nil {
			return nil, err
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return nil, err
		}
		return &crashFile{File: file, owner: c, synced: info.Size(), rewrite: flag&os.O_EXCL != 0}, nil
	}
	cfg.pipeRead = func(raw syscall.RawConn) syscall.RawConn {
		c.mu.Lock()
		c.raw = raw
		c.mu.Unlock()
		return &crashPipe{RawConn: raw, owner: c}
	}
	cfg.Stdin, cfg.Stdout, cfg.Log = os.Stdin, os.Stdout, os.Stderr
	code, err := Run(context.Background(), cfg)
	c.event("bridge_returned", map[string]any{"code": code, "error": fmt.Sprint(err)})
	if err != nil || code != 0 {
		t.Fatalf("Run returned code=%d error=%v", code, err)
	}
}
