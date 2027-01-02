package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type hookCommand struct {
	Type          string   `json:"type"`
	Command       string   `json:"command"`
	Args          []string `json:"args,omitempty"`
	Timeout       float64  `json:"timeout,omitempty"`
	Placement     string   `json:"legionPlacement,omitempty"`
	ToolProcesses bool     `json:"legionToolProcesses,omitempty"`
}

type hookGroup struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

type hookGroups map[string][]hookGroup

func (r *rig) hook(args ...string) hookCommand {
	return hookCommand{Type: "command", Command: binary(r.t, "hookfixture"), Args: args}
}

func hookJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (r *rig) hookConfig(groups hookGroups, extra string) {
	r.driverArgs = []string{"--config", r.file("hooks-config.yaml", "harness:\n  extensions:\n    hooks: "+hookJSON(r.t, groups)+"\n"+extra)}
}

func TestHookBlocks(t *testing.T) {
	const timeout = time.Second
	forEachMode(t, func(t *testing.T, m mode) {
		for _, kind := range []string{"deny-path", "crash", "badjson", "json-exit1", "sleep", "missing"} {
			t.Run(kind, func(t *testing.T) {
				r := newRigWithScenario(t, m, "hooks.yaml")
				guarded := r.mkdir("work/guarded")
				cmd := r.hook(kind)
				var want string
				switch kind {
				case "deny-path":
					cmd.Args = append(cmd.Args, guarded)
					want = "which this hook guards"
				case "crash":
					want = "failed: it exited 1: boom"
				case "badjson":
					want = "failed: its stdout starts with { and is no JSON object"
				case "json-exit1":
					want = "failed: it exited 1"
				case "sleep":
					// The hooks package checks the default 30-second cap. Here the
					// live driver and executor must honor a shorter configured budget.
					cmd.Args = append(cmd.Args, "5")
					cmd.Timeout = timeout.Seconds()
					want = "timed out after " + timeout.String()
				case "missing":
					cmd.Command = filepath.Join(r.dir, "not-installed")
					want = "failed: it did not start: fork/exec " + cmd.Command
				}
				groups := hookGroups{"PreToolUse": {{"Write|Edit", []hookCommand{cmd}}}}
				if kind == "deny-path" {
					bundlePath := r.mkdir("guard-bundle/.claude-plugin")
					r.mkdir("guard-bundle/hooks")
					r.file("guard-bundle/.claude-plugin/plugin.json", `{"name":"guard-bundle"}`)
					r.file("guard-bundle/hooks/hooks.json", hookJSON(t, map[string]hookGroups{"hooks": groups}))
					r.hookConfig(hookGroups{}, fmt.Sprintf("    bundles: [%q]\n", filepath.Dir(bundlePath)))
				} else {
					r.hookConfig(groups, "")
				}
				r.startAll()
				c := r.dial()
				sid := r.session(c)
				if end := c.prompt(sid, "hook-write", "").wait(t, time.Minute); end.Code != string(event.CodeDone) {
					t.Fatalf("turn ended %s, want done", end.Code)
				}
				var budget time.Duration
				if kind == "sleep" {
					budget = timeout
				}
				checkHookDenied(t, r, sid, "x.txt", want, budget)
			})
		}
	})
}

