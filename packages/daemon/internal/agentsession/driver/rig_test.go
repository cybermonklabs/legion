//go:build linux

package driver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	toolwrapBinEnv = "LEGION_TEST_TOOLWRAP"
	reaperBinEnv   = "LEGION_TEST_TOOLREAP"
)

var (
	toolwrapBin string
	reaperBin   string
)

// execToken is the bearer the rig's executor presents. The log authenticates every admission
// against the token its registration carries, so the executor's own token must be the same one.
const execToken = "token"

const driverDBPrefix = "legion_driver"

var driverDB testdb.Template

func TestMain(m *testing.M) {
	if dir := os.Getenv("TEST_TMPDIR"); dir != "" {
		if err := flag.Set("test.fuzzcachedir", filepath.Join(dir, "fuzzcache")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	path, cleanup, err := resolveHelper(toolwrapBinEnv, executor.ToolwrapName, "github.com/sjawhar/legion/daemon/cmd/legion-toolwrap")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	toolwrapBin = path
	reaper, reaperCleanup, err := resolveHelper(reaperBinEnv, executor.ReaperName, "github.com/sjawhar/legion/daemon/cmd/legion-toolreap")
	if err != nil {
		cleanup()
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	reaperBin = reaper
	code := driverDB.Main(driverDBPrefix, func(ctx context.Context, dsn string) error {
		l, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
		if err != nil {
			return err
		}
		defer l.Close()
		_, err = l.Migrate(ctx)
		return err
	}, func() int { return testwait.Run(m) })
	reaperCleanup()
	cleanup()
	os.Exit(code)
}

// resolveHelper finds a helper binary a test executor forks: the named one when the harness
// supplies it, else one built into a temporary directory for this run.
func resolveHelper(env, name, pkg string) (string, func(), error) {
	if named := os.Getenv(env); named != "" {
		if filepath.IsAbs(named) {
			return named, func() {}, nil
		}
		path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), named)
		return path, func() {}, err
	}
	dir, err := os.MkdirTemp("", name+"-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, name)
	build := exec.Command("go", "build", "-o", path, pkg)
	if output, err := build.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("build %s: %v\n%s", name, err, output)
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}

type rig struct {
	t       *testing.T
	log     *sessionlog.PG
	exec    *executor.Executor
	execCfg executor.Config
	execDir string
	hostRef string

	incarnation uuid.UUID
	recordDirID uuid.UUID
	evidence    string
	made        []uuid.UUID
	model       *model
	dsn         string
	agents      map[string][]byte
	ws          *event.WorkspaceRef
}

type rigOptions struct {
	// evidence is the mode the rig's incarnations register, "reaper" when empty. A deployment
	// with no delegated cgroup subtree can collect none, and registers "fence_only".
	evidence             string
	lease                time.Duration
	operators            []string
	maxActiveDescendants int
	poll                 time.Duration
	deferRegistration    bool
}

func newRig(t *testing.T, opts rigOptions) *rig {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := driverDB.Clone(t, driverDBPrefix)
	l, err := sessionlog.Open(ctx, dsn, sessionlog.Config{
		Lease: opts.lease, Operators: opts.operators, MaxActiveDescendants: opts.maxActiveDescendants,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if opts.poll == 0 {
		opts.poll = 20 * time.Millisecond
	}
	r := &rig{t: t, log: l, execDir: t.TempDir(), model: &model{}, dsn: dsn, agents: map[string][]byte{},
		hostRef:     "host:" + strings.ReplaceAll(t.Name(), "/", "-") + ":boot-1",
		recordDirID: uuid.New(),
		evidence:    cmp.Or(opts.evidence, "reaper"),
		ws:          &event.WorkspaceRef{ExecutorID: "driver-test", Dir: t.TempDir()}}
	registry, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	r.execCfg = executor.Config{
		ID: "driver-test", Dir: r.execDir, Toolwrap: toolwrapBin, Reaper: reaperBin, TrustReadOnlyUnmapped: true, Token: execToken,
		Resolve: registry.Resolver(), Log: l, Start: procgroup.NoReaper,
		Grace: 300 * time.Millisecond, Poll: opts.poll, Logf: t.Logf,
	}
	r.openExecutor()
	r.reportToolRecords()
	t.Cleanup(func() { _ = r.exec.Close() })
	if !opts.deferRegistration {
		r.registerExecutor("http://127.0.0.1:1", execToken)
	}
	return r
}

// reportToolRecords writes how far a failed test's calls got. It emits an allowlist: a session's
// event order and each event's kind, author and epoch, and the names and sizes of the files the
// executor left. No event body, no prompt, no tool argument, no result and no credential is
// written, because a failure report is read by more eyes than the run that made it.
// TestTheFailureReportDisclosesNothingPlanted is the control.
func (r *rig) reportToolRecords() {
	r.t.Cleanup(func() {
		if !r.t.Failed() {
			return
		}
		for _, sid := range r.made {
			evs, err := r.log.Range(context.WithoutCancel(testwait.Context(r.t)), sid, 1, math.MaxInt64)
			r.t.Logf("session %s holds %d events (%v)", sid, len(evs), err)
			for _, line := range sequenceLines(evs) {
				r.t.Log("  " + line)
			}
		}
		for _, line := range recordLines(r.execDir) {
			r.t.Log(line)
		}
	})
}

// sequenceLines names each event's place, kind, author and epoch, and nothing it carries.
func sequenceLines(evs []event.Event) []string {
	lines := make([]string, 0, len(evs))
	for _, ev := range evs {
		lines = append(lines, fmt.Sprintf("seq %d %s by %s epoch %d (%d body bytes)",
			ev.Seq, ev.Kind, ev.Author, ev.Epoch, len(ev.Body)))
	}
	return lines
}

// recordLines names the files under an executor's record directory and their sizes, never their
// contents: a record holds a call's arguments, its output and the environment it ran with. A
// path component the executor does not name itself is elided too, since a tool's own string can
// reach a file name.
func recordLines(dir string) []string {
	var lines []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			rel = d.Name()
		}
		size := int64(-1)
		if info, statErr := d.Info(); statErr == nil {
			size = info.Size()
		}
		lines = append(lines, fmt.Sprintf("executor record %s (%d bytes)", knownPath(rel), size))
		return nil
	})
	return lines
}

// knownName matches the names the executor and the harness choose themselves: the fixed ones, a
// session or attempt identifier, and a call the driver numbered.
var knownName = regexp.MustCompile(`^(\.identity|\.lock|epoch|record\.json|` +
	`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|t[0-9]+s[0-9]+_[a-z0-9]+)(\.[a-z]+)?$`)

// knownPath keeps those names and elides any other component to its extension.
func knownPath(rel string) string {
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		if knownName.MatchString(part) {
			continue
		}
		parts[i] = "<elided>" + filepath.Ext(part)
	}
	return strings.Join(parts, string(filepath.Separator))
}

