package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Quint test traces have the same ITF values as sampled traces, but do not label their actions.
// The schedule below controls the real driver's boundaries and compares the durable extension
// decisions with the scripted model trace, without synthesizing any of those writes in Go.
func scriptedExtension(t *testing.T, test string) [][]entry {
	t.Helper()
	_ = modelreplay.Quint(t)
	model, err := filepath.Abs(filepath.Join("../../../../..", modelMain))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "trace_{test}_{seq}.itf.json")
	cmd := exec.CommandContext(testwait.Context(t), "quint", "test", model, "--main", modelModule, "--match", "^"+test+"$", "--seed", "0x51a7", "--out-itf", out)
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("scripted model %s: %v\n%s", test, err, text)
	}
	file, err := os.Open(filepath.Join(dir, "trace_"+test+"_0.itf.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var trace struct {
		States []struct {
			Log []struct {
				Kind, Author, Call, Status string
				MCP                        bool
				Epoch                      struct {
					Value string `json:"#bigint"`
				}
			}
		}
	}
	if err := json.NewDecoder(file).Decode(&trace); err != nil {
		t.Fatal(err)
	}
	if len(trace.States) < 2 {
		t.Fatal("the scripted model left no transitions")
	}
	var steps [][]entry
	for _, state := range trace.States {
		var log []entry
		for _, e := range state.Log {
			if !extensionEvent(event.Kind(e.Kind)) {
				continue
			}
			epoch, err := strconv.ParseInt(e.Epoch.Value, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			item := entry{Kind: e.Kind, Author: e.Author, Call: e.Call, Status: e.Status, Epoch: epoch}
			if e.Kind == string(event.KindToolPlanned) {
				item.Placement = event.PlacementExecutor
				if e.MCP {
					item.Placement = event.PlacementDriver
				}
			}
			log = append(log, item)
		}
		steps = append(steps, log)
	}
	return steps
}

func extensionEvent(kind event.Kind) bool {
	switch kind {
	case event.KindModelReply, event.KindToolPlanned, event.KindHookRan, event.KindToolStarted,
		event.KindToolResult, event.KindCancelApplied, event.KindTurnEnded:
		return true
	default:
		return false
	}
}

func replayExtensions(t *testing.T) {
	db := openDatabase(t, time.Hour)
	for _, c := range []struct {
		name, model string
	}{
		{"driver_ok", "mcpCompletesTest"},
		{"driver_recovery", "mcpInDoubtAfterApplyTest"},
		{"hook_refusal", "hookRefusesBothPlacementsTest"},
		{"hook_recovery", "mcpReusesCommittedHookTest"},
		{"executor_cancel", "executorMCPCancelInDoubtTest"},
		{"executor_restart", "executorMCPRestartInDoubtTest"},
		{"executor_lost_response", "executorMayHaveRunWithRecordTest"},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := scriptedExtension(t, c.model)
			replayMCP(t, db, want, c.name)
		})
	}
}

type extensionDriverLog struct {
	sessionlog.Log
	gate        *gate
	sid         uuid.UUID
	retainLease bool
}

func (l extensionDriverLog) AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (sessionlog.Taken, error) {
	if sid != l.sid {
		return sessionlog.Taken{}, sessionlog.ErrHeld
	}
	return l.Log.AcquireLease(ctx, sid, owner, alone)
}

func (l extensionDriverLog) Release(ctx context.Context, sid uuid.UUID, epoch int64) error {
	if l.retainLease {
		return nil
	}
	return l.Log.Release(ctx, sid, epoch)
}

func (l extensionDriverLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, events ...event.Event) ([]int64, error) {
	for _, e := range events {
		if e.Kind == event.KindToolStarted {
			if err := l.gate.wait(ctx, "driverStart"); err != nil {
				return nil, err
			}
		}
	}
	return l.Log.Write(ctx, sid, epoch, events...)
}

// Resolve each command against the current executor. Commands sent while no executor serves
// get a transport error, not a missing-registration error.
type extensionExecutor struct{ m *machine }

