//go:build linux

package executor

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type rig struct {
	t            *testing.T
	log          *pgLog
	dir          string
	work         string
	sid          uuid.UUID
	epoch        int64
	user         *toolwrap.Identity
	e            *Executor
	logs         chan string
	followGiveUp time.Duration
	toolwrap     string
	namespaces   bool
	// evidence and hostRef are what open registers; empty means "reaper" and rigHost.
	evidence, hostRef string
}

func TestOutputFilesLiveInTheOutputDir(t *testing.T) {
	r := newRig(t)
	_ = r.e.Close()
	out := t.TempDir()
	r.e = r.openWith(out, 0)
	r.run("burst", `printf '%065536d' 0; `+waitForGo)
	path := filepath.Join(out, r.sid.String()+".burst.out")
	rec := r.record("burst")
	r.stopRunningToolAtCleanup(rec)
	if rec.Output != path {
		t.Fatalf("record %+v, want output at %s", rec, path)
	}
	testwait.Eventually(t, "the live output on disk", func() bool {
		info, err := os.Stat(path)
		return err == nil && info.Size() == 65536
	})
	for _, pattern := range []string{"*.out", "*/*.out"} {
		if matches, err := filepath.Glob(filepath.Join(r.dir, pattern)); err != nil || len(matches) != 0 {
			t.Fatalf("output in the record directory: %v, %v", matches, err)
		}
	}
	_ = r.e.Close()
	r.e = r.openWith(t.TempDir(), 0)
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := r.result("burst"); res.Status != event.StatusOK || res.OutputRef == nil || res.OutputRef.To != 2 {
		t.Fatalf("result %+v, want ok with two chunks from the old output directory", res)
	}
	testwait.Eventually(t, "the record and old output to go", func() bool {
		return r.record("burst") == nil && !fileExists(path)
	})
}

func TestAnExecutorRemovesOutputItHasNoRecordOf(t *testing.T) {
	r := newRig(t)
	_ = r.e.Close()
	out := t.TempDir()
	dir := sessionDir(r.dir, r.sid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(out, r.sid.String()+".kept.out")
	orphans := []string{filepath.Join(out, r.sid.String()+".gone.out"), filepath.Join(dir, "gone.in"), filepath.Join(dir, "gone.log")}
	for _, path := range append([]string{kept}, orphans...) {
		if err := os.WriteFile(path, []byte("output from before the restart"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.log.plan(t, r.sid, "kept")
	zero := 0
	if err := toolwrap.WriteRecord(recordPath(r.dir, r.sid, "kept"), &toolwrap.Record{
		State: toolwrap.StateExited, Session: r.sid, Call: "kept", Epoch: r.epoch, Output: kept, ExitCode: &zero,
	}); err != nil {
		t.Fatal(err)
	}
	r.e = r.openWith(out, 0)
	for _, path := range orphans {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("orphan %s: stat answered %v, want missing", path, err)
		}
	}
	if got := text(r.result("kept")); got != "output from before the restart" {
		t.Fatalf("kept result text = %q, want the contents of its output file", got)
	}
	testwait.Eventually(t, "the collected output to go", func() bool { return !fileExists(kept) })
}

func TestAnOutputDirHasOneExecutor(t *testing.T) {
	r := newRig(t)
	_ = r.e.Close()
	out := t.TempDir()
	r.e = r.openWith(out, 0)
	cfg := r.e.cfg
	cfg.Dir = t.TempDir()
	second, err := New(cfg)
	if second != nil {
		_ = second.Close()
	}
	if !errors.Is(err, ErrDirHeld) {
		t.Fatalf("a second executor on %s: %v, want ErrDirHeld", out, err)
	}
}

func TestClosingAnExecutorReleasesALockAForkStillHolds(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	inherited, err := unix.FcntlInt(uintptr(r.e.locks[0].lock.Fd()), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(inherited)
	if err := r.e.Close(); err != nil {
		t.Fatal(err)
	}
	r.open()
}

func TestClosingExecutorDoesNotWaitForAFollowersCommandSlot(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	slot := r.e.session(r.sid)
	defer slot.unlock()
	const call = "orphaned"
	path := recordPath(r.dir, r.sid, call)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := toolwrap.WriteRecord(path, &toolwrap.Record{State: toolwrap.StateRunning,
		Session: r.sid, Call: call, Output: outputPath(r.dir, r.sid, call)}); err != nil {
		t.Fatal(err)
	}
	r.e.follow(r.sid, call, nil)
	closed := make(chan error, 1)
	go func() { closed <- r.e.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("executor Close waited for a follower blocked on the command slot")
	}
}

func TestAnExecutorStopsWhenItsRecordDirIsLost(t *testing.T) {
	t.Run("removed while a call runs", func(t *testing.T) {
		r := newRig(t)
		r.run("normal", "true")
		r.result("normal")
		testwait.Eventually(t, "ordinary cleanup", func() bool { return r.record("normal") == nil })
		if r.e.Err() != nil {
			t.Fatalf("ordinary cleanup lost the executor: %v", r.e.Err())
		}
		r.run("lost-call", waitForGo)
		rec := r.record("lost-call")
		r.stopRunningToolAtCleanup(rec)
		if err := os.RemoveAll(r.dir); err != nil {
			t.Fatal(err)
		}
		select {
		case <-r.e.Lost():
		case <-time.After(2 * time.Second):
			t.Fatal("the executor did not detect the lost call")
		}
		if err := r.e.Err(); !errors.Is(err, command.ErrRecordDirLost) || !strings.Contains(err.Error(), "lost-call") {
			t.Fatalf("Err() = %v, want ErrRecordDirLost naming lost-call", err)
		}
		err := r.e.Run(testwait.Context(t), r.command("too-late", shellArgs{Command: "touch too-late"}))
		if !errors.Is(err, command.ErrRecordDirLost) {
			t.Fatalf("Run answered %v, want ErrRecordDirLost", err)
		}
		if _, ok := r.log.started(t, r.sid, "too-late"); ok || fileExists(r.file("too-late")) {
			t.Fatal("Run started a tool after the executor lost its records")
		}
	})
	t.Run("identity replaced while idle", func(t *testing.T) {
		r := newRig(t)
		if err := os.WriteFile(filepath.Join(r.dir, ".identity"), []byte(uuid.NewString()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch})
		if !errors.Is(err, command.ErrRecordDirLost) {
			t.Fatalf("Reconcile answered %v, want ErrRecordDirLost", err)
		}
		select {
		case <-r.e.Lost():
		default:
			t.Fatal("the executor did not signal the lost identity")
		}
	})
	t.Run("record directory replaced with a file", func(t *testing.T) {
		r := newRig(t)
		if err := os.Rename(r.dir, filepath.Join(t.TempDir(), "old-records")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.e.Kill(testwait.Context(t), command.Kill{Session: r.sid, Call: "not-running", Epoch: r.epoch}); !errors.Is(err, command.ErrRecordDirLost) {
			t.Fatalf("Kill answered %v, want ErrRecordDirLost", err)
		}
	})
}

func TestNoStopAfterRecordLoss(t *testing.T) {
	r := newRig(t)
	r.run("lost-call", `echo ready > ready; `+waitForGo)
	rec := r.record("lost-call")
	r.stopRunningToolAtCleanup(rec)
	testwait.Eventually(t, "the tool to run", func() bool { return fileExists(r.file("ready")) })
	assertAlive := func() {
		t.Helper()
		if !toolwrap.Alive(rec.PID, rec.Start) {
			t.Fatal("a group without a record was stopped")
		}
	}
	assertAlive()
	if err := os.Remove(recordPath(r.dir, r.sid, "lost-call")); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	select {
	case <-r.e.Lost():
	case <-ctx.Done():
		t.Fatal("the executor did not report record loss")
	}
	assertAlive()
	stop := command.Kill{Session: r.sid, Call: "lost-call", Epoch: r.epoch}
	err := r.e.Kill(ctx, stop)
	assertAlive()
	if !errors.Is(err, command.ErrRecordDirLost) {
		t.Fatalf("stop on the lost executor: %v, want ErrRecordDirLost", err)
	}
	if err := r.e.Close(); err != nil {
		t.Fatal(err)
	}
	r.e = r.open()
	if err := r.e.Kill(ctx, stop); err != nil {
		t.Fatalf("stop on the restarted executor: %v, want no-op", err)
	}
	assertAlive()
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the tool to exit on its own", func() bool {
		return !toolwrap.Alive(rec.PID, rec.Start)
	})
}

func TestADroppedStartingRecordDoesNotLoseTheExecutor(t *testing.T) {
	r := newRig(t)
	_ = r.e.Close()
	r.e = r.openWith(r.dir, 2*time.Second)
	_, rec := r.held("held", heldTouch, "", nil)
	t.Cleanup(func() { _ = syscall.Kill(-rec.PGID, syscall.SIGKILL) })
	if err := os.WriteFile(rec.Output, make([]byte, ChunkSize), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"held"}}
	if got, err := r.e.Reconcile(testwait.Context(t), cmd); err != nil || len(got.Live) != 1 {
		t.Fatalf("Reconcile = %+v, %v; want held live", got, err)
	}
	testwait.Eventually(t, "the follower to read the starting record and its output", func() bool {
		return len(r.log.chunks(t, r.sid, "held")) == 1
	})
	if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if !toolwrap.WaitFor(100*time.Millisecond, func() bool { return !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) }) {
		t.Fatal("the held supervisor did not die")
	}
	if got, err := r.e.Reconcile(testwait.Context(t), cmd); err != nil || len(got.Missing) != 1 || r.record("held") != nil {
		t.Fatalf("Reconcile = %+v, %v; want held missing with no record", got, err)
	}
	select {
	case <-r.e.Lost():
		t.Fatalf("dropping a starting record lost the executor: %v", r.e.Err())
	case <-time.After(3 * time.Second):
	}
	if err := r.e.Err(); err != nil {
		t.Fatal(err)
	}
	r.run("next", "echo next")
	if got := text(r.result("next")); got != "next\n" {
		t.Fatalf("next result = %q, want next", got)
	}
}

func TestRemoveRetiredWaitsForItsTools(t *testing.T) {
	r := newRig(t)
	_ = r.e.Close()
	out := t.TempDir()
	r.e = r.openWith(out, 0)
	r.run("retiring", waitForGo)
	rec := r.record("retiring")
	r.stopRunningToolAtCleanup(rec)
	if err := RemoveRetired(r.dir, out); !errors.Is(err, ErrDirHeld) {
		t.Fatalf("retiring an open executor: %v, want ErrDirHeld", err)
	}
	_ = r.e.Close()
	if err := RemoveRetired(r.dir, out); !errors.Is(err, ErrLiveTools) {
		t.Fatalf("retiring an executor with a live toolwrap: %v, want ErrLiveTools", err)
	}
	if !fileExists(out) || r.record("retiring") == nil {
		t.Fatal("the refusal removed the output directory or live record")
	}
	if err := syscall.Kill(rec.Supervisor, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "toolwrap and its tool to die", func() bool {
		return !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) && !toolwrap.Alive(rec.PID, rec.Start)
	})
	for range 2 {
		if err := RemoveRetired(r.dir, out); err != nil || fileExists(r.dir) || fileExists(out) {
			t.Fatalf("retiring stopped executor: %v, want both directories gone", err)
		}
	}
}

