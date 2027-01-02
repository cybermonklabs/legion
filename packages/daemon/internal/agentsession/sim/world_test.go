//go:build linux

package sim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	execcmd "github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func testLogger(t testing.TB) *slog.Logger {
	l := &testLog{t: t}
	t.Cleanup(func() { l.done.Store(true) })
	return slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

type testLog struct {
	t    testing.TB
	done atomic.Bool
}

func (l *testLog) Write(p []byte) (int, error) {
	if !l.done.Load() {
		l.t.Log(strings.TrimRight(string(p), "\n"))
	}
	return len(p), nil
}

// toolwrapEOF names the directory, beside the simulated toolwrap, where the replay controls when a
// held toolwrap reads the end of its gate. "<call>.eof" ends the gate now. "<call>.held" marks a
// toolwrap the model holds across an executor crash: the executor's end of the gate closes as the
// executor closes, as a crashed process's would, but the model's toolwrap reads that end only at
// its toolwrapGateClosed, so this toolwrap waits for "<call>.eof" instead.
const toolwrapEOF = "eof"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == executor.ToolwrapName {
		if code, ok := toolwrap.RunHeld(os.Args[1:], filetool.Main); ok {
			os.Exit(code)
		}
		os.Exit(toolwrap.Main(&toolwrapStdin{dir: filepath.Join(filepath.Dir(os.Args[0]), toolwrapEOF)}, os.Stdout))
	}
	os.Exit(testwait.Run(m))
}

type toolwrapStdin struct {
	dir    string
	line   []byte
	call   string
	data   chan []byte
	closed bool
}

func (r *toolwrapStdin) Read(p []byte) (int, error) {
	if r.call == "" {
		n, err := os.Stdin.Read(p)
		r.line = append(r.line, p[:n]...)
		if i := bytes.IndexByte(r.line, '\n'); i >= 0 {
			var spec toolwrap.Spec
			_ = json.Unmarshal(r.line[:i], &spec)
			r.call = spec.Call + "?"
		}
		return n, err
	}
	if r.data == nil {
		r.data = make(chan []byte)
		go func() {
			defer close(r.data)
			for {
				buf := make([]byte, 4096)
				n, err := os.Stdin.Read(buf)
				if n > 0 {
					r.data <- buf[:n]
				}
				if err != nil {
					return
				}
			}
		}()
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		data := r.data
		if r.closed {
			data = nil
		}
		select {
		case b, ok := <-data:
			if !ok {
				if r.dir != "" && r.marked("held") {
					r.closed = true
					continue
				}
				return 0, io.EOF
			}
			return copy(p, b), nil
		case <-tick.C:
			if r.dir == "" {
				continue
			}
			if r.marked("eof") {
				return 0, io.EOF
			}
		}
	}
}

func (r *toolwrapStdin) marked(kind string) bool {
	_, err := os.Stat(filepath.Join(r.dir, strings.TrimSuffix(r.call, "?")+"."+kind))
	return err == nil
}

var errCrash = errors.New("sim: the process that made this call died")

type database struct {
	dsn string
	log *sessionlog.PG
	// exec is the log the simulated executor writes through: a fresh login holding
	// agentsession_executor and nothing else, so the run meets the grants production gives an
	// executor rather than the owner's rights. A check the owner may run and the executor may
	// not - the row-share lock the tool-start trigger takes - fails here and nowhere else.
	exec *sessionlog.PG
	pool *pgxpool.Pool
}

func openDatabase(t *testing.T, lease time.Duration) *database {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sim")
	log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{Lease: lease})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exec := sessionlog.OpenLoginForTest(t, ctx, log, dsn, "agentsession_executor")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &database{dsn: dsn, log: log, exec: exec, pool: pool}
}

func (db *database) lease(ctx context.Context, sid uuid.UUID) (epoch int64, live bool, err error) {
	err = db.pool.QueryRow(ctx, `select lease_epoch, coalesce(lease_expires_at > clock_timestamp(), false)
		from sessions where id = $1`, sid).Scan(&epoch, &live)
	return epoch, live, err
}