func (a extensionExecutor) Run(ctx context.Context, r executor.Run) error {
	return a.m.serve(func(e *executor.Executor) error { return e.Run(ctx, r) })
}

func (a extensionExecutor) Kill(ctx context.Context, r executor.Kill) error {
	return a.m.serve(func(e *executor.Executor) error { return e.Kill(ctx, r) })
}

func (a extensionExecutor) Reconcile(ctx context.Context, r executor.Reconcile) (result executor.Reconciliation, err error) {
	err = a.m.serve(func(e *executor.Executor) error { result, err = e.Reconcile(ctx, r); return err })
	return result, err
}

func (a extensionExecutor) ListTools(ctx context.Context, r executor.ListTools) (result []mcpclient.ServerTools, err error) {
	err = a.m.serve(func(e *executor.Executor) error { result, err = e.ListTools(ctx, r); return err })
	return result, err
}

func (a extensionExecutor) RunHook(ctx context.Context, r executor.RunHook) (result hooks.Output, err error) {
	err = a.m.serve(func(e *executor.Executor) error { result, err = e.RunHook(ctx, r); return err })
	return result, err
}

func (a extensionExecutor) Worktree(ctx context.Context, w executor.Worktree) (dir string, err error) {
	err = a.m.serve(func(e *executor.Executor) error { dir, err = e.Worktree(ctx, w); return err })
	return dir, err
}

func (m *machine) extensionCommander(context.Context, string) (executor.Commander, error) {
	return extensionExecutor{m}, nil
}

func TestExtensionExecutorUnavailable(t *testing.T) {
	a, err := (&machine{}).extensionCommander(t.Context(), "sim-executor")
	if err != nil {
		t.Fatalf("factory must return a client even while its transport is unavailable: %v", err)
	}
	h, ok := a.(executor.HookCommander)
	if !ok {
		t.Fatal("factory did not return a hook commander")
	}
	_, reconcile := a.Reconcile(t.Context(), executor.Reconcile{})
	_, list := a.ListTools(t.Context(), executor.ListTools{})
	_, hook := h.RunHook(t.Context(), executor.RunHook{})
	_, worktree := a.Worktree(t.Context(), executor.Worktree{})
	for command, err := range map[string]error{
		"Run": a.Run(t.Context(), executor.Run{}), "Kill": a.Kill(t.Context(), executor.Kill{}),
		"Reconcile": reconcile, "ListTools": list, "RunHook": hook, "Worktree": worktree,
	} {
		if !errors.Is(err, errNoExecutor) {
			t.Errorf("%s: got %v; want a transport failure, not a missing registration", command, err)
		}
	}
}

const simMCPServer = "sim-mcp-server"

func runSimMCPServer(path string) error {
	srv, err := testserver.New(nil, testserver.Block).Record(path)
	if err != nil {
		return err
	}
	return srv.ServeStdio(context.Background())
}

