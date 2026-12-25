package driver

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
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
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// toolwrapBinEnv names the legion-toolwrap binary a run supplies: under Bazel, the runfile path of
// //packages/daemon/cmd/legion-toolwrap (relative to TEST_SRCDIR), else an absolute path. Unset,
// TestMain builds the binary, as the executor's tests do.
const toolwrapBinEnv = "LEGION_TEST_TOOLWRAP"

// toolwrapBin is the legion-toolwrap binary every executor of these tests starts its tools under.
var toolwrapBin string

const driverDBPrefix = "legion_driver"

var driverDB testdb.Template

func TestMain(m *testing.M) {
	if dir := os.Getenv("TEST_TMPDIR"); dir != "" {
		if err := flag.Set("test.fuzzcachedir", filepath.Join(dir, "fuzzcache")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	path, cleanup, err := resolveToolwrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	toolwrapBin = path
	code := driverDB.Main(driverDBPrefix, func(ctx context.Context, dsn string) error {
		l, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
		if err != nil {
			return err
		}
		defer l.Close()
		_, err = l.Migrate(ctx)
		return err
	}, func() int { return testwait.Run(m) })
	cleanup()
	os.Exit(code)
}

// resolveToolwrap is the binary toolwrapBinEnv names, or one built from this checkout into a
// directory cleanup removes.
func resolveToolwrap() (string, func(), error) {
	if named := os.Getenv(toolwrapBinEnv); named != "" {
		if filepath.IsAbs(named) {
			return named, func() {}, nil
		}
		path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), named)
		return path, func() {}, err
	}
	dir, err := os.MkdirTemp("", "legion-toolwrap-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, executor.ToolwrapName)
	build := exec.Command("go", "build", "-o", path, "github.com/sjawhar/legion/daemon/cmd/legion-toolwrap")
	if output, err := build.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("build %s: %v\n%s", executor.ToolwrapName, err, output)
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}

// rig is a real log on a database of the test's own, a real executor whose tools run under
// toolwrap, and a scripted model, for the drivers a test starts.
type rig struct {
	t       *testing.T
	log     *sessionlog.PG
	exec    *executor.Executor
	execCfg executor.Config
	execDir string
	model   *model
	dsn     string
	agents  map[string][]byte
	// ws is the workspace of the rig's executor, for a session whose tools run there.
	ws *event.WorkspaceRef
}

type rigOptions struct {
	lease                time.Duration
	operators            []string
	maxActiveDescendants int
	// poll is how often the executor reads a running call's record.
	poll time.Duration
	// deferRegistration lets a test register its own HTTP endpoint before the driver starts.
	deferRegistration bool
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
		ws: &event.WorkspaceRef{ExecutorID: "driver-test", Dir: t.TempDir()}}
	registry, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	r.execCfg = executor.Config{
		ID: "driver-test", Dir: r.execDir, Toolwrap: toolwrapBin,
		Resolve: registry.Resolver(), Log: l, Start: procgroup.NoReaper,
		Grace: 300 * time.Millisecond, Poll: opts.poll, Logf: t.Logf,
	}
	r.openExecutor()
	t.Cleanup(func() { _ = r.exec.Close() })
	if !opts.deferRegistration {
		r.registerExecutor("http://127.0.0.1:1", "token")
	}
	return r
}

func (r *rig) openExecutor() {
	r.t.Helper()
	ex, err := executor.New(r.execCfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec = ex
}

func (r *rig) registerExecutor(url, token string) {
	r.t.Helper()
	incarnation, err := r.log.RegisterExecutor(testwait.Context(r.t), sessionlog.Executor{
		ID: r.ws.ExecutorID, URL: url, Token: token,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec.BindRegistration(incarnation)
}

// agent adds a definition file whose role prompt is prompt, calling models in order.
func (r *rig) agent(name, prompt string, models ...string) {
	if len(models) == 0 {
		models = []string{"fake/m1"}
	}
	r.agents[name] = fmt.Appendf(nil, "---\nname: %s\nmodel: [%s]\n---\n%s\n", name, strings.Join(models, ", "), prompt)
}

// start runs a driver until stop or the test's end; tweak changes its config. stop returns once
// the driver has let each of its sessions go.
func (r *rig) start(owner string, tweak func(*Config), opts ...Option) (*Driver, func()) {
	r.t.Helper()
	// A driver started before an executor crash still holds the old endpoint.
	ex := r.exec
	cfg := Config{
		Log: r.log, Model: r.model.call, Owner: owner,
		Executor: func(_ context.Context, id string) (executor.Commander, error) {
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

// priceSyntheticModels declares prices for the fake routes used by the budget fixtures.
// The fake model still scripts usage; the driver applies the real catalog admission rule.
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
	return sid
}

// send appends a user message that wakes the session, as the gateway does.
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

// await waits until the session's log holds an event that matches, and returns the first.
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

// awaitRelease waits for the session loop to drain its queued effects and model calls and
// naturally release the lease. A turn_ended commit alone does not show that the loop is done.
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

func mustEvent(t *testing.T, k event.Kind, author event.Author, body any) event.Event {
	t.Helper()
	ev, err := event.New(k, author, body)
	if err != nil {
		t.Fatal(err)
	}
	return ev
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

// model is a scripted model: script answers each call from what the request holds.
type model struct {
	mu       sync.Mutex
	script   func(ctx context.Context, r request) (agentloop.CallResult, error)
	requests []request
}

// request is what one model call was sent.
type request struct {
	system      string
	model       string
	tools       []string
	toolChanges []agentloop.ToolChange
	msgs        []agentloop.Message
}

func (m *model) call(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
	if req.OutputTokens <= 0 || req.Time <= 0 {
		// agentloop.Call refuses such a call before any request.
		return agentloop.CallResult{}, errors.New("agentloop: the call has no output token or time bound")
	}
	r := request{system: req.System, model: req.Model.ID, msgs: slices.Concat(req.History, req.Input), toolChanges: req.ToolChanges}
	for _, t := range req.Tools {
		r.tools = append(r.tools, t.Name)
	}
	m.mu.Lock()
	m.requests = append(m.requests, r)
	script := m.script
	m.mu.Unlock()
	// agentloop.Call bounds the whole call, its retry included, by req.Time.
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

// toolResult is a tool's answer as a request carries it.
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

// userText is every user message's text, joined.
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

func say(text string) agentloop.CallResult {
	return agentloop.CallResult{Step: agentloop.Step{Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: text}}, Finish: "stop"}}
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

// lastUser is the text of the request's last user message.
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

// liveRecord is a LiveSink that keeps what it is given.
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