func checkHookDenied(t *testing.T, r *rig, sid uuid.UUID, name, want string, timeout time.Duration) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(r.workDir, "guarded", name)); !os.IsNotExist(err) {
		t.Fatalf("guarded/%s exists or stat failed: %v", name, err)
	}
	evs := r.events(sid)
	for _, planned := range ofKind(evs, event.KindToolPlanned) {
		call := decode[event.ToolPlanned](t, planned)
		if call.Name != "write" || !bytes.Contains(call.Args, []byte("guarded/"+name)) {
			continue
		}
		for _, ev := range ofKind(evs, event.KindToolStarted) {
			if decode[event.ToolStarted](t, ev).CallID == call.CallID {
				t.Fatalf("denied call %s started", call.CallID)
			}
		}
		result, body, ok := resultOf(t, evs, call.CallID)
		if !ok || body.Status != event.StatusError || !body.Result.IsError || !strings.Contains(resultText(body), want) {
			t.Fatalf("denied call got %s %q, want error with %q", body.Status, resultText(body), want)
		}
		if !body.Refused {
			t.Fatalf("guarded call %s was not recorded as a refusal", call.CallID)
		}
		fact := evs[result.Seq-2]
		if fact.Kind != event.KindHookRan {
			t.Fatalf("event before the tool result was %s, want hook_ran", fact.Kind)
		}
		h := decode[event.HookRan](t, fact)
		if h.CallID != call.CallID || h.Verdict != "deny" || !strings.Contains(resultText(body), h.HookID) {
			t.Fatalf("refusal does not record the matching hook: %+v", h)
		}
		conn, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(r.ctx)
		var transactions int
		if err := conn.QueryRow(r.ctx, `SELECT count(DISTINCT xmin::text) FROM events WHERE session_id=$1 AND seq IN ($2,$3)`, sid, fact.Seq, result.Seq).Scan(&transactions); err != nil || transactions != 1 {
			t.Fatalf("hook and refusal occupied %d transactions: %v", transactions, err)
		}
		if timeout != 0 {
			reply := ofKind(evs, event.KindModelReply)[0]
			if elapsed := result.At.Sub(reply.At); elapsed < timeout || elapsed > timeout+3*time.Second {
				t.Errorf("refusal committed %s after model reply; want %s–%s", elapsed, timeout, timeout+3*time.Second)
			}
		}
		for _, req := range r.model.requests(t) {
			for _, res := range req.toolResults() {
				if res.call == call.CallID && res.isError && strings.Contains(res.text, want) {
					return
				}
			}
		}
		t.Fatalf("the next model request did not contain the refusal for %s", call.CallID)
	}
	t.Fatalf("no write was planned for guarded/%s", name)
}

func TestHookAddsText(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		r.hookConfig(hookGroups{"PostToolUse": {{"Bash", []hookCommand{r.hook("context", "LINT: 2 warnings")}}}}, "")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		if end := c.prompt(sid, "hook-bash", "").wait(t, time.Minute); end.Code != string(event.CodeDone) {
			t.Fatalf("hook context request did not complete at the model fixture: %s", end.Code)
		}
		reqs := r.model.requests(t)
		if len(reqs) != 2 {
			t.Fatalf("model saw %d requests, want two", len(reqs))
		}
		plans := ofKind(r.events(sid), event.KindToolPlanned)
		if len(plans) != 1 {
			t.Fatalf("got %d planned calls, want one", len(plans))
		}
		call := decode[event.ToolPlanned](t, plans[0]).CallID
		results := reqs[1].toolResults()
		if len(results) != 1 || results[0].call != call || results[0].isError || strings.TrimSpace(results[0].text) != "tool-body" {
			t.Fatalf("provider fixture did not receive the successful tool result for %s: %+v", call, results)
		}
		before, after := messageBytes(t, reqs[0]), messageBytes(t, reqs[1])
		if !bytes.HasPrefix(after, before) {
			t.Fatal("hook text broke the model request prefix")
		}
		if result, extra := bytes.Index(after, []byte(`"type":"tool_result"`)), bytes.Index(after, []byte("LINT: 2 warnings")); result < 0 || extra <= result {
			t.Fatalf("lint text did not follow the tool result: %s", after)
		}
	})
}

func messageBytes(t *testing.T, req modelRequest) []byte {
	t.Helper()
	var body struct{ Messages []json.RawMessage }
	if err := json.Unmarshal(req.Request, &body); err != nil || len(body.Messages) == 0 {
		t.Fatalf("model request has no messages: %s (%v)", req.Request, err)
	}
	var out bytes.Buffer
	for _, message := range body.Messages {
		out.Write(message)
	}
	return out.Bytes()
}