func replayMCP(t *testing.T, db *database, want [][]entry, scenario string) {
	t.Helper()
	ctx := testwait.Context(t)
	record := filepath.Join(t.TempDir(), "mcp.jsonl")
	executorSide := strings.HasPrefix(scenario, "executor_")
	crash := scenario == "driver_recovery"
	hookRecovery := scenario == "hook_recovery"
	refusal := scenario == "hook_refusal"
	var releaseServer func()
	driverGate := newGate()
	var spec map[string]any
	exGate := newGate()
	if executorSide {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(t.TempDir(), simMCPServer)
		if err := os.Symlink(self, bin); err != nil {
			t.Fatal(err)
		}
		spec = map[string]any{"command": bin, "args": []string{record}}
	} else {
		srv, err := testserver.New(nil, testserver.Block).Record(record)
		if err != nil {
			t.Fatal(err)
		}
		httpServer := httptest.NewServer(srv.Handler())
		t.Cleanup(httpServer.Close)
		t.Cleanup(srv.Release)
		releaseServer = srv.Release
		spec = map[string]any{"type": "http", "url": httpServer.URL}
	}
	tls := newTools(t)
	m := newMachine(t, &execLog{log: db.log, gate: exGate, hold: func(key string) bool {
		return executorSide && !strings.HasPrefix(key, "write/")
	}}, tls)
	t.Cleanup(func() { exGate.letAll(errCrash) })
	front := newFront(t, ctx, &gatewayLog{Log: db.log, gate: newGate(), hold: func(string) bool { return false }}, "sim-executor", m.work)
	sid := front.newSession(m.work)
	// Cleanups run after the driver stops, so a late, unexpected turn end cannot escape.
	t.Cleanup(func() {
		if !t.Failed() {
			assertExtensionTurnEnd(t, db, sid, want[len(want)-1])
		}
	})
	cfg := bundle.Config{MCPServers: map[string]any{"sim": spec}}
	var hooksRun atomic.Int32
	hookReached, allowHook := make(chan struct{}, 1), make(chan struct{})
	if crash || refusal || hookRecovery {
		name := "sim-" + uuid.NewString()
		hooks.RegisterGo(name, hooks.GoFunc(func(ctx context.Context, _ hooks.Event, raw []byte) (hooks.Output, error) {
			if refusal {
				var input struct {
					CallID string `json:"tool_use_id"`
				}
				if err := json.Unmarshal(raw, &input); err != nil {
					return hooks.Output{}, err
				}
				switch input.CallID {
				case "t1s1_c1":
					return hooks.Output{Exit: 2, Stderr: []byte("refused by model replay hook")}, nil
				case "t1s1_c2":
					return hooks.Output{}, errors.New("model replay hook failed")
				default:
					return hooks.Output{}, fmt.Errorf("unexpected hook call %q", input.CallID)
				}
			}
			if hooksRun.Add(1) == 1 {
				hookReached <- struct{}{}
			}
			select {
			case <-ctx.Done():
				return hooks.Output{}, ctx.Err()
			case <-allowHook:
				return hooks.Output{}, nil
			}
		}))
		cfg.Hooks = map[string]any{"PreToolUse": []any{map[string]any{"matcher": "Bash|mcp__sim__block", "hooks": []any{map[string]any{"type": "legion", "name": name}}}}}
	}
	var asks atomic.Int32
	model := func(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
		if asks.Add(1) != 1 {
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		block := agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: "c1", Name: "mcp__sim__block", Input: json.RawMessage(`{}`)}
		blocks := []agentloop.Block{block}
		if refusal {
			block.ToolCallID = "c2"
			blocks = []agentloop.Block{{Kind: agentloop.ToolCallBlock, ToolCallID: "c1", Name: "bash", Input: json.RawMessage(`{"command":"must-not-run"}`)}, block}
		}
		return agentloop.CallResult{Step: agentloop.Step{Model: req.Model.ID, Finish: "tool-calls", Blocks: blocks}}, nil
	}
	manager := mcpclient.NewManager(mcpclient.Options{Logger: testLogger(t)})
	t.Cleanup(manager.Shutdown)
	start := func(owner string) func() {
		d, err := driver.New(driver.Config{
			Log:   extensionDriverLog{Log: db.log, gate: driverGate, sid: sid, retainLease: hookRecovery && owner == "d1"},
			Owner: owner, Model: model, Extensions: cfg, Renew: time.Hour / 4, Stop: time.Hour / 2,
			Executor: m.extensionCommander,
			Agents: func(string) (agentdef.Definition, error) {
				return agentdef.Parse([]byte("---\nname: sim\nmodel: [fake/m1]\n---\nUse the tool.\n"))
			},
			Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent"}}},
			Logger:     testLogger(t),
		}, driver.WithMCP(manager))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		return func() {
			cancel()
			select {
			case err := <-done:
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			case <-time.After(stepBound):
				t.Error("driver did not stop")
			}
		}
	}
	stopFirst := start("d1")
	firstAlive := true
	defer func() {
		if firstAlive {
			stopFirst()
		}
	}()
	if answer := <-front.submit(sid, "u1", "issue one call"); answer.err != nil {
		t.Fatal(answer.err)
	}
	if crash || hookRecovery {
		select {
		case <-hookReached:
		case <-time.After(stepBound):
			t.Fatal("the real driver did not run its registered hook")
		}
		assertExtensionPrefix(t, db, sid, want, "tool_planned")
		close(allowHook)
	}
	if refusal {
		assertExtensionPrefix(t, db, sid, want[len(want)-1:], "tool_result")
		if calls := countMCPCalls(t, record); calls != 0 {
			t.Fatalf("DeniedNeverStarts: the server received %d refused requests", calls)
		}
		return
	}
	const call = "t1s1_c1"
	if executorSide {
		if err := within(ctx, "fenced executor start", func() bool { return exGate.count("started/"+call) == 1 }); err != nil {
			t.Fatal(err)
		}
		assertExtensionPrefix(t, db, sid, want, "tool_started")
		assertNoEarlyMCP(t, record, "the executor issued %d requests before its fenced write returned")
		exGate.let("started/"+call, nil)
	}
	if !executorSide {
		if err := within(ctx, "the driver to attempt its fenced start", func() bool { return driverGate.count("driverStart") == 1 }); err != nil {
			t.Fatal(err)
		}
		at := "tool_planned"
		if crash || hookRecovery {
			at = "hook_ran"
		}
		assertExtensionPrefix(t, db, sid, want, at)
		assertNoEarlyMCP(t, record, "server received %d calls before the fenced write")
		if hookRecovery {
			stopFirst()
			firstAlive = false
			if err := db.expire(ctx, sid, 1); err != nil {
				t.Fatal(err)
			}
			stopSecond := start("d2")
			defer stopSecond()
			if err := within(ctx, "replacement to reach its fenced start", func() bool { return driverGate.count("driverStart") == 1 }); err != nil {
				t.Fatal(err)
			}
			assertExtensionPrefix(t, db, sid, want, "hook_ran")
			assertNoEarlyMCP(t, record, "server received %d calls before the replacement's fenced write")
		}
		driverGate.let("driverStart", nil)
	}
	if err := within(ctx, "the test MCP server to receive the request", func() bool { return countMCPCalls(t, record) >= 1 }); err != nil {
		t.Fatal(err)
	}
	assertExtensionPrefix(t, db, sid, want, "tool_started")
	hasRecord := func() bool {
		for _, r := range m.records() {
			if r.Session == sid && r.Call == call {
				return true
			}
		}
		return false
	}
	switch scenario {
	case "executor_cancel":
		if err := front.cancelTurn(sid); err != nil {
			t.Fatal(err)
		}
	case "executor_lost_response":
		if err := db.expire(ctx, sid, 1); err != nil {
			t.Fatal(err)
		}
		lines, err := testserver.ReadRecord(record)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(lines, func(l testserver.Line) bool { return l.Kind == testserver.KindStarted })
		if i < 0 || lines[i].PID <= 1 {
			t.Fatalf("no executor MCP server process: %+v", lines)
		}
		if err := syscall.Kill(lines[i].PID, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	case "executor_restart", "driver_recovery":
		if executorSide {
			path := filepath.Join(m.dir, sid.String(), call+".json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the in-flight record before restart: %v", err)
			}
			m.restartWith(func() {
				// Close joins the old goroutine and removes its file. A process crash would
				// leave the captured record behind for the replacement's startup scan.
				if err := os.WriteFile(path, before, 0o600); err != nil {
					t.Fatal(err)
				}
			})
			if hasRecord() {
				t.Fatal("the restarted executor kept the in-flight MCP record")
			}
			assertExtensionPrefix(t, db, sid, want, "tool_started")
		}
		if err := db.expire(ctx, sid, 1); err != nil {
			t.Fatal(err)
		}
		if releaseServer != nil {
			releaseServer()
		}
		stopSecond := start("d2")
		defer stopSecond()
	case "driver_ok", "hook_recovery":
		releaseServer()
	default:
		t.Fatalf("unknown extension replay scenario %q", scenario)
	}
	if executorSide && scenario != "executor_restart" {
		if err := within(ctx, "the executor's in-doubt write", func() bool { return exGate.count("result/"+call) == 1 }); err != nil {
			t.Fatal(err)
		}
		at := "tool_started"
		if scenario == "executor_cancel" {
			at = "cancel_applied"
		}
		assertExtensionPrefix(t, db, sid, want, at)
		exGate.let("result/"+call, nil)
		if err := within(ctx, "the committed result with its executor record", func() bool { return exGate.count("forget/"+call) == 1 }); err != nil {
			t.Fatal(err)
		}
	}
	assertExtensionPrefix(t, db, sid, want, "tool_result")
	if executorSide && scenario != "executor_restart" {
		if !hasRecord() {
			t.Fatal("the executor removed its record before committing may_have_run")
		}
		exGate.let("forget/"+call, nil)
		if err := within(ctx, "the executor to forget its terminal record", func() bool { return !hasRecord() }); err != nil {
			t.Fatal(err)
		}
	}
	if scenario == "executor_cancel" {
		assertExtensionTurnEnd(t, db, sid, want[len(want)-1])
	}
	// A resent Run registers its record before returning, even if the server has not read the
	// request yet. The recovering driver has already committed its result at this point.
	if scenario == "executor_restart" && hasRecord() {
		t.Fatal("NoMCPResend: the executor holds a new record of the call after recovery")
	}
	if count := countMCPCalls(t, record); count != 1 {
		t.Fatalf("NoMCPResend: server received %d calls, want one", count)
	}
	if (crash || hookRecovery) && hooksRun.Load() != 1 {
		t.Fatalf("hook ran %d times, want one", hooksRun.Load())
	}
}