func (db *database) expire(ctx context.Context, sid uuid.UUID, epoch int64) error {
	tag, err := db.pool.Exec(ctx, `update sessions set lease_expires_at = clock_timestamp()
		where id = $1 and lease_epoch = $2 and lease_expires_at > clock_timestamp()`, sid, epoch)
	if err != nil {
		return fmt.Errorf("expire the lease of epoch %d: %w", epoch, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("expire the live lease %s/%d: updated %d rows, want 1", sid, epoch, tag.RowsAffected())
	}
	return nil
}

func (db *database) events(ctx context.Context, sid uuid.UUID) ([]event.Event, error) {
	return db.log.Range(ctx, sid, 1, 1<<62)
}

type gate struct {
	mu   sync.Mutex
	held map[string][]chan error
	seen map[string]int
}

func newGate() *gate { return &gate{held: map[string][]chan error{}, seen: map[string]int{}} }

func (g *gate) wait(ctx context.Context, key string) error {
	ch := make(chan error, 1)
	g.mu.Lock()
	g.held[key] = append(g.held[key], ch)
	g.seen[key]++
	g.mu.Unlock()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		g.mu.Lock()
		g.held[key] = slices.DeleteFunc(g.held[key], func(c chan error) bool { return c == ch })
		g.mu.Unlock()
		return ctx.Err()
	}
}

func (g *gate) count(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.held[key])
}

func (g *gate) reached(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.seen[key]
}

func (g *gate) let(key string, err error) int {
	g.mu.Lock()
	chs := g.held[key]
	delete(g.held, key)
	g.mu.Unlock()
	for _, ch := range chs {
		ch <- err
	}
	return len(chs)
}

func (g *gate) letAll(err error) {
	g.mu.Lock()
	keys := make([]string, 0, len(g.held))
	for key := range g.held {
		keys = append(keys, key)
	}
	g.mu.Unlock()
	for _, key := range keys {
		g.let(key, err)
	}
}

type tools struct {
	journal string
	release string
	// pids is where each started tool appends "<token> <pid>" before it blocks, so a watcher can
	// read the tool's parent from /proc while the tool is still held.
	pids string
	// descendants is where a "spawn" tool appends "held <pid>" for a child it keeps and
	// "escaped <pid>" for a process it double-forks into a session of its own, out of its tree.
	descendants string
}

func newTools(t *testing.T) *tools {
	t.Helper()
	dir := t.TempDir()
	tl := &tools{journal: filepath.Join(dir, "journal"), release: filepath.Join(dir, "release"),
		pids: filepath.Join(dir, "pids"), descendants: filepath.Join(dir, "descendants")}
	if err := os.Mkdir(tl.release, 0o700); err != nil {
		t.Fatal(err)
	}
	return tl
}

type toolArgs struct {
	Token   string `json:"token,omitempty"`
	Command string `json:"command,omitempty"`
}

func (a toolArgs) token(name string) string {
	switch {
	case a.Token != "":
		return a.Token
	case a.Command != "":
		return a.Command
	}
	return name
}

func (tl *tools) resolve(name string, args json.RawMessage) (execcmd.Program, error) {
	var a toolArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return execcmd.Program{}, err
		}
	}
	token := a.token(name)
	// A token starting "spawn" also leaves two processes behind it: a held child, and an escaped
	// descendant that double-forks into a session of its own, so it is reparented out of the tool's
	// tree but stays inside the call's cgroup leaf. Only a kill of the group ends it.
	spawn := ""
	if strings.HasPrefix(token, "spawn") {
		// The path goes through the environment: the escaped descendant's script is single-quoted,
		// and the path's own quoting cannot nest inside it.
		spawn = fmt.Sprintf(`SIM_DESCENDANTS=%s; export SIM_DESCENDANTS
sleep 600 </dev/null >/dev/null 2>&1 &
printf 'held %%s\n' "$!" >> "$SIM_DESCENDANTS"
( setsid sh -c 'printf "escaped %%s\n" "$$" >> "$SIM_DESCENDANTS"; exec sleep 600' </dev/null >/dev/null 2>&1 & )
`, shellQuote(tl.descendants))
	}
	script := fmt.Sprintf(`printf '%%s %%s\n' "$1" "$$" >> %s
printf '%%s\n' "$1" >> %s
%swhile [ ! -e %s/"$1" ]; do sleep 0.01; done`, shellQuote(tl.pids), shellQuote(tl.journal), spawn, shellQuote(tl.release))
	return execcmd.Program{Argv: []string{"sh", "-c", script, "sh", token}}, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (tl *tools) starts() ([]string, error) {
	f, err := os.Open(tl.journal)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out, sc.Err()
}