// stopRunningToolAtCleanup stops the call's toolwrap when the test ends, and waits until the
// toolwrap and its tool are gone. A toolwrap that gets SIGTERM records the call's exit, and it
// writes that record into the session's record directory through a temporary file there. So the
// cleanup must not return while it can still write: the TempDir cleanup that runs after it would
// race that write and fail with "directory not empty".
func (r *rig) stopRunningToolAtCleanup(rec *toolwrap.Record) {
	r.t.Helper()
	if rec == nil {
		r.t.Fatal("Run returned without its running record")
	}
	r.t.Cleanup(func() {
		if toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
			_ = syscall.Kill(rec.Supervisor, syscall.SIGTERM)
		}
		testwait.Eventually(r.t, "the stopped toolwrap and its tool to be gone", func() bool {
			return !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) && !toolwrap.Alive(rec.PID, rec.Start)
		})
	})
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigIn(t, t.TempDir(), nil)
}

func newRigIn(t *testing.T, work string, user *toolwrap.Identity) *rig {
	t.Helper()
	work, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	log := newTestLog(t)
	r := &rig{t: t, log: log, dir: t.TempDir(), work: work, sid: log.session(t, work), epoch: 1, user: user}
	r.e = r.open()
	return r
}

func (r *rig) open() *Executor {
	return r.openWith(r.dir, 20*time.Millisecond)
}