// A failure report says how far a call got and never what it carried. The control plants one
// string in every place the report reads from — an event body, a file the executor left, and a
// file name — and requires that none of it reaches the report. Without the allowlist both the
// body and the file's contents would be written.
func TestTheFailureReportDisclosesNothingPlanted(t *testing.T) {
	t.Parallel()
	const planted = "planted-secret-aa12bb34"
	evs := []event.Event{
		mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{
			DeliveryID: planted, Items: []event.Item{event.Text(event.RoleUser, planted)}}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			CallID: "c1", Turn: 1, Name: "bash", Args: json.RawMessage(`{"command":"echo ` + planted + `"}`)}),
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "session-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session-1", planted+".log"), []byte("token="+planted), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := append(sequenceLines(evs), recordLines(dir)...)
	if len(lines) != 3 {
		t.Fatalf("the report holds %d lines (%v); want one per event and one per file", len(lines), lines)
	}
	for _, line := range lines {
		if strings.Contains(line, planted) {
			t.Errorf("the report line %q holds the planted string", line)
		}
	}
	if !strings.Contains(lines[1], "tool_planned") || !strings.Contains(lines[2], "bytes") {
		t.Errorf("the report lost the sequencing it is for: %v", lines)
	}
}

func (r *rig) openExecutor() {
	r.t.Helper()
	ex, err := executor.New(r.execCfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec = ex
}

// registerExecutor registers a new incarnation on this rig's host and boot. The rig's container
// has no delegated cgroup subtree, so the executor could never produce reaper evidence and the
// honest mode is fence_only: the obligations of such an incarnation end only at a fence.
func (r *rig) registerExecutor(url, token string) uuid.UUID {
	r.t.Helper()
	return r.registerExecutorOn(url, token, r.hostRef)
}

// registerExecutorOn registers on the named host reference, "host:<machine>:<boot>". A fence by
// a host's reboot compares those two fields, so a test changes the boot through this.
func (r *rig) registerExecutorOn(url, token, hostRef string) uuid.UUID {
	r.t.Helper()
	incarnation, err := r.log.RegisterExecutor(testwait.Context(r.t), sessionlog.Registration{
		Executor:    sessionlog.Executor{ID: r.ws.ExecutorID, URL: url, Token: token, Incarnation: uuid.New()},
		HostRef:     hostRef,
		Evidence:    r.evidence,
		RecordDirID: r.recordDirID,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec.BindRegistration(incarnation)
	r.incarnation = incarnation
	return incarnation
}

func (r *rig) agent(name, prompt string, models ...string) {
	if len(models) == 0 {
		models = []string{"fake/m1"}
	}
	r.agents[name] = fmt.Appendf(nil, "---\nname: %s\nmodel: [%s]\n---\n%s\n", name, strings.Join(models, ", "), prompt)
}

func (r *rig) start(owner string, tweak func(*Config), opts ...Option) (*Driver, func()) {
	r.t.Helper()
	ex := r.exec
	cfg := Config{
		Log: r.log, Model: r.model.call, Owner: owner,
		Executor: func(_ context.Context, id string) (command.Commander, error) {
			if id != "driver-test" {
				return nil, sessionlog.ErrNoExecutor
			}
			return ex, nil
		},
		Agents: func(name string) ([]byte, string, error) {
			body, ok := r.agents[name]
			if !ok {
				return nil, "", fmt.Errorf("no agent %q", name)
			}
			return body, "/driver-test/" + name + ".md", nil
		},
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{
			"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent"},
		}},
		ToolEnv: map[string]string{"PATH": "/usr/bin:/bin"},
		Renew:   150 * time.Millisecond, Stop: 900 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(testWriter{r.t, owner}, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if tweak != nil {
		tweak(&cfg)
	}
	if cfg.CostLimit > 0 {
		r.priceSyntheticModels(&cfg.Deployment)
	}
	d, err := New(cfg, opts...)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				r.t.Errorf("driver %s: %v", owner, err)
			}
		})
	}
	r.t.Cleanup(stop)
	return d, stop
}