func (tl *tools) finish(token string) error {
	return os.WriteFile(filepath.Join(tl.release, token), nil, 0o600)
}

type execLog struct {
	log     *sessionlog.PG
	gate    *gate
	hold    func(key string) bool
	started func(call string, epoch, seq int64)
	// prestart, when set, is called with each tool_started before the row is written. The
	// executor keeps the tool's child held until that write commits, so the child is live and has
	// not run the tool yet, whatever happens to it afterwards.
	prestart func(ev event.Event)
	// evidence, when set, is called after each evidence row the log accepted, with the reporter
	// that sent it, so a schedule can send the same observation again under its challenge.
	evidence func(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event, seq int64)
	// consume, when set, is called with each launch ticket's forker before the consume reaches
	// the log, and may hold it there.
	consume func(ctx context.Context, sid uuid.UUID, f sessionlog.Forker)
}

func (l *execLog) held(key string) bool { return l.hold == nil || l.hold(key) }

func (l *execLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	for _, ev := range evs {
		if ev.Kind == event.KindToolStarted && l.prestart != nil {
			l.prestart(ev)
		}
		if key := "write/" + callOf(ev); ev.Kind == event.KindToolStarted && l.held(key) {
			if err := l.gate.wait(ctx, key); err != nil {
				return nil, err
			}
		}
	}
	seqs, err := l.log.Write(ctx, sid, epoch, evs...)
	if err != nil {
		return nil, err
	}
	for i, ev := range evs {
		if ev.Kind != event.KindToolStarted {
			continue
		}
		if l.started != nil {
			l.started(callOf(ev), epoch, seqs[i])
		}
		key := "started/" + callOf(ev)
		if l.held(key) {
			if err := l.gate.wait(ctx, key); err != nil {
				return nil, err
			}
		}
	}
	return seqs, nil
}

// AppendResult holds a result under "result/<call>" before it commits and under "forget/<call>"
// after, so the executor, which deletes a call's record once the log holds its result, keeps the
// record until the test lets it go.
func (l *execLog) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	var results []string
	for _, ev := range evs {
		if ev.Kind != event.KindToolResult {
			continue
		}
		results = append(results, callOf(ev))
		key := "result/" + callOf(ev)
		if l.held(key) {
			if err := l.gate.wait(ctx, key); err != nil {
				return nil, err
			}
		}
	}
	seqs, err := l.log.AppendResult(ctx, sid, evs...)
	if err != nil {
		return nil, err
	}
	for _, call := range results {
		if key := "forget/" + call; l.held(key) {
			if err := l.gate.wait(ctx, key); err != nil {
				return nil, err
			}
		}
	}
	return seqs, nil
}

// EndNotStarted is the fenced door for a not_started result, held like AppendResult: under
// "result/<call>" before it commits and under "forget/<call>" after.
func (l *execLog) EndNotStarted(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, dir string, attempt *sessionlog.NotStartedAttempt, result event.Event) (int64, bool, error) {
	call := callOf(result)
	if key := "result/" + call; l.held(key) {
		if err := l.gate.wait(ctx, key); err != nil {
			return 0, false, err
		}
	}
	seq, inserted, err := l.log.EndNotStarted(ctx, sid, reporter, epoch, dir, attempt, result)
	if err != nil {
		return 0, false, err
	}
	if key := "forget/" + call; l.held(key) {
		if err := l.gate.wait(ctx, key); err != nil {
			return 0, false, err
		}
	}
	return seq, inserted, nil
}

// FullChunks counts the call's chunks of size bytes that the log holds, as the log itself does: a
// follower that starts again after the executor restarts reads on after them.
func (l *execLog) FullChunks(ctx context.Context, sid uuid.UUID, callID string, size int) (int, error) {
	return l.log.FullChunks(ctx, sid, callID, size)
}