func (r *rig) openWith(outputDir string, poll time.Duration) *Executor {
	r.t.Helper()
	logf := func(format string, args ...any) {
		r.t.Logf(format, args...)
		select {
		case r.logs <- fmt.Sprintf(format, args...):
		default:
		}
	}
	e, err := New(Config{
		ID: "executor-test", Dir: r.dir, OutputDir: outputDir, Toolwrap: cmp.Or(r.toolwrap, toolwrapBin),
		User: r.user, Resolve: shell, Log: r.log, Start: procgroup.NoReaper, Token: "test",
		Reaper: reaperBin, TrustReadOnlyUnmapped: true,
		Grace: 500 * time.Millisecond, Poll: poll, Logf: logf, FollowGiveUp: r.followGiveUp,
		EnableToolNamespaces: r.namespaces,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = e.Close() })
	incarnation, err := r.log.RegisterExecutor(testwait.Context(r.t), sessionlog.Registration{
		Executor:    sessionlog.Executor{ID: e.cfg.ID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
		HostRef:     cmp.Or(r.hostRef, rigHost),
		Evidence:    cmp.Or(r.evidence, EvidenceReaper),
		RecordDirID: uuid.New(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	e.BindRegistration(incarnation)
	return e
}

// generation opens this session's reaper generation through the executor's own admission path,
// so a test that writes a tool_started of its own names the generation and cgroup the log
// recorded. It seeds nothing: this is the call Run itself makes.
func (r *rig) generation() *generation {
	r.t.Helper()
	gen, err := r.e.openGeneration(testwait.Context(r.t), r.e.sessionState(r.sid), r.sid, r.epoch)
	if err != nil {
		r.t.Fatal(err)
	}
	return gen
}

type shellArgs struct {
	Command string `json:"command"`
	Stdin   string `json:"stdin,omitempty"`
}

func shell(name string, args json.RawMessage) (command.Program, error) {
	if name == "read" || name == "write" {
		return command.Program{File: name, Stdin: args}, nil
	}
	if name != "sh" {
		return command.Program{}, fmt.Errorf("no tool %q", name)
	}
	var a shellArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return command.Program{}, err
	}
	p := command.Program{Argv: []string{"sh", "-c", a.Command}}
	if a.Stdin != "" {
		p.Stdin = []byte(a.Stdin)
	}
	return p, nil
}

func (r *rig) command(call string, a shellArgs) command.Run {
	r.log.plan(r.t, r.sid, call)
	args, err := json.Marshal(a)
	if err != nil {
		r.t.Fatal(err)
	}
	return command.Run{Session: r.sid, Call: call, Epoch: r.epoch, Name: "sh", Dir: r.work, Args: args, Env: map[string]string{"PATH": "/usr/bin:/bin"}}
}

func (r *rig) run(call, command string) {
	r.t.Helper()
	if err := r.e.Run(testwait.Context(r.t), r.command(call, shellArgs{Command: command})); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) result(call string) event.ToolResult {
	r.t.Helper()
	return testwait.Until(r.t, "the result of "+call, func() (event.ToolResult, bool) {
		res, _, ok := r.log.result(r.t, r.sid, call)
		return res, ok
	})
}

func (r *rig) record(call string) *toolwrap.Record {
	r.t.Helper()
	rec, err := toolwrap.ReadRecord(recordPath(r.dir, r.sid, call))
	if err != nil {
		r.t.Fatal(err)
	}
	return rec
}

func (r *rig) file(name string) string { return filepath.Join(r.work, name) }

func (r *rig) pidIn(name string) (int, uint64) {
	r.t.Helper()
	pid := testwait.Until(r.t, "a pid in "+name, func() (int, bool) {
		data, err := os.ReadFile(r.file(name))
		pid, perr := strconv.Atoi(strings.TrimSpace(string(data)))
		return pid, err == nil && perr == nil
	})
	start, ok := toolwrap.StartTime(pid)
	if !ok {
		r.t.Fatalf("process %d of %s is not running", pid, name)
	}
	return pid, start
}

const waitForGo = `for i in $(seq 1200); do [ -e go ] && break; sleep 0.05; done; echo done`

func text(res event.ToolResult) string {
	if len(res.Result.Content) == 0 {
		return ""
	}
	return res.Result.Content[0].Text
}

// A tool that prints 64 MiB at once reaches the log as its first StoredOutput bytes exactly, in
// chunks of 64 KiB, while the model's text is its first and last 16 KiB around a line that says
// what the log left out, the result counts the bytes the log does not hold, and the executor holds
// a few chunks at a time, not the output.
func TestA64MiBBurstKeepsTheCappedOutputInBoundedMemory(t *testing.T) {
	// Not parallel: it reads the process's heap, which other tests' allocations would move.
	work := t.TempDir()
	const lines = 64 << 20 / 16
	write := exec.Command("sh", "-c", fmt.Sprintf("seq -f '%%015.0f' 0 %d > lines.txt", lines-1))
	write.Dir = work
	if out, err := write.CombinedOutput(); err != nil {
		t.Fatalf("write the output's file: %v: %s", err, out)
	}
	r := newRigIn(t, work, nil)
	runtime.GC()
	base := heapInUse()
	var peak atomic.Uint64
	sampling, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			if h := heapInUse(); h > peak.Load() {
				peak.Store(h)
			}
			select {
			case <-sampling:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	r.run("burst", "cat lines.txt")
	res := r.result("burst")
	close(sampling)
	<-sampled

	chunks := r.log.chunks(t, r.sid, "burst")
	if len(chunks) != storedChunks {
		t.Fatalf("the log holds %d chunks of the 64 MiB output, want %d (its first %d MiB)", len(chunks), storedChunks, StoredOutput>>20)
	}
	var want bytes.Buffer
	for k, c := range chunks {
		want.Reset()
		for i := range ChunkSize / 16 {
			fmt.Fprintf(&want, "%015d\n", k*ChunkSize/16+i)
		}
		if c.size != ChunkSize || c.sum != sha256.Sum256(want.Bytes()) {
			t.Fatalf("chunk %d holds %d bytes that are not lines %d to %d", k, c.size, k*ChunkSize/16, (k+1)*ChunkSize/16-1)
		}
	}
	const omitted = 64<<20 - StoredOutput
	if res.Status != event.StatusOK || res.ExitCode == nil || *res.ExitCode != 0 || res.OutputRef == nil ||
		*res.OutputRef != (event.OutputRef{From: 0, To: storedChunks, Omitted: omitted}) {
		t.Fatalf("result %+v, output %+v; want ok, exit 0, output chunks 0 to %d and %d bytes omitted", res, res.OutputRef, storedChunks, omitted)
	}
	got := text(res)
	note := fmt.Sprintf("[%d bytes of output left out here; the output was %d bytes, and the log keeps only the first %d of them, in output chunks 0 to %d, and the last %d shown below]",
		64<<20-2*HeadTail, 64<<20, StoredOutput, storedChunks-1, HeadTail)
	if !utf8.ValidString(got) || !strings.HasPrefix(got, "000000000000000\n") || !strings.HasSuffix(got, "000000004194303\n") ||
		!strings.Contains(got, note) || len(got) > 2*HeadTail+300 {
		t.Fatalf("the model's text is %d bytes, %q … %q; want the first and last %d bytes around %q", len(got), got[:min(len(got), 40)], got[max(0, len(got)-40):], HeadTail, note)
	}
	if grew := int64(peak.Load()) - int64(base); grew > 16<<20 {
		t.Fatalf("the heap grew by %d MiB while the executor followed 64 MiB of output, want under 16 MiB", grew>>20)
	}
	t.Logf("heap: %d MiB before, %d MiB at most while the executor followed 64 MiB of output", base>>20, peak.Load()>>20)
}

func heapInUse() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse
}

// NUL and invalid UTF-8 reach the log's chunks as the exact bytes, and the model's text with each
// such byte as U+FFFD.
func TestNULAndInvalidBytesReachTheChunksExactlyAndTheTextAsReplacements(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("bytes", `printf 'a\000b\377c\n'`)
	res := r.result("bytes")
	chunks := r.log.chunks(t, r.sid, "bytes")
	if len(chunks) != 1 || !bytes.Equal(chunks[0].bytes, []byte("a\x00b\xffc\n")) {
		t.Fatalf("chunks %+v, want one chunk of the exact bytes", chunks)
	}
	if got := text(res); got != "a\uFFFDb\uFFFDc\n" || res.Status != event.StatusOK {
		t.Fatalf("result %q, %s; want the text with U+FFFD for the NUL and the 0xff byte, ok", got, res.Status)
	}
}

// A call whose output fits in one chunk reaches the log in one append: the chunk and the result
// in one transaction, not a chunk append and then a result append.
func TestASmallOutputReachesTheLogWithItsResultInOneAppend(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("small", "echo small")
	res := r.result("small")
	if res.Status != event.StatusOK || text(res) != "small\n" || res.OutputRef == nil || *res.OutputRef != (event.OutputRef{From: 0, To: 1}) {
		t.Fatalf("result %+v, output %+v; want ok with the text and output chunk 0", res, res.OutputRef)
	}
	// The log shows the result once its transaction commits, which is before the recorder hears
	// that the append returned, so the recorder is read once it holds the append with the result.
	testwait.Eventually(t, "the executor's append of the result to return", func() bool {
		return slices.ContainsFunc(r.log.appendsOf(r.sid), func(kinds []event.Kind) bool { return slices.Contains(kinds, event.KindToolResult) })
	})
	want := [][]event.Kind{{event.KindOutputChunk, event.KindToolResult}}
	if got := r.log.appendsOf(r.sid); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the executor's appends carried %v, want %v", got, want)
	}
}

// A follower that starts again after its executor restarted reads on after the chunks the log
// already holds, rather than sending each of them again.
func TestAResumedFollowerSendsOnlyTheChunksTheLogLacks(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("long", "head -c 131072 /dev/zero; "+waitForGo)
	testwait.Eventually(t, "the output's two whole chunks to reach the log", func() bool { return len(r.log.chunks(t, r.sid, "long")) == 2 })
	_ = r.e.Close()
	r.e = r.open()
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res := r.result("long")
	if n := len(r.log.chunks(t, r.sid, "long")); n != 3 || res.OutputRef == nil || *res.OutputRef != (event.OutputRef{From: 0, To: 3}) {
		t.Fatalf("the log holds %d chunks and the result %+v; want 3 and output chunks 0 to 3", n, res.OutputRef)
	}
	sent := 0
	for _, kinds := range r.log.appendsOf(r.sid) {
		sent += len(slices.DeleteFunc(slices.Clone(kinds), func(k event.Kind) bool { return k != event.KindOutputChunk }))
	}
	if sent != 3 {
		t.Fatalf("the two executors appended %d output chunks for the call's 3", sent)
	}
}

// A call whose output file is gone before a follower read it reaches the log with a result that
// says its output is lost, not as a tool that printed nothing.
func TestACallWhoseOutputFileIsGoneSaysItsOutputIsLost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("gone", waitForGo)
	rec := r.record("gone")
	_ = r.e.Close()
	if err := os.Remove(rec.Output); err != nil {
		t.Fatal(err)
	}
	r.e = r.open()
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res := r.result("gone")
	if res.OutputRef != nil || text(res) != "" || len(res.Result.Content) != 2 ||
		!strings.Contains(res.Result.Content[1].Text, "could not read the rest of the output (its output file is gone); none of it is in the log") {
		t.Fatalf("result %+v; want no output reference, no text, and a line that says the output is lost", res)
	}
}

// Each tool runs under the legion-toolwrap binary, a program of its own: the supervisor the
// record names is that executable.
func TestToolsRunUnderTheLegionToolwrapBinary(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("wrapped", waitForGo)
	exe, err := os.Readlink("/proc/" + strconv.Itoa(r.record("wrapped").Supervisor) + "/exe")
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(toolwrapBin)
	if err != nil {
		t.Fatal(err)
	}
	if exe != want {
		t.Fatalf("the call's supervisor runs %s, want %s", exe, want)
	}
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := r.result("wrapped"); res.Status != event.StatusOK || text(res) != "done\n" {
		t.Fatalf("result %+v, want ok", res)
	}
}

func TestNewRefusesNonLinuxBeforeOpeningDirectories(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "records")
	cfg := Config{
		ID: "executor-test", Dir: dir, Toolwrap: toolwrapBin, Token: "test",
		Resolve: shell, Log: fileStateCloseFeed{notices: make(chan sessionlog.Notice)}, Start: procgroup.NoReaper,
	}
	e, err := newOnOS(&cfg, "darwin")
	if e != nil {
		_ = e.Close()
	}
	if e != nil || err == nil || !strings.Contains(err.Error(), "darwin") {
		t.Errorf("executor on darwin = %v, %v; want no executor and a platform refusal", e, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of record directory after platform refusal: %v; want not exist", err)
	}
	e, err = New(cfg)
	if err != nil {
		t.Fatalf("same config on Linux: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
}

// With no Toolwrap set, the executor takes legion-toolwrap from beside its own executable: found
// there, it is the supervisor; missing, New refuses to open and names the path it looked for.
func TestTheSupervisorIsBesideTheExecutable(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	beside := toolwrapBeside(filepath.Join(bin, "legion"))
	if beside != filepath.Join(bin, ToolwrapName) {
		t.Fatalf("beside %s/legion is %s, want %s", bin, beside, filepath.Join(bin, ToolwrapName))
	}
	if err := supervisorPresent(beside); err == nil || !strings.Contains(err.Error(), beside) {
		t.Fatalf("with no %s in %s: %v, want a refusal naming it", ToolwrapName, bin, err)
	}
	if err := testexec.WriteFile(beside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := supervisorPresent(beside); err != nil {
		t.Fatalf("with %s in %s: %v, want it taken", ToolwrapName, bin, err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := toolwrapBeside(self)
	_, err = New(Config{ID: "executor-test", Dir: t.TempDir(), Token: "test", Resolve: shell, Log: newTestLog(t), Start: procgroup.NoReaper})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("New with no Toolwrap, beside a test binary with no %s, answered %v; want a refusal naming %s", ToolwrapName, err, want)
	}
}

// What toolwrap writes to its stderr log, its own failures, reaches the executor's log before the
// call's files go.
func TestToolwrapsStderrReachesTheExecutorsLog(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	_ = r.e.Close()
	r.logs = make(chan string, 64)
	r.e = r.open()
	r.run("noisy", waitForGo)
	if err := os.WriteFile(logPath(r.dir, r.sid, "noisy"), []byte("toolwrap: wait: injected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.result("noisy")
	want := fmt.Sprintf("executor: toolwrap of %s/noisy wrote: toolwrap: wait: injected", r.sid)
	var seen []string
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		for {
			select {
			case line := <-r.logs:
				seen = append(seen, line)
				if line == want {
					return true
				}
			default:
				return false
			}
		}
	}) {
		t.Fatalf("the executor logged %q, want a line %q", seen, want)
	}
	testwait.Eventually(t, "the call's files to go", func() bool { return !fileExists(logPath(r.dir, r.sid, "noisy")) })
}

// A record goes once the log holds its call's result, so the executor's directory, which New reads
// whole, does not grow with a session's history. The control keeps every record: the count stays
// at the number of calls.
func TestACallWhoseResultIsInTheLogLeavesNoRecord(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const calls = 5
	for i := range calls {
		r.run("call-"+strconv.Itoa(i), `true`)
	}
	for i := range calls {
		r.result("call-" + strconv.Itoa(i))
	}
	records := func() int {
		matches, err := filepath.Glob(filepath.Join(sessionDir(r.dir, r.sid), "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		return len(matches)
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool { return records() == 0 }) {
		t.Fatalf("%d records left after %d calls whose results the log holds, want 0", records(), calls)
	}
}

// A call's result says how it ended, and its process sees the session's environment and input
// alone.
func TestTheResultSaysHowTheCallEnded(t *testing.T) {
	t.Parallel()
	t.Run("an exit status", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.run("exit", `printf out; exit 3`)
		res := r.result("exit")
		if res.Status != event.StatusError || res.ExitCode == nil || *res.ExitCode != 3 || !res.Result.IsError ||
			text(res) != "out" || len(res.Result.Content) != 2 || res.Result.Content[1].Text != "exit status 3" {
			t.Fatalf("result %+v, want error, exit 3, the output and a line naming the status", res)
		}
	})
	t.Run("a deadline", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		run := r.command("slow", shellArgs{Command: `sleep 30 & wait`})
		run.Deadline = 2 * time.Second
		if err := r.e.Run(testwait.Context(t), run); err != nil {
			t.Fatal(err)
		}
		started, ok := r.log.started(t, r.sid, "slow")
		if !ok {
			t.Fatal("no tool_started for the call")
		}
		res := r.result("slow")
		if res.Status != event.StatusTimeout || !toolwrap.GroupGone(started.PGID) {
			t.Fatalf("result %+v, group gone %v; want timeout with the whole group gone", res, toolwrap.GroupGone(started.PGID))
		}
	})
	t.Run("a deadline after toolwrap died", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		run := r.command("orphan", shellArgs{Command: treeScript})
		run.Deadline = time.Hour
		earliest := time.Now().Add(run.Deadline)
		if err := r.e.Run(testwait.Context(t), run); err != nil {
			t.Fatal(err)
		}
		latest := time.Now().Add(run.Deadline)
		rec := r.record("orphan")
		r.stopRunningToolAtCleanup(rec)
		if rec.PGID <= 1 || rec.PGID != rec.PID || !toolwrap.Alive(rec.PID, rec.Start) {
			t.Fatalf("the running call's record is %+v, want one of a live tool that leads its process group", rec)
		}
		t.Cleanup(func() { _ = syscall.Kill(-rec.PGID, syscall.SIGKILL) })
		if rec.DeadlineAt.Before(earliest) || rec.DeadlineAt.After(latest) {
			t.Fatalf("the running call's record holds the deadline %s, want one from %s to %s", rec.DeadlineAt, earliest, latest)
		}
		grandchild, start := r.pidIn("grandchild.pid")
		if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		rec.DeadlineAt = time.Now()
		if err := toolwrap.WriteRecord(recordPath(r.dir, r.sid, "orphan"), rec); err != nil {
			t.Fatal(err)
		}
		res := r.result("orphan")
		if res.Status != event.StatusTimeout || !toolwrap.GroupGone(rec.PGID) || toolwrap.Alive(grandchild, start) {
			t.Fatalf("result %+v, group gone %v, grandchild alive %v; want timeout with the whole group gone, toolwrap or not",
				res, toolwrap.GroupGone(rec.PGID), toolwrap.Alive(grandchild, start))
		}
	})
	t.Run("the session's environment only", func(t *testing.T) {
		t.Parallel()
		if os.Getenv("HOME") == "" {
			t.Fatal("this test needs the executor's own environment to hold HOME")
		}
		r := newRig(t)
		run := r.command("env", shellArgs{Command: `env`})
		run.Env["LEGION_SESSION_TOKEN"] = "the-session's"
		if err := r.e.Run(testwait.Context(t), run); err != nil {
			t.Fatal(err)
		}
		got := text(r.result("env"))
		if !strings.Contains(got, "LEGION_SESSION_TOKEN=the-session's\n") || strings.Contains(got, "HOME=") {
			t.Fatalf("the tool's environment is %q; want the session's variables and none of the executor's", got)
		}
	})
	t.Run("standard input", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		if err := r.e.Run(testwait.Context(t), r.command("stdin", shellArgs{Command: `cat`, Stdin: "the input"})); err != nil {
			t.Fatal(err)
		}
		if got := text(r.result("stdin")); got != "the input" {
			t.Fatalf("the tool read %q, want its standard input", got)
		}
	})
}

func TestRunUsesTheRequestedDirectory(t *testing.T) {
	t.Parallel()
	r := newRigIn(t, t.TempDir(), nil)
	dir := r.work
	ctx := testwait.Context(t)
	command := func(call, name, cwd string, args json.RawMessage) command.Run {
		r.log.plan(t, r.sid, call)
		wire, err := json.Marshal(map[string]any{
			"session": r.sid, "epoch": r.epoch, "call": call, "name": name, "reply": int64(1),
			"dir": cwd, "args": args, "env": map[string]string{"PATH": "/usr/bin:/bin"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var run command.Run
		if err := json.Unmarshal(wire, &run); err != nil {
			t.Fatal(err)
		}
		return run
	}
	write := command("write-session-file", "write", dir, json.RawMessage(`{"path":"marker","content":"session"}`))
	if err := r.e.Run(ctx, write); err != nil {
		t.Fatal(err)
	}
	if res := r.result(write.Call); res.Status != event.StatusOK {
		t.Fatalf("file write: %+v", res)
	}
	marker := filepath.Join(dir, "marker")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "session" {
		t.Fatalf("write at %s: %q, %v; want session", marker, data, err)
	}
	sh := command("read-session-file", "sh", dir, json.RawMessage(`{"command":"pwd -P; cat marker"}`))
	if err := r.e.Run(ctx, sh); err != nil {
		t.Fatal(err)
	}
	if got, want := text(r.result(sh.Call)), dir+"\nsession"; got != want {
		t.Errorf("session command output %q, want %q", got, want)
	}
	// A call's right is reserved only for its session's workspace, so each directory below is the
	// workspace of a session of its own: what refuses the Run is then the directory itself, not the
	// reservation's workspace check.
	refusedArgs := json.RawMessage(`{"command":"touch unexpected"}`)
	missing := filepath.Join(dir, "no-directory")
	bad := command("missing-directory", "sh", missing, refusedArgs)
	bad.Session = r.log.session(t, missing)
	r.log.plan(t, bad.Session, bad.Call)
	if err := r.e.Run(ctx, bad); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("Run with invalid directory: %v, want refusal naming %s", err, missing)
	}
	if _, ok := r.log.started(t, bad.Session, bad.Call); ok {
		t.Error("invalid-directory call committed a start")
	}
	t.Run("a final directory the tool user cannot enter is refused in the plain directory words", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root enters a mode 0600 directory")
		}
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0o700); err != nil {
			t.Fatal(err)
		}
		refused := command("locked-directory", "sh", locked, refusedArgs)
		refused.Session = r.log.session(t, locked)
		r.log.plan(t, refused.Session, refused.Call)
		if err := os.Chmod(locked, 0o600); err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("toolwrap: enter directory %q: permission denied", locked)
		if err := r.e.Run(ctx, refused); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("Run in a mode 0600 directory: %v, want an error ending %q", err, want)
		}
		if _, ok := r.log.started(t, refused.Session, refused.Call); ok {
			t.Error("locked-directory call committed a start")
		}
	})
}

func TestReconcileOneMalformedRecordDoesNotHideARunningCall(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("running", waitForGo)
	r.stopRunningToolAtCleanup(r.record("running"))
	path := recordPath(r.dir, r.sid, "malformed")
	if err := os.WriteFile(path, []byte(`{"state":`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{
		Session: r.sid, Epoch: r.epoch, Calls: []string{"malformed", "running"},
	})
	if err != nil || len(got.Missing) != 1 || got.Missing[0] != "malformed" ||
		len(got.Live) != 1 || got.Live[0] != "running" || len(got.Exited) != 0 {
		t.Fatalf("Reconcile answered %+v, %v; want malformed missing and running live", got, err)
	}
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := r.result("running"); res.Status != event.StatusOK || text(res) != "done\n" {
		t.Fatalf("the running call returned %+v; want its successful result", res)
	}
}

func TestToolExitStopsItsGroup(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("background", `sh -c 'trap "echo term > term; exit" TERM; touch ready; while :; do sleep .02; done' &
		echo $! > child.pid
		sh -c 'trap "" TERM; touch stubborn-ready; exec sleep 30' &
		echo $! > stubborn.pid
		while [ ! -e ready ] || [ ! -e stubborn-ready ] || [ ! -e exit ]; do sleep .02; done`)
	child, start := r.pidIn("child.pid")
	stubborn, stubbornStart := r.pidIn("stubborn.pid")
	t.Cleanup(func() {
		if toolwrap.Alive(child, start) {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
		if toolwrap.Alive(stubborn, stubbornStart) {
			_ = syscall.Kill(stubborn, syscall.SIGKILL)
		}
	})
	if err := os.WriteFile(r.file("exit"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := r.result("background"); res.Status != event.StatusOK || toolwrap.Alive(child, start) || toolwrap.Alive(stubborn, stubbornStart) {
		t.Fatalf("normal tool exit left its child running or failed: %+v", res)
	}
	if data, err := os.ReadFile(r.file("term")); err != nil || string(data) != "term\n" {
		t.Fatalf("background child did not get a chance to handle SIGTERM: %q, %v", data, err)
	}
}

func TestKillOfAnExitedRecordStopsItsVerifiedGroup(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	call := "exited"
	r.log.plan(t, r.sid, call)
	cmd := exec.Command("/bin/sh", "-c", treeScript)
	cmd.Dir = r.work
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
	})
	child, childStart := r.pidIn("grandchild.pid")
	t.Cleanup(func() {
		if toolwrap.Alive(child, childStart) {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	})
	pid := cmd.Process.Pid
	start, ok := toolwrap.StartTime(pid)
	if !ok {
		t.Fatal("fixture's group leader vanished")
	}
	path := recordPath(r.dir, r.sid, call)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	record := &toolwrap.Record{State: toolwrap.StateExited, Session: r.sid, Call: call,
		Supervisor: pid, SupervisorStart: start + 1, PID: pid, PGID: pid, Start: start + 1}
	if err := toolwrap.WriteRecord(path, record); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Kill(testwait.Context(t), command.Kill{Session: r.sid, Call: call, Epoch: r.epoch}); err == nil ||
		!toolwrap.Alive(child, childStart) {
		t.Fatalf("Kill trusted an exited record with no matching process identity: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if !toolwrap.Alive(child, childStart) {
		t.Fatal("fixture child did not survive the leader")
	}
	record.GroupRemaining = []toolwrap.ProcessRef{{PID: child, Start: childStart}}
	if err := toolwrap.WriteRecord(path, record); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Kill(testwait.Context(t), command.Kill{Session: r.sid, Call: call, Epoch: r.epoch}); err != nil {
		t.Fatal(err)
	}
	if toolwrap.Alive(child, childStart) {
		t.Fatal("Kill left the exited record's background child running")
	}
}

const treeScript = `sleep 300 & echo $! > grandchild.pid; wait`

// Kill ends the call's whole process group, including the grandchild.
func TestKillCallProcessGroup(t *testing.T) {
	t.Parallel()
	t.Run("leader killed externally", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.run("shell", treeScript)
		grandchild, start := r.pidIn("grandchild.pid")
		t.Cleanup(func() {
			if toolwrap.Alive(grandchild, start) {
				_ = syscall.Kill(grandchild, syscall.SIGKILL)
			}
		})
		started, ok := r.log.started(t, r.sid, "shell")
		if !ok {
			t.Fatal("no tool_started for the call")
		}
		if err := syscall.Kill(started.PID, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if res := r.result("shell"); res.Status != event.StatusError || toolwrap.Alive(grandchild, start) {
			t.Fatalf("killing the shell left its child running or returned the wrong status: %+v", res)
		}
	})
	t.Run("Kill ends every process of the call", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.run("group", treeScript)
		grandchild, start := r.pidIn("grandchild.pid")
		t.Cleanup(func() { _ = syscall.Kill(grandchild, syscall.SIGKILL) })
		if err := r.e.Kill(testwait.Context(t), command.Kill{Session: r.sid, Call: "group", Epoch: r.epoch}); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the grandchild to die", func() bool { return !toolwrap.Alive(grandchild, start) })
		if res := r.result("group"); res.Status != event.StatusCancelled {
			t.Fatalf("result %+v, want cancelled", res)
		}
	})
}

// A Run whose epoch is no longer the session's lease starts nothing: no record, no tool_started,
// and the tool's mark never appears. The control runs the same tool at the live epoch, and the
// mark appears.
func TestAStaleEpochRunStartsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.log.lease(t, r.sid, 2)
	err := r.e.Run(testwait.Context(t), r.command("stale", shellArgs{Command: `touch stale-ran`}))
	if !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("a Run at epoch 1 with the lease at 2 answered %v, want ErrFenced", err)
	}
	if testwait.Holds(500*time.Millisecond, testwait.Poll, func() bool { return fileExists(r.file("stale-ran")) }) {
		t.Fatal("the tool of a stale Run ran")
	}
	if _, ok := r.log.started(t, r.sid, "stale"); ok || r.record("stale") != nil || fileExists(outputPath(r.dir, r.sid, "stale")) {
		t.Fatal("a stale Run left a tool_started, a record or an output file")
	}
	r.epoch = 2
	r.run("live", `touch live-ran`)
	testwait.Eventually(t, "the live Run's tool to run", func() bool { return fileExists(r.file("live-ran")) })
	r.epoch = 1
	if err := r.e.Run(testwait.Context(t), r.command("older", shellArgs{Command: `true`})); !errors.Is(err, command.ErrStale) {
		t.Fatalf("a Run at epoch 1 after one at epoch 2 answered %v, want ErrStale", err)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A new executor over the same directory finds each call where its record leaves it.
func TestReconcileFromRecords(t *testing.T) {
	t.Parallel()
	t.Run("a running call is live and its result comes", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.run("long", waitForGo)
		if state := r.record("long").State; state != toolwrap.StateRunning {
			t.Fatalf("Run returned with the record %s: the session's next command could find a half-started call", state)
		}
		_ = r.e.Close()
		r.e = r.open()
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"long"}})
		if err != nil || len(got.Live) != 1 || got.Live[0] != "long" {
			t.Fatalf("Reconcile answered %+v, %v; want long live", got, err)
		}
		if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if res := r.result("long"); text(res) != "done\n" || res.Status != event.StatusOK {
			t.Fatalf("result %+v, want the attached call's own output and exit", res)
		}
	})
	t.Run("a call that ended while no executor ran is exited and collected", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.run("ended", waitForGo)
		_ = r.e.Close()
		if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "toolwrap to record the exit", func() bool { return r.record("ended").State == toolwrap.StateExited })
		r.e = r.open()
		// Opening the executor resumes a follower for the record, and it may collect the call
		// before Reconcile reads it: the follower writes the result first, then drops the record
		// under the session lock. Reconcile then finds no record and answers missing, as the
		// model's reconciliation does after a forgotten record; the result is already durable,
		// which is what the driver reads next. Either answer is right, and no other is.
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"ended"}})
		switch {
		case err != nil:
			t.Fatalf("Reconcile answered %v; want ended exited, or missing once collected", err)
		case len(got.Exited) == 1 && len(got.Missing) == 0:
		case len(got.Missing) == 1 && len(got.Exited) == 0:
			if _, n, _ := r.log.result(t, r.sid, "ended"); n != 1 {
				t.Fatalf("Reconcile answered ended missing with %d results in the log; missing is right only once the follower collected it", n)
			}
		default:
			t.Fatalf("Reconcile answered %+v; want ended exited, or missing once collected", got)
		}
		if res := r.result("ended"); text(res) != "done\n" || res.Status != event.StatusOK {
			t.Fatalf("result %+v, want the collected output and exit", res)
		}
		testwait.Eventually(t, "the record to go once its result is in the log", func() bool { return r.record("ended") == nil })
		if _, n, _ := r.log.result(t, r.sid, "ended"); n != 1 {
			t.Fatalf("%d results for one call, want 1", n)
		}
	})
	t.Run("a call whose record is gone is missing", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.run("lost", waitForGo)
		_ = r.e.Close()
		rec := r.record("lost")
		_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
		_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
		if err := os.Remove(recordPath(r.dir, r.sid, "lost")); err != nil {
			t.Fatal(err)
		}
		r.e = r.open()
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"lost"}})
		if err != nil || len(got.Missing) != 1 || len(got.Live)+len(got.Exited) != 0 {
			t.Fatalf("Reconcile answered %+v, %v; want lost missing", got, err)
		}
	})
	t.Run("a starting record with no live toolwrap is missing", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		dead := exec.Command("true")
		if err := dead.Run(); err != nil {
			t.Fatal(err)
		}
		path := recordPath(r.dir, r.sid, "unstarted")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := toolwrap.WriteRecord(path, &toolwrap.Record{State: toolwrap.StateStarting, Session: r.sid, Call: "unstarted", Epoch: 1, Supervisor: dead.Process.Pid, SupervisorStart: 1}); err != nil {
			t.Fatal(err)
		}
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"unstarted"}})
		if err != nil || len(got.Missing) != 1 || fileExists(path) {
			t.Fatalf("Reconcile answered %+v, %v, record left %v; want unstarted missing and its record gone", got, err, fileExists(path))
		}
	})
	t.Run("a starting record whose toolwrap lives is live, and its result says the tool did not run", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		stdin, rec := r.held("held", heldTouch, "", nil)
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"held"}})
		if err != nil || len(got.Live) != 1 || got.Live[0] != "held" {
			t.Fatalf("Reconcile answered %+v, %v; want held live while its toolwrap lives", got, err)
		}
		if r.record("held") == nil || !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
			t.Fatal("Reconcile dropped the record or killed the toolwrap of a live starting call")
		}
		_ = stdin.Close()
		r.requireNotStarted("held")
	})
	t.Run("a live starting call that is killed ends as not started", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.held("cancelled", heldTouch, "", nil)
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"cancelled"}})
		if err != nil || len(got.Live) != 1 {
			t.Fatalf("Reconcile answered %+v, %v; want cancelled live", got, err)
		}
		if err := r.e.Kill(testwait.Context(t), command.Kill{Session: r.sid, Call: "cancelled", Epoch: r.epoch}); err != nil {
			t.Fatal(err)
		}
		r.requireNotStarted("cancelled")
	})
	t.Run("a live starting call whose toolwrap is killed ends as not started", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		_, rec := r.held("killed", heldTouch, "", nil)
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"killed"}})
		if err != nil || len(got.Live) != 1 {
			t.Fatalf("Reconcile answered %+v, %v; want killed live", got, err)
		}
		if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		r.requireNotStarted("killed")
	})
	t.Run("lease loss kills nothing", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.run("kept", waitForGo)
		rec := r.record("kept")
		r.log.lease(t, r.sid, 2)
		got, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: 2, Calls: []string{"kept"}})
		if err != nil || len(got.Live) != 1 {
			t.Fatalf("the new driver's Reconcile answered %+v, %v; want kept live", got, err)
		}
		if err := r.e.Kill(testwait.Context(t), command.Kill{Session: r.sid, Call: "kept", Epoch: 1}); !errors.Is(err, command.ErrStale) {
			t.Fatalf("the old driver's Kill answered %v, want ErrStale", err)
		}
		if !toolwrap.Alive(rec.PID, rec.Start) {
			t.Fatal("the tool died when its driver lost the lease")
		}
		if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if res := r.result("kept"); res.Status != event.StatusOK {
			t.Fatalf("result %+v, want ok", res)
		}
	})
}