// Keep the start gate closed while observing the server. A send launched by a goroutine can
// arrive after the initial read, before the fixture releases that gate.
func assertNoEarlyMCP(t *testing.T, path, failure string) {
	t.Helper()
	deadline := time.NewTimer(500 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if count := countMCPCalls(t, path); count != 0 {
			t.Fatalf("NoSendWithoutStarted: "+failure, count)
		}
		select {
		case <-deadline.C:
			if count := countMCPCalls(t, path); count != 0 {
				t.Fatalf("NoSendWithoutStarted: "+failure, count)
			}
			return
		case <-ticker.C:
		}
	}
}

func countMCPCalls(t *testing.T, path string) int {
	t.Helper()
	lines, err := testserver.ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	return len(slices.DeleteFunc(lines, func(l testserver.Line) bool { return l.Kind != testserver.KindCall }))
}

func assertExtensionPrefix(t *testing.T, db *database, sid uuid.UUID, states [][]entry, at string) {
	t.Helper()
	i := slices.IndexFunc(states, func(es []entry) bool {
		return slices.ContainsFunc(es, func(e entry) bool { return e.Kind == at })
	})
	if i < 0 {
		t.Fatalf("no %s in the scripted trace", at)
	}
	// The model ends cancellation at cancel_applied. The runtime drains the in-flight
	// executor result before ending the turn, so compare turn_ended separately.
	expected := make([]entry, 0, len(states[i]))
	for _, e := range states[i] {
		if e.Kind != string(event.KindTurnEnded) {
			expected = append(expected, e)
		}
	}
	var actual []entry
	ctx := testwait.Context(t)
	if err := within(ctx, "projected log through "+at, func() bool {
		evs, err := db.events(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		actual = actual[:0]
		for _, ev := range evs {
			if !extensionEvent(ev.Kind) || ev.Kind == event.KindTurnEnded {
				continue
			}
			e, err := project(ev)
			if err != nil {
				t.Fatal(err)
			}
			e.Turn = 0
			e.Call = strings.TrimPrefix(e.Call, "t1s1_")
			switch ev.Kind {
			case event.KindToolPlanned:
				plan, err := event.Decode[event.ToolPlanned](ev.Body)
				if err != nil {
					t.Fatal(err)
				}
				e.Placement = plan.Placement
			case event.KindHookRan:
				fact, err := event.Decode[event.HookRan](ev.Body)
				if err != nil {
					t.Fatal(err)
				}
				e.Call, e.Status = strings.TrimPrefix(fact.CallID, "t1s1_"), fact.Verdict
				if fact.Verdict == hooks.VerdictDeny && (fact.Status == hooks.StatusFailed || fact.Status == hooks.StatusTimeout) {
					e.Status = "fail"
				}
			}
			actual = append(actual, e)
		}
		return len(actual) >= len(expected)
	}); err != nil {
		t.Fatalf("%v; log=%v", err, actual)
	}
	if !slices.Equal(actual, expected) {
		t.Fatal(fmt.Errorf("model log through %s: got %v, want %v", at, actual, expected))
	}
}

func assertExtensionTurnEnd(t *testing.T, db *database, sid uuid.UUID, want []entry) {
	t.Helper()
	expectEnd := slices.ContainsFunc(want, func(e entry) bool { return e.Kind == string(event.KindTurnEnded) })
	var got []entry
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), stepBound)
	defer cancel()
	read := func() bool {
		events, err := db.events(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		got = got[:0]
		for _, ev := range events {
			if ev.Kind != event.KindTurnEnded && ev.Kind != event.KindToolResult {
				continue
			}
			e, err := project(ev)
			if err != nil {
				t.Fatal(err)
			}
			e.Turn = 0
			e.Call = strings.TrimPrefix(e.Call, "t1s1_")
			got = append(got, e)
		}
		return slices.ContainsFunc(got, func(e entry) bool { return e.Kind == string(event.KindTurnEnded) })
	}
	if expectEnd {
		if err := within(ctx, "the cancelled turn to end", read); err != nil {
			t.Fatal(err)
		}
	} else {
		read()
	}
	if err := checkExtensionTurnEnd(got, want); err != nil {
		t.Fatal(err)
	}
}