func TestStopContinuesOnce(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		count := filepath.Join(r.dir, "stop-count")
		r.hookConfig(hookGroups{"Stop": {{"", []hookCommand{r.hook("count", count, "stop-block", "run the tests")}}}}, "")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		p := c.prompt(sid, "hook-stop", "")
		testwait.Eventually(t, "the prompt to finish or a Stop hook to repeat", func() bool {
			select {
			case <-p.done:
				return true
			default:
				return len(readLines(t, count)) > 1
			}
		})
		if n := len(readLines(t, count)); n > 1 {
			t.Fatalf("Stop hook repeated: %d runs", n)
		}
		end, err := p.end(time.Second)
		if n := len(readLines(t, count)); n != 1 || err != nil || end.Code != string(event.CodeDone) {
			t.Fatalf("prompt result %+v (%v), hook count %d; want done after one Stop hook", end, err, n)
		}
		reqs := r.model.requests(t)
		if len(reqs) != 2 || !strings.HasSuffix(reqs[1].Prompt, "run the tests") {
			t.Fatalf("Stop did not end the second request with its reason: %+v", reqs)
		}
		if n := len(ofKind(r.events(sid), event.KindTurnEnded)); n != 1 {
			t.Fatalf("Stop caused %d turn ends; want one", n)
		}
	})
}

func TestHookPlacement(t *testing.T) {
	r := newRigWithScenario(t, apart, "hooks.yaml")
	left, right := filepath.Join(r.dir, "executor-who"), filepath.Join(r.dir, "driver-who")
	execHook, driverHook := r.hook("whoami", left, "allow"), r.hook("whoami", right, "allow")
	driverHook.Placement = "driver"
	r.hookConfig(hookGroups{"SessionStart": {{"startup", []hookCommand{execHook, driverHook}}}}, "")
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	c.prompt(sid, "hook-final", "").wait(t, time.Minute)
	other := r.session(c)
	if _, err := c.conn.CallExtension(c.ctx, legionacp.MethodWorkspace, legionacp.WorkspaceParams{SessionID: other.String(), Reason: legionacp.WorkspaceRelease}); err != nil {
		t.Fatal(err)
	}
	c.prompt(other, "hook-final", "").wait(t, time.Minute)
	driver := r.proc("driver").cmd.Process.Pid
	for _, test := range []struct {
		path string
		want []int
	}{{left, []int{r.proc("executor").cmd.Process.Pid, driver}}, {right, []int{driver, driver}}} {
		lines := readLines(t, test.path)
		if len(lines) != len(test.want) {
			t.Fatalf("%s: %q; want two hook executions", test.path, lines)
		}
		for i, line := range lines {
			field := strings.Fields(line)
			if len(field) != 4 || field[1] != strconv.Itoa(test.want[i]) || field[2] != strconv.Itoa(os.Getuid()) {
				t.Errorf("hook placement %q, want parent %d and host uid %d", line, test.want[i], os.Getuid())
			}
		}
	}
}