func (r *rig) priceSyntheticModels(deployment *agentdef.Deployment) {
	r.t.Helper()
	p := deployment.Providers["fake"]
	if p.Models == nil {
		p.Models = make(map[string]agentdef.ModelEntry)
	}
	for _, body := range r.agents {
		def, err := agentdef.Parse(body)
		if err != nil {
			r.t.Fatal(err)
		}
		routes, err := deployment.Resolve(def)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, route := range routes {
			if route.Provider != "fake" {
				continue
			}
			entry := p.Models[route.Model]
			if entry.Price.Input == 0 && entry.Price.Output == 0 {
				entry.Price = agentloop.Price{Input: 1, Output: 1}
				p.Models[route.Model] = entry
			}
		}
	}
	deployment.Providers["fake"] = p
}

type testWriter struct {
	t     *testing.T
	owner string
}

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("[%s] %s", w.owner, strings.TrimSpace(string(p)))
	return len(p), nil
}

var testOwner = event.Person("test-owner@example.com")

func (r *rig) session(spec sessionlog.SessionSpec) uuid.UUID {
	r.t.Helper()
	sid, err := r.log.Create(testwait.Context(r.t), testOwner, spec)
	if err != nil {
		r.t.Fatal(err)
	}
	r.made = append(r.made, sid)
	return sid
}

func (r *rig) send(sid uuid.UUID, delivery, text string) int64 {
	r.t.Helper()
	return r.sendAs(sid, testOwner, delivery, text)
}