func (l *execLog) Head(ctx context.Context, sid uuid.UUID) (sessionlog.Head, error) {
	return l.log.Head(ctx, sid)
}

func (l *execLog) CanStopToolSession(ctx context.Context, sid uuid.UUID, epoch int64) (bool, error) {
	return l.log.CanStopToolSession(ctx, sid, epoch)
}

func (l *execLog) IncarnationPlacement(ctx context.Context, executorID string, incarnation uuid.UUID) (sessionlog.Placement, error) {
	return l.log.IncarnationPlacement(ctx, executorID, incarnation)
}

// The four launch-ticket calls go straight to the executor's own login. They carry no hold of
// their own: the faults the schedules inject sit on the writes around a start (write/, started/,
// result/, forget/), and a ticket call that the wrapper answered itself would be a fake outcome.
// Forwarding them unchanged is what lets the log's own rules - a stale generation, a sealed
// instance, a second consume - refuse the start the way they refuse it in production.
func (l *execLog) ReserveToolAttempt(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, req sessionlog.LaunchRequest) (sessionlog.LaunchTicket, error) {
	return l.log.ReserveToolAttempt(ctx, sid, reporter, epoch, req)
}

func (l *execLog) ConsumeLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, f sessionlog.Forker) (bool, error) {
	if l.consume != nil {
		l.consume(ctx, sid, f)
	}
	return l.log.ConsumeLaunchTicket(ctx, sid, reporter, attemptID, launcherID, f)
}

func (l *execLog) AbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, proof string) error {
	return l.log.AbortLaunchTicket(ctx, sid, reporter, attemptID, launcherID, proof)
}

func (l *execLog) HandoffLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, child sessionlog.Forker) error {
	return l.log.HandoffLaunchTicket(ctx, sid, reporter, attemptID, launcherID, detail, child)
}

func (l *execLog) ExecFailedLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, leaf uint64) error {
	return l.log.ExecFailedLaunchTicket(ctx, sid, reporter, attemptID, launcherID, detail, leaf)
}

func (l *execLog) AdoptLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper, child sessionlog.Forker) error {
	return l.log.AdoptLaunchTicket(ctx, sid, reporter, original, attemptID, launcherID, detail, reaper, child)
}

func (l *execLog) AdoptAbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, proof string, reaper sessionlog.Forker) error {
	return l.log.AdoptAbortLaunchTicket(ctx, sid, reporter, original, attemptID, launcherID, proof, reaper)
}

func (l *execLog) AdoptExecFailedLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper sessionlog.Forker, leaf uint64) error {
	return l.log.AdoptExecFailedLaunchTicket(ctx, sid, reporter, original, attemptID, launcherID, detail, reaper, leaf)
}

func (l *execLog) OpenLaunchTickets(ctx context.Context, sid uuid.UUID, executorID string, incarnation uuid.UUID) ([]sessionlog.OpenTicket, error) {
	return l.log.OpenLaunchTickets(ctx, sid, executorID, incarnation)
}

func (l *execLog) LaunchRight(ctx context.Context, sid, attempt uuid.UUID) (sessionlog.LaunchRight, error) {
	return l.log.LaunchRight(ctx, sid, attempt)
}

// The stop path goes to the executor's own login too, unanswered by the wrapper: a pending stop,
// a drain challenge and each evidence row are the log's to accept or refuse.
func (l *execLog) StopStatus(ctx context.Context, sid uuid.UUID) (sessionlog.StopStatus, error) {
	return l.log.StopStatus(ctx, sid)
}

func (l *execLog) ConfirmDrained(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, req sessionlog.DrainRequest) (sessionlog.Drain, error) {
	return l.log.ConfirmDrained(ctx, sid, reporter, req)
}

func (l *execLog) AppendEvidence(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event) (int64, error) {
	seq, err := l.log.AppendEvidence(ctx, sid, reporter, ev)
	if err == nil && l.evidence != nil {
		l.evidence(ctx, sid, reporter, ev, seq)
	}
	return seq, err
}