func TestHookWorkspaceBinding(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		guarded := r.mkdir("work/guarded")
		claimed := r.mkdir("claimed")
		cmd := r.hook("deny-path", guarded)
		cmd.Placement = "driver"
		r.hookConfig(hookGroups{"PreToolUse": {{"Write", []hookCommand{cmd}}}}, "")
		r.startAll()
		c := r.dial()
		_, err := c.open(claimed)
		var refusal *acp.RequestError
		var detail legionacp.ErrorData
		if !errors.As(err, &refusal) || json.Unmarshal(refusal.Data, &detail) != nil ||
			detail.Code != legionacp.ErrInvalidParams || !strings.Contains(detail.Detail, "workspace") {
			t.Errorf("%s: session/new accepted the wrong workspace or gave the wrong refusal: %v", t.Name(), err)
		}

		// A transferred worktree can differ from the executor's configured root. The
		// executor must refuse a run whose directory differs from the durable claim.
		planRun := func(dir string) executor.Run {
			t.Helper()
			target, err := r.log.Create(r.ctx, event.Person("e2e-owner@example.com"), sessionlog.SessionSpec{
				Agent: "worker", Workspace: &event.WorkspaceRef{ExecutorID: executorID, Dir: dir},
			})
			if err != nil {
				t.Fatal(err)
			}
			epoch, err := r.log.Acquire(r.ctx, target, "workspace-fence-test")
			if err != nil {
				t.Fatal(err)
			}
			args := json.RawMessage(`{"command":"printf actual-directory > x.txt"}`)
			const call = "workspace-fence-call"
			turn := auditEvent(t, event.KindTurnStarted, event.TurnStarted{Turn: 1})
			plan := auditEvent(t, event.KindToolPlanned, event.ToolPlanned{
				Turn: 1, CallID: call, Name: "bash", Args: args, Placement: event.PlacementExecutor,
			})
			if _, err := r.log.Write(r.ctx, target, epoch, turn, plan); err != nil {
				t.Fatal(err)
			}
			return executor.Run{Session: target, Call: call, Epoch: epoch, Name: "bash", Args: args, Dir: dir}
		}
		reg, err := r.log.ResolveExecutor(r.ctx, executorID)
		if err != nil {
			t.Fatal(err)
		}
		ex := executor.NewClient(reg.URL, reg.Token, nil)
		forged := planRun(r.workDir)
		forged.Dir = claimed
		err = ex.Run(r.ctx, forged)
		if err == nil {
			r.waitEvent(forged.Session, "the forged workspace call to finish", event.KindToolResult, nil)
		}
		if _, markerErr := os.Stat(filepath.Join(claimed, "x.txt")); !os.IsNotExist(markerErr) {
			t.Fatalf("%s: the mismatched workspace let the tool run: %v", t.Name(), markerErr)
		}
		if err == nil || !strings.Contains(err.Error(), "workspace") {
			t.Fatalf("the forged run did not get a workspace refusal: %v", err)
		}
		evs := r.events(forged.Session)
		if len(ofKind(evs, event.KindToolPlanned)) != 1 || len(ofKind(evs, event.KindToolStarted)) != 0 {
			t.Fatalf("the mismatched workspace did not refuse the planned tool before start: %+v", evs)
		}

		worktree := r.mkdir("claimed-worktree")
		valid := planRun(worktree)
		if err := ex.Run(r.ctx, valid); err != nil {
			t.Fatalf("the authorized worktree outside the starting directory was refused: %v", err)
		}
		result := r.waitEvent(valid.Session, "the claimed worktree call to finish", event.KindToolResult, nil)
		if got := decode[event.ToolResult](t, result); got.Status != event.StatusOK {
			t.Fatalf("worktree command did not succeed: %+v", got)
		}
		if marker, err := os.ReadFile(filepath.Join(worktree, "x.txt")); err != nil || string(marker) != "actual-directory" {
			t.Fatalf("the approved command did not run in the claimed worktree: %q, %v", marker, err)
		}
		started := ofKind(r.events(valid.Session), event.KindToolStarted)
		if len(started) != 1 || decode[event.ToolStarted](t, started[0]).WorkspaceDir != worktree {
			t.Fatalf("the worktree start did not name the directory it used: %+v", started)
		}

		sid := r.session(c)
		c.prompt(sid, "hook-write", "").wait(t, time.Minute)
		checkHookDenied(t, r, sid, "x.txt", "which this hook guards", 0)
		_, err = c.conn.CallExtension(c.ctx, legionacp.MethodWorkspace, legionacp.WorkspaceParams{
			SessionID: sid.String(), DeliveryID: "wrong-workspace", Reason: legionacp.WorkspacePause,
			Workspace: &legionacp.WorkspaceRef{ExecutorID: executorID, Dir: claimed},
		})
		if !errors.As(err, &refusal) || json.Unmarshal(refusal.Data, &detail) != nil ||
			detail.Code != legionacp.ErrInvalidParams || !strings.Contains(detail.Detail, "workspace") {
			t.Errorf("%s: workspace method accepted the wrong workspace or gave the wrong refusal: %v", t.Name(), err)
		}
		if n := len(ofKind(r.events(sid), event.KindWorkspaceSet)); n != 0 {
			t.Errorf("the mismatched workspace request appended %d workspace_set events", n)
		}
	})
}