var heldTouch = []string{"sh", "-c", "touch ran"}

var toolSignals = []string{"SIGPIPE", "SIGHUP", "SIGINT"}

func requireTrapShowsIgnoredAtStart(t *testing.T) {
	t.Helper()
	out, err := exec.CommandContext(testwait.Context(t), "bash", "-c", `trap '' PIPE HUP INT; exec bash -c 'trap -p'`).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range toolSignals {
		if !strings.Contains(string(out), "trap -- '' "+sig+"\n") {
			t.Fatalf("a bash started with %s ignored printed trap -p %q, without it: this bash cannot report a signal ignored at its start", sig, out)
		}
	}
}

func TestTheHeldToolIsToolwrapsOwnChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		argv []string
		file string
		args string
		code int
	}{
		{name: "bash", argv: []string{"bash", "-c", "echo $$; echo $0; trap -p; echo traps end; nosuchcmd\n(\n"}, code: 2},
		{name: "read", file: "read", args: `{"path":"a.txt"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.file == "" {
				requireTrapShowsIgnoredAtStart(t)
			}
			r := newRig(t)
			if tc.file != "" {
				if err := os.WriteFile(r.file("a.txt"), []byte("x\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			stdin, rec := r.held(tc.name, tc.argv, tc.file, []byte(tc.args))
			proc := fmt.Sprintf("/proc/%d", rec.PID)
			want, err := filepath.EvalSymlinks(toolwrapBin)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.Readlink(proc + "/exe"); got != want || err != nil {
				t.Fatalf("held executable = %q, %v; want %q", got, err, want)
			}
			if _, err := io.WriteString(stdin, toolwrap.GoLine); err != nil {
				t.Fatal(err)
			}
			exited := testwait.Until(t, "the tool to exit", func() (*toolwrap.Record, bool) {
				rec := r.record(tc.name)
				return rec, rec != nil && rec.State == toolwrap.StateExited
			})
			if exited.ExitCode == nil || *exited.ExitCode != tc.code {
				t.Fatalf("exit record %+v; want exit code %d", exited, tc.code)
			}
			data, err := os.ReadFile(rec.Output)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			if tc.file != "" {
				if got != "     1\tx\n" {
					t.Fatalf("read output = %q", got)
				}
				return
			}
			head := fmt.Sprintf("%d\nbash\n", rec.PID)
			traps, rest, ok := strings.Cut(strings.TrimPrefix(got, head), "traps end\n")
			if !strings.HasPrefix(got, head) || !ok ||
				!strings.Contains(rest, "line 1: nosuchcmd: command not found") || !strings.Contains(rest, "line 3: syntax error") {
				t.Fatalf("bash output = %q; want original pid, $0, its traps and line numbers", got)
			}
			for _, sig := range toolSignals {
				if strings.Contains(traps, "trap -- '' "+sig+"\n") {
					t.Errorf("the bash tool started with %s ignored; its trap -p:\n%s", sig, traps)
				}
			}
		})
	}
}

func (r *rig) held(call string, argv []string, file string, input []byte) (io.WriteCloser, *toolwrap.Record) {
	r.t.Helper()
	if err := os.MkdirAll(sessionDir(r.dir, r.sid), 0o700); err != nil {
		r.t.Fatal(err)
	}
	r.log.plan(r.t, r.sid, call)
	// Run keeps the call's workspace before toolwrap exists, so a follower can end the call
	// through the fenced door. This toolwrap took no launch right, so the kept attempt names none.
	if err := r.e.keepAttempt(r.sid, call, callAttempt{Dir: r.work}); err != nil {
		r.t.Fatal(err)
	}
	var inputPath string
	if len(input) > 0 {
		inputPath = stdinPath(r.dir, r.sid, call)
		if err := os.WriteFile(inputPath, input, 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	spec, err := json.Marshal(toolwrap.Spec{
		Session: r.sid, Call: call, Epoch: r.epoch, Record: recordPath(r.dir, r.sid, call), Output: outputPath(r.e.cfg.OutputDir, r.sid, call),
		Argv: argv, File: file, Reply: 1, Stdin: inputPath, Env: []string{"LC_ALL=C"}, Dir: r.work, Grace: 500,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	wrap := exec.Command(toolwrapBin)
	wrap.Env = []string{}
	stdin, err := wrap.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	stdout, err := wrap.StdoutPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := wrap.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		_ = stdin.Close()
		_ = wrap.Wait()
	})
	if _, err := stdin.Write(append(spec, '\n')); err != nil {
		r.t.Fatal(err)
	}
	if _, err := bufio.NewReader(stdout).ReadBytes('\n'); err != nil {
		r.t.Fatalf("toolwrap answered nothing: %v", err)
	}
	rec := r.record(call)
	if rec == nil || rec.State != toolwrap.StateStarting {
		r.t.Fatalf("toolwrap left the record %+v, want starting", rec)
	}
	return stdin, rec
}

func (r *rig) requireNotStarted(call string) {
	r.t.Helper()
	res := r.result(call)
	if res.Status != event.StatusNotStarted || !res.Result.IsError || len(res.Result.Content) != 2 ||
		strings.TrimSpace(res.Result.Content[1].Text) == "" || fileExists(r.file("ran")) {
		r.t.Fatalf("result %+v; want status %s, an error with a note", res, event.StatusNotStarted)
	}
	if _, n, _ := r.log.result(r.t, r.sid, call); n != 1 {
		r.t.Fatalf("%d results for %s, want 1", n, call)
	}
	testwait.Eventually(r.t, "the record of "+call+" to go", func() bool { return r.record(call) == nil })
}

// A driver in another process reaches the executor through Handler and Client, with each
// refusal carried as the error it stands for. A request without the executor's bearer token, or
// with another, is refused and starts nothing; the requests with it are the control.
func TestTheClientCarriesTheProtocol(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const token = "the-executor's-token"
	if _, err := command.Handler(r.e, ""); err == nil {
		t.Fatal("a handler with no token was made, which would let every caller in")
	}
	handler, err := command.Handler(r.e, token)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := command.NewClient(server.URL, token, server.Client())
	ctx := testwait.Context(t)
	for _, bearer := range []string{"", "another-token"} {
		run := r.command("unauthorized-"+strconv.Itoa(len(bearer)), shellArgs{Command: `touch unauthorized-ran`})
		if err := command.NewClient(server.URL, bearer, server.Client()).Run(ctx, run); !errors.Is(err, command.ErrUnauthorized) {
			t.Fatalf("a Run with the bearer %q answered %v, want ErrUnauthorized", bearer, err)
		}
		if fileExists(r.file("unauthorized-ran")) || r.record(run.Call) != nil {
			t.Fatalf("a Run with the bearer %q ran its tool or left its record", bearer)
		}
	}
	if err := client.Run(ctx, r.command("remote", shellArgs{Command: waitForGo})); err != nil {
		t.Fatal(err)
	}
	got, err := client.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: 2, Calls: []string{"remote", "unknown"}})
	if err != nil || len(got.Live) != 1 || got.Live[0] != "remote" || len(got.Missing) != 1 || got.Missing[0] != "unknown" {
		t.Fatalf("Reconcile answered %+v, %v; want remote live and unknown missing", got, err)
	}
	if err := client.Kill(ctx, command.Kill{Session: r.sid, Call: "remote", Epoch: 1}); !errors.Is(err, command.ErrStale) {
		t.Fatalf("a stale Kill answered %v, want ErrStale", err)
	}
	if err := client.Run(ctx, r.command("stale", shellArgs{Command: `true`})); !errors.Is(err, command.ErrStale) {
		t.Fatalf("a Run at epoch 1 after epoch 2 answered %v, want ErrStale", err)
	}
	r.epoch = 2
	if err := client.Run(ctx, r.command("fenced", shellArgs{Command: `true`})); !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("a Run at epoch 2 with the lease at 1 answered %v, want ErrFenced", err)
	}
	if err := client.Kill(ctx, command.Kill{Session: r.sid, Call: "remote", Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	if res := r.result("remote"); res.Status != event.StatusCancelled {
		t.Fatalf("result %+v, want cancelled", res)
	}
	r.log.lease(t, r.sid, 2)
	run := r.command("cancelled", shellArgs{Command: `touch cancelled-ran`})
	r.log.cancel(t, r.sid, 1)
	err = client.Run(ctx, run)
	if !errors.Is(err, sessionlog.ErrCancelled) {
		t.Fatalf("a Run of a call whose turn was cancelled answered %v, want ErrCancelled", err)
	}
	// The log refused to reserve the call's attempt, so nothing forked for it. The answer says so,
	// and not that whether anything forked is unknown, which the driver would reconcile.
	if !strings.Contains(err.Error(), "the log refused this attempt of cancelled before anything forked for it") ||
		strings.Contains(err.Error(), "whether anything forked is unknown") {
		t.Fatalf("a Run of a call whose turn was cancelled answered %v; want the log's refusal of this attempt before any fork", err)
	}
	if fileExists(r.file("cancelled-ran")) || r.record("cancelled") != nil {
		t.Fatal("a Run of a cancelled turn's call ran its tool or left its record")
	}
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, "cancelled"); len(rights) != 0 {
		t.Fatalf("the refused Run left the call the rights %v; want none", rights)
	}
}

func TestRunOverHTTPRefusesCallsWithResults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		starts     int
		wantStatus event.ResultStatus
		wantCode   string
		wantErr    error
	}{
		{"previously started", 1, event.StatusOK, "started", sessionlog.ErrStarted},
		{"result without a start", 0, event.StatusNotStarted, "result_exists", sessionlog.ErrResultExists},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			const token = "the-executor's-token"
			handler, err := command.Handler(r.e, token)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)
			client := command.NewClient(server.URL, token, server.Client())
			ctx := testwait.Context(t)

			run := r.command("settled", shellArgs{Command: `touch first-run`})
			if tc.starts > 0 {
				if err := client.Run(ctx, run); err != nil {
					t.Fatalf("first Run: %v", err)
				}
				if res := r.result(run.Call); res.Status != event.StatusOK || !fileExists(r.file("first-run")) {
					t.Fatalf("first Run returned %s, want ok and a mark from the tool", res.Status)
				}
				testwait.Eventually(t, "the finished call's record to go", func() bool { return r.record(run.Call) == nil })
			} else {
				ev, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
					CallID: run.Call, Status: event.StatusNotStarted, Result: event.TextResult("tool never started", true),
				})
				if err != nil {
					t.Fatal(err)
				}
				reporter, err := r.e.credential()
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := r.log.EndNotStarted(ctx, r.sid, reporter, r.epoch, run.Dir, nil, ev); err != nil {
					t.Fatal(err)
				}
			}

			run.Args = json.RawMessage(`{"command":"touch duplicate-ran"}`)
			body, err := json.Marshal(run)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/run", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			var refusal struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || w.Code != http.StatusConflict || refusal.Code != tc.wantCode {
				t.Errorf("POST /run returned %d %s; want 409 with code %q", w.Code, w.Body.String(), tc.wantCode)
			}
			if err := client.Run(ctx, run); !errors.Is(err, tc.wantErr) {
				t.Errorf("Client.Run returned %v; want %v", err, tc.wantErr)
			}
			if testwait.Holds(500*time.Millisecond, testwait.Poll, func() bool { return fileExists(r.file("duplicate-ran")) }) {
				t.Error("the refused Run ran its tool")
			}
			if rec := r.record(run.Call); rec != nil {
				t.Errorf("the refused Run left a record: %+v", rec)
			}
			starts := events(t, r.log, r.sid, event.KindToolStarted, func(b event.ToolStarted) string { return b.CallID }, run.Call)
			if len(starts) != tc.starts {
				t.Errorf("log has %d starts, want %d", len(starts), tc.starts)
			}
			if res, n, _ := r.log.result(t, r.sid, run.Call); n != 1 || res.Status != tc.wantStatus {
				t.Errorf("log has %d results with first status %q; want one %q result", n, res.Status, tc.wantStatus)
			}
		})
	}
}