func callOf(ev event.Event) string {
	var b struct {
		CallID string `json:"call_id"`
	}
	_ = json.Unmarshal(ev.Body, &b)
	return b.CallID
}

type machine struct {
	t             *testing.T
	dir           string
	work          string
	toolwrap, eof string
	tools         *tools
	log           *execLog

	mu sync.RWMutex
	ex *executor.Executor
	// incarnations is every executor incarnation this machine registered, in creation order. The
	// replay numbers a launch row's incarnation by it, as the model numbers its own.
	incarnations []uuid.UUID
}

// incarnationIndex is an incarnation's 1-based place in creation order, 0 if this machine never
// registered it.
func (m *machine) incarnationIndex(id uuid.UUID) int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return int64(slices.Index(m.incarnations, id) + 1)
}

var errNoExecutor = errors.New("sim: no executor serves the machine")

func (m *machine) current() *executor.Executor {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ex
}

func (m *machine) serve(command func(*executor.Executor) error) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.ex == nil {
		return errNoExecutor
	}
	return command(m.ex)
}

func (m *machine) stop() *executor.Executor {
	m.mu.Lock()
	defer m.mu.Unlock()
	ex := m.ex
	m.ex = nil
	return ex
}

func (m *machine) newest(sid uuid.UUID) (int64, error) {
	data, err := os.ReadFile(filepath.Join(m.dir, sid.String(), "epoch"))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
}

func newMachine(t *testing.T, log *execLog, tl *tools) *machine {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	m := &machine{t: t, dir: t.TempDir(), work: t.TempDir(), toolwrap: filepath.Join(bin, executor.ToolwrapName),
		eof: filepath.Join(bin, toolwrapEOF), tools: tl, log: log}
	if err := os.Symlink(self, m.toolwrap); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.eof, 0o700); err != nil {
		t.Fatal(err)
	}
	m.start()
	t.Cleanup(func() {
		if ex := m.stop(); ex != nil {
			_ = ex.Close()
		}
		m.killAll()
	})
	return m
}

// reaperBinary is the legion-toolreap the executor forks tools through. A deployed harness finds
// it beside its own executable; the simulation runs the executor inside the test binary, where
// nothing is beside it, so the path is named. ImplA4 measured the alternative at
// c4565f9ab5d197567bb39863d8a3e9d3c1424481: Run refuses before any fork with "executor: the
// reaper binary: stat ...: no such file or directory", which is a configuration gap and not a
// fault of the run.
func reaperBinary(t *testing.T) string {
	t.Helper()
	named := os.Getenv("LEGION_TEST_TOOLREAP")
	if named == "" {
		t.Fatal("set LEGION_TEST_TOOLREAP to a built legion-toolreap: the executor forks every tool through it, " +
			"and the simulation has no release layout to find it in. Build //packages/daemon/cmd/legion-toolreap.")
	}
	// go test gives an absolute path; Bazel gives $(rlocationpath ...), a path relative to the
	// runfiles tree, which the executor test resolves the same way.
	if filepath.IsAbs(named) {
		if _, err := os.Stat(named); err != nil {
			t.Fatalf("the reaper binary LEGION_TEST_TOOLREAP names: %v", err)
		}
		return named
	}
	path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), named)
	if err != nil {
		t.Fatalf("the reaper runfile LEGION_TEST_TOOLREAP names: %v", err)
	}
	return path
}