func TestHookSources(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		r.mkdir("work/.claude")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "hook-source", "").wait(t, time.Minute)
		var bashOK bool
		evs := r.events(sid)
		for _, ev := range ofKind(evs, event.KindToolPlanned) {
			p := decode[event.ToolPlanned](t, ev)
			_, result, ok := resultOf(t, evs, p.CallID)
			if !ok || result.Status != event.StatusOK {
				t.Fatalf("workspace %s call refused: %s", p.Name, resultText(result))
			}
			bashOK = bashOK || p.Name == "bash" && strings.Contains(resultText(result), "ok")
		}
		if !bashOK {
			t.Fatal("echo ok did not run")
		}
		for _, name := range []string{".claude/settings.json", ".mcp.json"} {
			if _, err := os.Stat(filepath.Join(r.workDir, name)); err != nil {
				t.Fatal(err)
			}
		}
		bundle := r.mkdir("work/plugin/.claude-plugin")
		r.file("work/plugin/.claude-plugin/plugin.json", `{"name":"workspace-plugin"}`)
		r.kill9(r.driverRole())
		r.hookConfig(hookGroups{}, fmt.Sprintf("    bundles: [%q]\n", filepath.Dir(bundle)))
		r.start(r.driverRole())
		c = r.dial()
		sid = r.session(c)
		c.prompt(sid, "hook-final", "").wait(t, time.Minute)
		v := r.waitEvent(sid, "workspace bundle refusal", event.KindModelReply, nil)
		if fault := decode[event.ModelReply](t, v).Fault; fault == nil || !strings.Contains(fault.Detail, filepath.Dir(bundle)) {
			t.Fatalf("workspace bundle was not refused with its source path: %v", fault)
		}
	})
}

func TestChildKeepsParentHooks(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		guarded := r.mkdir("work/guarded")
		workerHook := hookGroups{"PostToolUse": {{"Bash", []hookCommand{r.hook("context", "worker-hook")}}}}
		parentHook := hookGroups{"PreToolUse": {{"Write|Edit", []hookCommand{r.hook("deny-path", guarded)}}}}
		r.hookAgent("worker", workerHook)
		r.hookAgent("lead", parentHook)
		r.startAll()
		c := r.dial()
		parent := r.hookSession(c, "lead")
		c.prompt(parent, "hook-parent", "")
		child := r.child(parent)
		r.waitEvent(child, "the child's first tool result", event.KindToolResult, nil)
		if _, err := os.Stat(filepath.Join(r.workDir, "guarded", "x.txt")); !os.IsNotExist(err) {
			t.Fatalf("guarded/x.txt exists or stat failed: %v", err)
		}
		first := r.waitEvent(child, "the inherited hooks", event.KindInput, nil)
		var inherited []hooks.Spec
		if err := json.Unmarshal(decode[event.Input](t, first).InheritedHooks, &inherited); err != nil || first.Seq != 1 || len(inherited) != 1 {
			t.Fatalf("first child input does not hold one inherited hook: %s (%v)", first.Body, err)
		}
		r.waitEvent(child, "the worker's post-tool fact", event.KindHookRan, func(ev event.Event) bool {
			return decode[event.HookRan](t, ev).Context == "worker-hook"
		})
		r.kill9(r.driverRole())
		r.start(r.driverRole())
		r.waitTurnEnd(child, 1)
		for _, file := range []string{"x.txt", "y.txt"} {
			checkHookDenied(t, r, child, file, "which this hook guards", 0)
		}
		for _, ev := range ofKind(r.events(child), event.KindHookRan) {
			h := decode[event.HookRan](t, ev)
			if h.Event == "PreToolUse" && (h.Source.Kind != "inherited" || h.Source.Name != parent.String()) {
				t.Errorf("inherited hook provenance: %+v, want parent %s", h.Source, parent)
			}
		}
	})
}

