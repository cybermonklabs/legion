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
	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// testLogger is a logger of warnings and errors into t's log. A connection or a gateway can log as
// it closes after its test ended, when testing panics on a log call, so lines after the test's
// cleanup are dropped.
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

// The executor of a world starts this package's test binary as its toolwrap, through a link named
// executor.ToolwrapName in a directory of the machine's own: the executor gives toolwrap an empty
// environment, so the binary knows it is toolwrap by its name, and finds the directory where the
// test makes a toolwrap read the end of its input (toolwrapStdin) beside the link, as toolwrapEOF.
// The supervisor starts its held child under the same name, so it also enters TestMain.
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

// toolwrapStdin is a toolwrap's standard input in this test binary. It reads as os.Stdin does,
// and ends once the test creates <dir>/<call>.eof: a toolwrap whose executor dies reads the end of
// its input, and an executor in the test's own process cannot die while its toolwrap waits.
type toolwrapStdin struct {
	dir  string
	line []byte
	call string
	data chan []byte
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
		select {
		case b, ok := <-r.data:
			if !ok {
				return 0, io.EOF
			}
			return copy(p, b), nil
		case <-tick.C:
			if r.dir == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(r.dir, strings.TrimSuffix(r.call, "?")+".eof")); err == nil {
				return 0, io.EOF
			}
		}
	}
}

// errCrash fails a held call as the death of the process that made it would.
var errCrash = errors.New("sim: the process that made this call died")

// database is one migrated harness log for a test: a log whose leases last as long as a test
// needs, a second handle on it whose Renew ends a lease by the database's clock at once, and a pool
// for reading the head row and the clock.
type database struct {
	dsn   string
	log   *sessionlog.PG
	short *sessionlog.PG
	pool  *pgxpool.Pool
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
	short, err := sessionlog.Open(ctx, dsn, sessionlog.Config{Lease: time.Microsecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(short.Close)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &database{dsn: dsn, log: log, short: short, pool: pool}
}

// lease is the session row's lease epoch and whether it is live by the database's clock.
func (db *database) lease(ctx context.Context, sid uuid.UUID) (epoch int64, live bool, err error) {
	err = db.pool.QueryRow(ctx, `select lease_epoch, coalesce(lease_expires_at > clock_timestamp(), false)
		from sessions where id = $1`, sid).Scan(&epoch, &live)
	return epoch, live, err
}

// expire ends the live lease of epoch now, as a holder that stopped renewing sees it run out: a
// Renew through the handle whose lease lasts a microsecond, then a wait until the database's clock
// has passed it.
func (db *database) expire(ctx context.Context, sid uuid.UUID, epoch int64) error {
	if err := db.short.Renew(ctx, sid, epoch); err != nil {
		return fmt.Errorf("end the lease of epoch %d: %w", epoch, err)
	}
	return within(fmt.Sprintf("the lease of epoch %d to run out by the database's clock", epoch), func() bool {
		_, live, err := db.lease(ctx, sid)
		return err == nil && !live
	})
}

// events is every event of the session's log, in order.
func (db *database) events(ctx context.Context, sid uuid.UUID) ([]event.Event, error) {
	return db.log.Range(ctx, sid, 1, 1<<62)
}

// gate holds calls of a part of the harness until the test lets each go on or fails it. A held
// call is keyed by what it is, such as "commit/u1" or "result/c2"; several can wait under one key.
type gate struct {
	mu   sync.Mutex
	held map[string][]chan error
	// seen counts every call that ever reached each key.
	seen map[string]int
}

func newGate() *gate { return &gate{held: map[string][]chan error{}, seen: map[string]int{}} }

// wait holds the caller under key until let releases it, answering the error it was let go with.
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

// count is how many calls wait under key now.
func (g *gate) count(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.held[key])
}

// reached is how many calls ever reached key.
func (g *gate) reached(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.seen[key]
}

// let releases every call held under key with err, and answers how many it released.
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

// letAll releases every held call with err.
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

// tools are the fake tools: a shell that appends its token to a journal outside the harness, so the
// test counts real runs, then waits until the test releases it by creating a file named after the
// token.
type tools struct {
	journal string
	release string
}

func newTools(t *testing.T) *tools {
	t.Helper()
	dir := t.TempDir()
	tl := &tools{journal: filepath.Join(dir, "journal"), release: filepath.Join(dir, "release")}
	if err := os.Mkdir(tl.release, 0o700); err != nil {
		t.Fatal(err)
	}
	return tl
}

// toolArgs are the arguments of every fake tool call: the token the journal records, as the
// replay's own calls name it or as a bash call's command, which the fake model writes.
type toolArgs struct {
	Token   string `json:"token,omitempty"`
	Command string `json:"command,omitempty"`
}

// token is the call's token: its token argument, else its command, else its tool's name.
func (a toolArgs) token(name string) string {
	switch {
	case a.Token != "":
		return a.Token
	case a.Command != "":
		return a.Command
	}
	return name
}

// resolve runs every call as the fake tool, whatever its name.
func (tl *tools) resolve(name string, args json.RawMessage) (executor.Program, error) {
	var a toolArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return executor.Program{}, err
		}
	}
	token := a.token(name)
	script := fmt.Sprintf(`printf '%%s\n' "$1" >> %s
while [ ! -e %s/"$1" ]; do sleep 0.01; done`, shellQuote(tl.journal), shellQuote(tl.release))
	return executor.Program{Argv: []string{"sh", "-c", script, "sh", token}}, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// starts is each token the journal holds, in the order the tools started.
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