func (m *machine) start() {
	m.t.Helper()
	const executorID = "sim-executor"
	// The delegated subtree a hosted guest is given. Empty, the executor names its own cgroup by
	// the kernel's ID as a shared scope, holds no descriptor to it, and EndProcesses refuses with
	// ErrSharedCgroup, which is right for a host where that cgroup holds everything else too: a
	// stop schedule cannot complete there.
	root := os.Getenv("LEGION_TEST_CGROUP_ROOT")
	ex, err := executor.New(executor.Config{
		ID: executorID, Dir: m.dir, Toolwrap: m.toolwrap, Reaper: reaperBinary(m.t), Token: "test",
		CgroupRoot: root, TrustReadOnlyUnmapped: true,
		Resolve: m.tools.resolve, Log: m.log, Start: procgroup.NoReaper,
		Grace: 200 * time.Millisecond, Poll: 10 * time.Millisecond, Logf: m.t.Logf,
	})
	if err != nil {
		m.t.Fatal(err)
	}
	// The registration says what this executor can give, as a deployed one's does: group evidence
	// only with a delegated subtree. A replacement decides by it whether an earlier incarnation's
	// cgroup was a session's own, so claiming reaper evidence for a shared scope would let a
	// restart treat the shared cgroup as a session's.
	evidence, reasons := executor.EvidenceReaper, []string(nil)
	if root == "" {
		evidence, reasons = executor.EvidenceFenceOnly, []string{"the simulation has no delegated cgroup v2 subtree"}
	}
	incarnation, err := m.log.log.RegisterExecutor(testwait.Context(m.t), sessionlog.Registration{
		Executor: sessionlog.Executor{ID: executorID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
		HostRef:  "host:sim:boot", Evidence: evidence, EvidenceReasons: reasons, RecordDirID: uuid.New(),
	})
	if err != nil {
		_ = ex.Close()
		m.t.Fatal(err)
	}
	ex.BindRegistration(incarnation)
	m.mu.Lock()
	m.ex = ex
	m.incarnations = append(m.incarnations, incarnation)
	m.mu.Unlock()
}

func (m *machine) restart() { m.restartWith(nil) }

func (m *machine) restartWith(down func()) {
	m.t.Helper()
	if err := m.stop().Close(); err != nil {
		m.t.Fatal(err)
	}
	if down != nil {
		down()
	}
	m.start()
}

func (m *machine) lose() {
	m.t.Helper()
	if err := m.stop().Close(); err != nil {
		m.t.Fatal(err)
	}
	m.killAll()
	if err := os.RemoveAll(m.dir); err != nil {
		m.t.Fatal(err)
	}
	m.start()
}

func (m *machine) killAll() {
	for _, rec := range m.records() {
		if rec.Supervisor > 0 {
			_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
		}
		if rec.PGID > 0 {
			_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
		}
	}
}

func (m *machine) records() []toolwrap.Record {
	var out []toolwrap.Record
	sessions, _ := os.ReadDir(m.dir)
	for _, s := range sessions {
		if !s.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(m.dir, s.Name()))
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".json") || strings.HasPrefix(f.Name(), ".") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(m.dir, s.Name(), f.Name()))
			if err != nil {
				continue
			}
			var rec toolwrap.Record
			if json.Unmarshal(data, &rec) == nil {
				out = append(out, rec)
			}
		}
	}
	return out
}

func (m *machine) record(sid uuid.UUID, call string) *toolwrap.Record {
	data, err := os.ReadFile(filepath.Join(m.dir, sid.String(), call+".json"))
	if err != nil {
		return nil
	}
	var rec toolwrap.Record
	if json.Unmarshal(data, &rec) != nil {
		return nil
	}
	return &rec
}

type gatewayLog struct {
	gateway.Log
	gate  *gate
	hold  func(key string) bool
	after func(delivery string) error
	dup   func(delivery string)

	mu        sync.Mutex
	committed map[string]int64
}

func (l *gatewayLog) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts sessionlog.AppendOpts) (int64, bool, error) {
	if in.Kind != event.KindInput {
		return l.Log.AppendInput(ctx, sid, actor, in, opts)
	}
	body, err := event.Decode[event.Input](in.Body)
	if err != nil {
		return 0, false, err
	}
	u := body.DeliveryID
	if l.hold == nil || l.hold("commit/"+u) {
		if err := l.gate.wait(ctx, "commit/"+u); err != nil {
			return 0, false, err
		}
	}
	seq, dup, err := l.Log.AppendInput(ctx, sid, actor, in, opts)
	if err != nil {
		return 0, false, err
	}
	l.mu.Lock()
	if l.committed == nil {
		l.committed = map[string]int64{}
	}
	l.committed[u] = seq
	l.mu.Unlock()
	if dup && l.dup != nil {
		l.dup(u)
	}
	if l.after != nil {
		if err := l.after(u); err != nil {
			return 0, false, err
		}
	}
	if l.hold == nil || l.hold("ack/"+u) {
		if err := l.gate.wait(ctx, "ack/"+u); err != nil {
			return 0, false, err
		}
	}
	return seq, dup, nil
}