func TestFreshChildKeepsBundleHooks(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		const lead, worker, nested, selected = "bundle-lead", "bundle-worker", "bundle-nested", "bundle-selected"
		const deny, post = "bundle guard denied write", "bundle hook ran once"
		task := func(agent, prompt string, tools ...string) mockFields {
			return authorityTool("task", mockFields{"agent": agent, "task": prompt, "tools": tools})
		}
		r := newAuthorityRig(t, m,
			compactionRule(lead, lead, authorityWrite(lead), task("worker", worker, "write", "task"),
				task("selected", selected, "write", "bash"), mockFields{"text": "Children launched.", "wait_file": "finish-lead"}),
			compactionRule(worker, worker, authorityWrite(worker), task("nested", nested, "write"),
				mockFields{"text": "Nested child launched.", "wait_file": "finish-worker"}),
			compactionRule(nested, nested, authorityWrite(nested), mockFields{"text": "Nested probe finished."}),
			compactionRule(selected, selected, authorityWrite(selected),
				authorityTool("bash", mockFields{"command": "printf selected-bundle-probe"}),
				mockFields{"text": "Selected probe finished."}),
			compactionRule("after-selected-post-hook", post, mockFields{"text": "Selected probe finished."}),
		)
		r.mkdir("work/guarded")
		r.mkdir("guard/.claude-plugin")
		r.mkdir("guard/hooks")
		r.file("guard/.claude-plugin/plugin.json", `{"name":"guard"}`)
		groups := authorityGuard(r, deny)
		groups["PostToolUse"] = []hookGroup{{"Bash", []hookCommand{r.hook("context", post)}}}
		r.file("guard/hooks/hooks.json", hookJSON(t, map[string]hookGroups{"hooks": groups}))
		r.hookConfig(hookGroups{}, fmt.Sprintf("    bundles: [%q]\n", filepath.Join(r.dir, "guard")))
		r.hookAgent("lead", nil)
		for _, res := range []struct{ name, bundles string }{{"worker", "[]"}, {"nested", "[]"}, {"selected", "[guard]"}} {
			r.file("agents/"+res.name+".md", fmt.Sprintf("---\nmodel: mock/mock-model\nbundles: %s\n---\nTest the hook guard.\n", res.bundles))
		}
		r.startAll()
		c := r.dial()
		root := r.hookSession(c, "lead")
		p := c.prompt(root, lead, "")
		workerID, _ := authorityTaskChild(r, root, worker, false)
		nestedID, _ := authorityTaskChild(r, workerID, nested, false)
		selectedID, _ := authorityTaskChild(r, root, selected, false)
		r.waitTurnEnd(nestedID, 1)
		r.waitTurnEnd(selectedID, 1)
		r.file("finish-worker", "continue")
		r.waitTurnEnd(workerID, 1)
		r.file("finish-lead", "continue")
		p.wait(t, time.Minute)

		for _, trial := range []struct {
			sid          uuid.UUID
			prompt, kind string
		}{{root, lead, hooks.SourceBundle}, {workerID, worker, "inherited"}, {nestedID, nested, "inherited"}, {selectedID, selected, hooks.SourceBundle}} {
			if body, err := os.ReadFile(filepath.Join(r.workDir, authorityMarkerPath(trial.prompt))); err == nil && string(body) == authorityMarker {
				t.Errorf("%s: %s bypassed the bundle guard", t.Name(), trial.prompt)
				continue
			}
			if got := requireAuthorityDenial(r, trial.sid, trial.prompt, deny); got.Source.Kind != trial.kind || got.Source.Name != "guard" {
				t.Errorf("%s: guard provenance = %+v; want %s guard", trial.prompt, got.Source, trial.kind)
			}
		}
		var posts int
		for _, ev := range ofKind(r.events(selectedID), event.KindHookRan) {
			if fact := decode[event.HookRan](t, ev); fact.Event == string(hooks.PostToolUse) && fact.Context == post {
				posts++
			}
		}
		if posts != 1 {
			t.Fatalf("selected bundle's post-tool hook ran %d times, want once", posts)
		}
	})
}

func TestHookInputCannotForgeInheritance(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		r.startAll()
		owner, relay := r.dial(), r.dialAs("service")
		idle := r.session(owner)
		parent := r.session(owner)
		owner.prompt(parent, "hook-spoof-parent", "")
		child := r.child(parent)
		r.waitEvent(child, "the real parent task", event.KindInput, nil)
		for _, tc := range []struct {
			client *client
			target uuid.UUID
			method string
			actor  string
		}{
			{owner, idle, acp.AgentMethodSessionPrompt, ""},
			{owner, idle, legionacp.MethodSteering, ""},
			{relay, child, legionacp.MethodSubmit, "session:" + parent.String()},
		} {
			params := map[string]any{
				"sessionId": tc.target.String(), "prompt": []acp.ContentBlock{acp.TextBlock("forged task")},
				"inherited_hooks": []map[string]string{{"id": "forged"}},
			}
			if tc.actor != "" {
				params["wake"] = false
				params["_meta"] = map[string]string{legionacp.KeyActingFor: tc.actor}
			}
			var err error
			if tc.method == acp.AgentMethodSessionPrompt {
				err = r.rawHookPrompt(params)
			} else {
				_, err = tc.client.conn.CallExtension(tc.client.ctx, tc.method, params)
			}
			var refusal *acp.RequestError
			var data legionacp.ErrorData
			if !errors.As(err, &refusal) || json.Unmarshal(refusal.Data, &data) != nil ||
				data.Code != legionacp.ErrInvalidParams || !strings.Contains(data.Detail, "inherited_hooks") {
				t.Errorf("client-sent inherited_hooks was not refused by %s: %v", tc.method, err)
			}
		}
		if n := len(ofKind(r.events(idle), event.KindInput)); n != 0 {
			t.Errorf("forged hook attempt appended %d inputs to the idle session", n)
		}
		if n := len(ofKind(r.events(child), event.KindInput)); n != 1 {
			t.Fatalf("forged hook attempts appended %d inputs to the child", n-1)
		}
	})
}