func (r *rig) sendAs(sid uuid.UUID, actor event.Actor, delivery, text string) int64 {
	r.t.Helper()
	ev := mustEvent(r.t, event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: delivery, Source: event.SourceACP, Wake: true, Items: []event.Item{event.Text(event.RoleUser, text)},
	})
	seq, _, err := r.log.AppendInput(testwait.Context(r.t), sid, actor, ev, sessionlog.AppendOpts{})
	if err != nil {
		r.t.Fatal(err)
	}
	return seq
}

func (r *rig) events(sid uuid.UUID) []event.Event {
	r.t.Helper()
	evs, err := r.log.Range(testwait.Context(r.t), sid, 1, math.MaxInt64)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

func (r *rig) await(sid uuid.UUID, what string, match func(event.Event) bool) event.Event {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (event.Event, bool) {
		for _, ev := range r.events(sid) {
			if match(ev) {
				return ev, true
			}
		}
		return event.Event{}, false
	})
}

func (r *rig) awaitStopComplete(sid uuid.UUID, what string) event.Event {
	r.t.Helper()
	r.t.Cleanup(func() {
		if !r.t.Failed() {
			return
		}
		ctx := context.WithoutCancel(testwait.Context(r.t))
		status, err := r.log.StopStatus(ctx, sid)
		head, headErr := r.log.Head(ctx, sid)
		r.t.Logf("stop diagnosis for %s: status %+v (%v); head pending=%v compact_seq=%d automatic=%+v stop_pending=%v held=%v lease=%q (%v)",
			sid, status, err, head.CompactPending, head.CompactSeq, head.AutomaticCompaction, head.StopPending, head.HeldBy, head.LeaseOwner, headErr)
		for _, ev := range r.events(sid) {
			r.t.Logf("  seq %d %s by %s actor %s epoch %d: %s", ev.Seq, ev.Kind, ev.Author, ev.Actor, ev.Epoch, ev.Body)
		}
	})
	return r.await(sid, what, kind(event.KindStopComplete))
}

// fenceByNewBoot ends the rig's current incarnation the way a reboot does: it registers the
// executor on a new boot and fences the old incarnation by that reboot, and checks that sid was
// fenced. The rig has no delegated cgroup subtree, so its executor can give no reaper evidence,
// and once a tool of the session ran, a stop completes only after such a fence. A stop before any
// tool ran owes no evidence and needs none. The new boot is a row in the log only: the running
// executor is not rebound to it, because the driver may be calling that executor at this moment
// and a rebind would change the incarnation under a request already in flight.
func (r *rig) fenceByNewBoot(sid uuid.UUID) {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	old := r.incarnation
	fencer := sessionlog.OpenLoginForTest(r.t, ctx, r.log, r.dsn, "agentsession_executor")
	if _, err := r.log.RegisterExecutor(ctx, sessionlog.Registration{
		Executor:    sessionlog.Executor{ID: r.ws.ExecutorID, URL: "http://127.0.0.1:1", Token: execToken, Incarnation: uuid.New()},
		HostRef:     strings.TrimSuffix(r.hostRef, ":boot-1") + ":boot-2",
		Evidence:    r.evidence,
		RecordDirID: r.recordDirID,
	}); err != nil {
		r.t.Fatal(err)
	}
	fence := sessionlog.Fence{ExecutorID: r.ws.ExecutorID, Incarnation: old, HostRef: r.hostRef, Method: "host_rebooted", Proof: execToken}
	fenced, sessions, err := fencer.FenceExecutor(ctx, fence)
	if err != nil || fenced == 0 || !slices.Contains(sessions, sid) {
		r.t.Fatalf("the fence of incarnation %s after a new boot answered %d, %v, %v; want session %s fenced", old, fenced, sessions, err, sid)
	}
}

func (r *rig) awaitRelease(sid uuid.UUID) {
	r.t.Helper()
	testwait.WithinPolling(r.t, 10*time.Second, testwait.Poll, "the driver to release session "+sid.String(), func() bool {
		return r.head(sid).LeaseOwner == ""
	})
}

func (r *rig) head(sid uuid.UUID) sessionlog.Head {
	r.t.Helper()
	snap, err := r.log.Load(testwait.Context(r.t), sid)
	if err != nil {
		r.t.Fatal(err)
	}
	return snap.Head
}