type front struct {
	t      *testing.T
	ctx    context.Context
	g      *gateway.Gateway
	log    *gatewayLog
	client *acpClient
	cancel context.CancelFunc
}

var simOwner = event.Person("test-owner@example.com")

func newFront(t *testing.T, ctx context.Context, log *gatewayLog, executorName string) *front {
	t.Helper()
	g, err := gateway.New(ctx, log, gateway.Options{Agent: "sim", Executor: executorName, Version: "sim", Logger: testLogger(t), StdioActor: simOwner})
	if err != nil {
		t.Fatal(err)
	}
	f := &front{t: t, ctx: ctx, g: g, log: log}
	f.dial()
	return f
}

func (f *front) dial() {
	f.t.Helper()
	if f.cancel != nil {
		f.cancel()
	}
	ctx, cancel := context.WithCancel(f.ctx)
	agentEnd, clientEnd := net.Pipe()
	go func() { _ = f.g.ServeStdio(ctx, agentEnd, agentEnd) }()
	go func() {
		<-ctx.Done()
		_ = clientEnd.Close()
		_ = agentEnd.Close()
	}()
	f.cancel = cancel
	f.client = &acpClient{}
	f.client.conn = acp.NewClientSideConnection(f.client, clientEnd, clientEnd)
	f.client.conn.SetLogger(testLogger(f.t))
	req := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if err := req.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.client.conn.Initialize(ctx, req); err != nil {
		f.t.Fatal(err)
	}
}

func (f *front) newSession(cwd string) uuid.UUID {
	f.t.Helper()
	resp, err := f.client.conn.NewSession(f.ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		f.t.Fatal(err)
	}
	return uuid.MustParse(string(resp.SessionId))
}

func (f *front) submit(sid uuid.UUID, deliveryID, text string) <-chan submitted {
	done := make(chan submitted, 1)
	conn := f.client.conn
	wake := true
	go func() {
		raw, err := conn.CallExtension(f.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
			SessionID: sid.String(), Prompt: []acp.ContentBlock{acp.TextBlock(text)}, DeliveryID: deliveryID, Wake: &wake,
		})
		var res legionacp.SubmitResult
		if err == nil {
			err = json.Unmarshal(raw, &res)
		}
		done <- submitted{res: res, err: err}
	}()
	return done
}

type submitted struct {
	res legionacp.SubmitResult
	err error
}

func (f *front) cancelTurn(sid uuid.UUID) error {
	return f.client.conn.Cancel(f.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())})
}

// stop asks the gateway to stop the session, as an owner's client does.
func (f *front) stop(sid uuid.UUID, deliveryID string) (legionacp.StopResult, error) {
	raw, err := f.client.conn.CallExtension(f.ctx, legionacp.MethodStop, legionacp.StopParams{
		SessionID: sid.String(), DeliveryID: deliveryID, Reason: "sim stop schedule",
	})
	var res legionacp.StopResult
	if err == nil {
		err = json.Unmarshal(raw, &res)
	}
	return res, err
}

type acpClient struct {
	conn *acp.ClientSideConnection
}

func (c *acpClient) SessionUpdate(context.Context, acp.SessionNotification) error { return nil }

func (c *acpClient) HandleExtensionMethod(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}

func (c *acpClient) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (c *acpClient) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsReadTextFile)
}

func (c *acpClient) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsWriteTextFile)
}

func (c *acpClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalCreate)
}

func (c *acpClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalOutput)
}

func (c *acpClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalRelease)
}

func (c *acpClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalWaitForExit)
}

func (c *acpClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalKill)
}

func (c *acpClient) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound(acp.ClientMethodElicitationCreate)
}

func (c *acpClient) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func mustEvent(t *testing.T, kind event.Kind, author event.Author, body any) event.Event {
	t.Helper()
	ev, err := event.New(kind, author, body)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}