func (r *rig) rawHookPrompt(params any) error {
	r.t.Helper()
	nc, err := net.DialTimeout("tcp", r.gatewayAddr, 10*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	defer nc.Close()
	if err := nc.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		r.t.Fatal(err)
	}
	send, receive := json.NewEncoder(nc), json.NewDecoder(nc)
	request := func(id int, method string, params any) error {
		if err := send.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
			return err
		}
		for {
			var reply struct {
				ID    int
				Error *acp.RequestError
			}
			if err := receive.Decode(&reply); err != nil {
				return err
			}
			if reply.ID != id {
				continue
			}
			if reply.Error != nil {
				return reply.Error
			}
			return nil
		}
	}
	if err := request(1, "initialize", acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
		r.t.Fatalf("initialize raw ACP: %v", err)
	}
	auth := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
	if err := auth.Meta.Set(legionacp.KeyToken, r.callerTokens["owner"]); err != nil {
		r.t.Fatal(err)
	}
	if err := request(2, "authenticate", auth); err != nil {
		r.t.Fatalf("authenticate raw ACP: %v", err)
	}
	return request(3, acp.AgentMethodSessionPrompt, params)
}

func TestSessionStartContext(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		counter := func(name string) string { return filepath.Join(r.dir, name+"-count") }
		context := func(name string) []hookCommand {
			return []hookCommand{r.hook("count", counter(name), "context", "hook context "+name)}
		}
		r.hookConfig(hookGroups{
			"SessionStart":  {{"startup", context("startup")}, {"compact", context("compact")}, {"resume", context("resume")}},
			"SubagentStart": {{"worker", context("subagent")}},
		}, "    resume_after: 1s\n")
		r.hookAgent("lead", hookGroups{"PreToolUse": {{"Write", []hookCommand{r.hook("count", counter("inherited"), "allow")}}}})
		r.startAll()
		c := r.dial()
		sid := r.hookSession(c, "lead")
		c.prompt(sid, "start the root", "").wait(t, time.Minute)
		startup := r.model.forRule(t, "hook-startup")
		if len(startup) < 1 || !bytes.Contains(startup[0].Request, []byte("hook context startup")) {
			t.Fatal("the root's first request did not include startup context")
		}
		child := r.child(sid)
		r.waitTurnEnd(child, 1)
		childEnd := r.waitEvent(sid, "the child end in the parent's log", event.KindInput, func(ev event.Event) bool {
			return decode[event.Input](t, ev).DeliveryID == event.ChildEndDeliveryID(child)
		})
		r.waitEvent(sid, "the parent turn that read the child end", event.KindTurnEnded, func(ev event.Event) bool {
			return containsSeq(decode[event.TurnEnded](t, ev).InputSeqs, childEnd.Seq)
		})
		subagent := r.model.forRule(t, "hook-subagent")
		if len(subagent) < 1 || bytes.Contains(subagent[0].Request, []byte("hook context startup")) {
			t.Fatal("the child did not get its own start context instead of startup")
		}
		if _, err := c.conn.CallExtension(c.ctx, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "shake"}); err != nil {
			t.Fatal(err)
		}
		r.waitEvent(sid, "the compact checkpoint", event.KindCheckpoint, func(e event.Event) bool {
			return decode[event.Checkpoint](t, e).Method == event.MethodShake
		})
		c.prompt(sid, "first model call after compact", "").wait(t, time.Minute)
		reqs := r.model.requests(t)
		if got := messageBytes(t, reqs[len(reqs)-1]); !bytes.Contains(got, []byte("hook context compact")) {
			t.Fatalf("compaction context did not reach the model: %s", got)
		}
		time.Sleep(2 * time.Second)
		c.prompt(sid, "first model call after idle", "").wait(t, time.Minute)
		reqs = r.model.requests(t)
		if got := messageBytes(t, reqs[len(reqs)-1]); !bytes.Contains(got, []byte("hook context resume")) {
			t.Fatalf("resume context did not reach the model: %s", got)
		}
		for name, want := range map[string]int{"startup": 1, "subagent": 1, "compact": 1, "resume": 1, "inherited": 2} {
			if lines := readLines(t, counter(name)); len(lines) != want {
				t.Errorf("%s ran %d times, want %d", name, len(lines), want)
			}
		}
	})
}