// finish lets the tool of token exit 0.
func (tl *tools) finish(token string) error {
	return os.WriteFile(filepath.Join(tl.release, token), nil, 0o600)
}

// execLog is the log as the executor writes it, through a gate: the fenced tool_started commits,
// then waits under "started/<call>" for its process to be released; a tool_result waits under
// "result/<call>" before it commits. Output chunks pass.
type execLog struct {
	log  *sessionlog.PG
	gate *gate
	// hold says whether a call of key waits at the gate; nil holds every one.
	hold func(key string) bool
	// started, when set, is told of each tool_started as it commits, before its tool runs.
	started func(call string, epoch, seq int64)
	// A schedule may hold an already-dispatched store request independently of caller cancellation.
	heldWriteContext context.Context
	heldWriteDone    func()
}

func (l *execLog) held(key string) bool { return l.hold == nil || l.hold(key) }

func (l *execLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	for _, ev := range evs {
		if key := "write/" + callOf(ev); ev.Kind == event.KindToolStarted && l.held(key) {
			if l.heldWriteContext != nil {
				ctx = l.heldWriteContext
				defer l.heldWriteDone()
			}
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

// callOf is the call id of a tool event's body.
func callOf(ev event.Event) string {
	var b struct {
		CallID string `json:"call_id"`
	}
	_ = json.Unmarshal(ev.Body, &b)
	return b.CallID
}

// machine is the executor's machine: its directory of records, its workspace and the executor
// process that serves them, which a test restarts or loses with its records.
type machine struct {
	t    *testing.T
	dir  string
	work string
	// toolwrap is the link to this test binary the executor starts as its toolwrap, and eof the
	// directory beside it where the test makes an orphan toolwrap read the end of its input.
	toolwrap, eof string
	tools         *tools
	log           *execLog

	// mu holds the executor in service: each driver command holds it read-locked from start to
	// end, so stop, which takes it to write, waits for the commands in flight, and an executor
	// never closes, nor a new one opens the directory, under a command.
	mu sync.RWMutex
	ex *executor.Executor
}

// errNoExecutor is a driver command while no executor serves the machine, as a dead executor's
// client meets it.
var errNoExecutor = errors.New("sim: no executor serves the machine")

// current is the executor that serves the machine now, nil while none does.
func (m *machine) current() *executor.Executor {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ex
}

// serve runs a driver's command on the executor that serves the machine, holding it in service
// until the command returns.
func (m *machine) serve(command func(*executor.Executor) error) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.ex == nil {
		return errNoExecutor
	}
	return command(m.ex)
}

// stop takes the machine's executor out of service once no driver command is in it: from then
// until start, current answers nil and serve errNoExecutor.
func (m *machine) stop() *executor.Executor {
	m.mu.Lock()
	defer m.mu.Unlock()
	ex := m.ex
	m.ex = nil
	return ex
}

// newest is the epoch the executor's file keeps as the session's newest, 0 for none.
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

// start opens an executor over the machine's directory, which resumes every call its records hold.
func (m *machine) start() {
	m.t.Helper()
	ex, err := executor.New(executor.Config{
		ID: "sim-executor", Dir: m.dir, Workdir: m.work, Toolwrap: m.toolwrap,
		Resolve: m.tools.resolve, Log: m.log, Start: procgroup.NoReaper,
		Grace: 200 * time.Millisecond, Poll: 10 * time.Millisecond, Logf: m.t.Logf,
	})
	if err != nil {
		m.t.Fatal(err)
	}
	m.mu.Lock()
	m.ex = ex
	m.mu.Unlock()
}

// restart is an executor process that dies and starts again: toolwrap and the records stay.
func (m *machine) restart() { m.restartWith(nil) }

// restartWith is restart with down run while no executor serves the machine.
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

// lose is the machine dying with its processes and records, and a new one taking its place.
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

// killAll kills each toolwrap and tool group the machine's records name.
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

// records is every record the machine holds.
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

// record is the machine's record of call, nil for none.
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

// gatewayLog is the log as the gateway writes it, through a gate: an input waits under
// "commit/<delivery>" before it commits, and under "ack/<delivery>" after, before the gateway may
// answer its client. Cancel requests pass. hold says whether an input waits; nil holds each one.
type gatewayLog struct {
	gateway.Log
	gate *gate
	hold func(key string) bool
	// after, when set, is asked after each input commits; an error it answers is the gateway's
	// answer to its client, as when the answer to the commit is lost.
	after func(delivery string) error
	// dup, when set, is told of each delivery the log already held, before its client's answer.
	dup func(delivery string)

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

// front is the gateway and one client connected to it over a pipe, as a client that starts the
// harness as its child does.
type front struct {
	t      *testing.T
	ctx    context.Context
	g      *gateway.Gateway
	log    *gatewayLog
	client *acpClient
	cancel context.CancelFunc
}

var simOwner = event.Person("test-owner@example.com")

type sessionRole string

const (
	sourceRole sessionRole = "P"
	forkRole   sessionRole = "F"
	childRole  sessionRole = "K"
)

func (w *simWorld) join(role sessionRole, sid uuid.UUID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sessions == nil {
		w.sessions = make(map[uuid.UUID]sessionRole)
	}
	w.sessions[sid] = role
}

func (w *simWorld) role(sid uuid.UUID) sessionRole {
	if sid == w.sid {
		return sourceRole
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sessions[sid]
}

func (w *simWorld) owns(sid uuid.UUID) bool { return w.role(sid) != "" }

func (f *front) forkAt(source uuid.UUID, seq int64, cwd string) uuid.UUID {
	f.t.Helper()
	req := acp.UnstableForkSessionRequest{SessionId: acp.SessionId(source.String()), Cwd: cwd, McpServers: []acp.McpServer{}}
	if err := req.Meta.Set(legionacp.KeyCursor, fmt.Sprintf("after:%d", seq)); err != nil {
		f.t.Fatal(err)
	}
	if err := req.Meta.Set(legionacp.KeyWorkspace, "shared"); err != nil {
		f.t.Fatal(err)
	}
	fork, err := f.client.conn.UnstableForkSession(f.ctx, req)
	if err != nil {
		f.t.Fatalf("fork %s at %d: %v", source, seq, err)
	}
	return uuid.MustParse(string(fork.SessionId))
}

func newFront(t *testing.T, log *gatewayLog, executorName string) *front {
	t.Helper()
	ctx := testwait.Context(t)
	g, err := gateway.New(ctx, log, gateway.Options{Agent: "sim", Executor: executorName, Version: "sim", Logger: testLogger(t), StdioActor: simOwner})
	if err != nil {
		t.Fatal(err)
	}
	f := &front{t: t, ctx: ctx, g: g, log: log}
	f.dial()
	return f
}

// dial connects a new client, ending the connection of the one before.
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

// newSession is session/new with cwd as its workspace.
func (f *front) newSession(cwd string) uuid.UUID {
	f.t.Helper()
	resp, err := f.client.conn.NewSession(f.ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		f.t.Fatal(err)
	}
	return uuid.MustParse(string(resp.SessionId))
}

// submit sends a wake input of deliveryID by the Legion submit method and answers on done.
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

// cancelTurn is session/cancel.
func (f *front) cancelTurn(sid uuid.UUID) error {
	return f.client.conn.Cancel(f.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())})
}

// acpClient is the client side of an ACP connection; it answers no request of the agent's.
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

// mustEvent is event.New, failing the test on an error.
func mustEvent(t *testing.T, kind event.Kind, author event.Author, body any) event.Event {
	t.Helper()
	ev, err := event.New(kind, author, body)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}