func checkExtensionTurnEnd(got, want []entry) error {
	isEnd := func(e entry) bool { return e.Kind == string(event.KindTurnEnded) }
	wantEnd, gotEnd := slices.IndexFunc(want, isEnd), slices.IndexFunc(got, isEnd)
	if wantEnd < 0 && gotEnd < 0 {
		return nil
	}
	if wantEnd < 0 {
		return fmt.Errorf("unexpected turn_ended: %v", got[gotEnd])
	}
	if gotEnd < 0 || got[gotEnd] != want[wantEnd] || slices.ContainsFunc(got[gotEnd+1:], isEnd) {
		return fmt.Errorf("model turn end: got %v, want one %v", got, want[wantEnd])
	}
	for _, wantResult := range want {
		if wantResult.Kind == string(event.KindToolResult) && wantResult.Author == string(event.AuthorExecutor) &&
			!slices.Contains(got[:gotEnd], wantResult) {
			return fmt.Errorf("turn_ended precedes the executor's result: %v", got)
		}
	}
	return nil
}

func TestExtensionTurnEndOrdering(t *testing.T) {
	result := entry{Kind: "tool_result", Call: "c1", Author: "executor", Status: "may_have_run", Epoch: 1}
	end := entry{Kind: "turn_ended", Author: "driver", Status: "cancelled", Epoch: 1}
	wrongCode := end
	wrongCode.Status = "done"
	model := []entry{end, result}
	for _, c := range []struct {
		name      string
		got, want []entry
		fail      bool
	}{
		{"cancel drains result", []entry{result, end}, model, false},
		{"early end", []entry{end, result}, model, true},
		{"wrong end code", []entry{result, wrongCode}, model, true},
		{"duplicate end", []entry{result, end, end}, model, true},
		{"unexpected end", []entry{result, end}, []entry{result}, true},
		{"no end", []entry{result}, []entry{result}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checkExtensionTurnEnd(c.got, c.want); (err != nil) != c.fail {
				t.Fatalf("want failure=%v, got %v", c.fail, err)
			}
		})
	}
}