func TestHookFactBeforeAct(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "hooks.yaml")
		r.mkdir("work/guarded")
		dsn, fault := testdb.CommitFaults(t, r.dsn)
		r.proxyDSNFile = r.file("hook-proxy-dsn", dsn+"\n")
		count, ready, release := filepath.Join(r.dir, "hook-count"), filepath.Join(r.dir, "hook-ready"), filepath.Join(r.dir, "hook-release")
		// Arm the commit fault after the model reply and call plan have committed.
		command := fmt.Sprintf("if [ ! -e '%s' ]; then touch '%s'; while [ ! -e '%s' ]; do sleep 0.02; done; fi; exec '%s' count '%s' allow",
			release, ready, release, binary(t, "hookfixture"), count)
		r.hookConfig(hookGroups{"PreToolUse": {{"Write", []hookCommand{{Type: "command", Command: command}}}}}, "")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "hook-write", "")
		testwait.Eventually(t, "the pre-tool hook to start", func() bool {
			_, err := os.Stat(ready)
			return err == nil
		})
		held := fault.HoldReply("insert into events", time.Minute)
		r.file("hook-release", "")
		select {
		case <-held:
		case <-time.After(20 * time.Second):
			t.Fatal("the Postgres proxy did not hold the hook write's commit reply")
		}
		r.waitEvent(sid, "the committed allow fact", event.KindHookRan, nil)
		r.kill9(r.driverRole())
		path := filepath.Join(r.workDir, "guarded", "x.txt")
		if _, err := os.Stat(path); !os.IsNotExist(err) || len(ofKind(r.events(sid), event.KindToolStarted)) != 0 {
			t.Fatalf("the old driver started the tool before the allow commit returned: %v", err)
		}
		r.start(r.driverRole())
		r.waitTurnEnd(sid, 1)
		switch n := len(readLines(t, count)); {
		case n == 2:
			t.Fatal("the hook ran twice")
		case n != 1:
			t.Fatalf("the hook ran %d times, want once", n)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "should-not-exist" {
			t.Fatalf("recovered driver did not complete the never-started call: %q (%v)", data, err)
		}
	})
}

func (r *rig) hookSession(c *client, name string, budgetKey ...string) uuid.UUID {
	r.t.Helper()
	req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
	if err := req.Meta.Set(legionacp.KeyAgent, name); err != nil {
		r.t.Fatal(err)
	}
	if len(budgetKey) != 0 {
		if err := req.Meta.Set(legionacp.KeyBudgetKey, budgetKey[0]); err != nil {
			r.t.Fatal(err)
		}
	}
	res, err := c.conn.NewSession(c.ctx, req)
	if err != nil {
		r.t.Fatal(err)
	}
	sid, err := uuid.Parse(string(res.SessionId))
	if err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	r.sessions = append(r.sessions, sid)
	r.mu.Unlock()
	return sid
}

func (r *rig) hookAgent(name string, group hookGroups) {
	r.file("agents/"+name+".md", fmt.Sprintf("---\nname: %s\ndescription: Hook test agent.\nmodel: mock/mock-model\nhooks: %s\n---\nFollow the test script.\n", name, hookJSON(r.t, group)))
}