func kind(k event.Kind) func(event.Event) bool {
	return func(ev event.Event) bool { return ev.Kind == k }
}

func turnEnded(turn int) func(event.Event) bool {
	return func(ev event.Event) bool {
		if ev.Kind != event.KindTurnEnded {
			return false
		}
		var b event.TurnEnded
		return json.Unmarshal(ev.Body, &b) == nil && b.Turn == turn
	}
}

func decode[T any](t *testing.T, ev event.Event) T {
	t.Helper()
	v, err := event.Decode[T](ev.Body)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func kinds(evs []event.Event) []event.Kind {
	out := make([]event.Kind, len(evs))
	for i, ev := range evs {
		out[i] = ev.Kind
	}
	return out
}

type model struct {
	mu       sync.Mutex
	script   func(ctx context.Context, r request) (agentloop.CallResult, error)
	requests []request
}

type request struct {
	system      string
	model       string
	tools       []string
	toolChanges []agentloop.ToolChange
	msgs        []agentloop.Message
}

func (m *model) call(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
	if req.OutputTokens <= 0 || req.Time <= 0 {
		return agentloop.CallResult{}, errors.New("agentloop: the call has no output token or time bound")
	}
	if req.BeforeAttempt != nil {
		if err := req.BeforeAttempt(ctx); err != nil {
			return agentloop.CallResult{}, &agentloop.AttemptGuardError{Err: err}
		}
	}
	r := request{system: req.System, model: req.Model.ID, msgs: slices.Concat(req.History, req.Input), toolChanges: req.ToolChanges}
	for _, t := range req.Tools {
		r.tools = append(r.tools, t.Name)
	}
	m.mu.Lock()
	m.requests = append(m.requests, r)
	script := m.script
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, req.Time)
	defer cancel()
	res, err := script(ctx, r)
	if err == nil && res.Step.Model == "" {
		res.Step.Model = req.Model.ID
	}
	return res, err
}

func (m *model) seen() []request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

type toolResult struct {
	call    string
	text    string
	isError bool
}

func (r request) results() []toolResult {
	var out []toolResult
	for _, msg := range r.msgs {
		for _, b := range msg.Blocks {
			if b.Kind != agentloop.ToolResultBlock {
				continue
			}
			text := b.Text
			for _, part := range b.Content {
				text += part.Text
			}
			out = append(out, toolResult{call: b.ToolCallID, text: text, isError: b.IsError})
		}
	}
	return out
}

func (r request) userText() string {
	var b strings.Builder
	for _, msg := range r.msgs {
		if msg.Role != agentloop.User {
			continue
		}
		for _, block := range msg.Blocks {
			b.WriteString(block.Text + strings.Join(block.Pieces, "") + "\n")
		}
	}
	return b.String()
}

type toolCall struct{ id, name, args string }

func calls(cs ...toolCall) agentloop.CallResult {
	var blocks []agentloop.Block
	for _, c := range cs {
		blocks = append(blocks, agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: c.id, Name: c.name, Input: json.RawMessage(c.args)})
	}
	return agentloop.CallResult{Step: agentloop.Step{Blocks: blocks, Finish: "tool-calls"}}
}

func failed(detail string) agentloop.CallResult {
	return agentloop.CallResult{Fault: agentloop.FaultProviderError, Detail: detail, Status: 500}
}

func (r request) lastUser() string {
	for i := len(r.msgs) - 1; i >= 0; i-- {
		if r.msgs[i].Role != agentloop.User {
			continue
		}
		var b strings.Builder
		for _, block := range r.msgs[i].Blocks {
			b.WriteString(block.Text + strings.Join(block.Pieces, ""))
		}
		return b.String()
	}
	return ""
}

type liveRecord struct {
	mu        sync.Mutex
	failed    []string
	committed []event.Event
}

func (l *liveRecord) Delta(uuid.UUID, int, int, bool, string) {}

func (l *liveRecord) AttemptFailed(_ uuid.UUID, turn, step int, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed = append(l.failed, fmt.Sprintf("turn %d step %d: %s", turn, step, reason))
}

func (l *liveRecord) Committed(e event.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.committed = append(l.committed, e)
}

func (l *liveRecord) Wait(uuid.UUID, int, time.Time, string) {}
