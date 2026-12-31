package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	inventoryHeldScript = 2500 + iota
	inventoryHeldChild
	inventoryPostmaster
	inventoryBackend
	inventoryTesterInit
	inventoryTesterShim
	inventoryTesterAgent
	inventoryTesterRenewer
	inventoryTesterWorkspaceRead
	inventoryTesterWarmUpNode
	inventoryTesterWarmUpScript
	inventoryTesterCopyBuild
	inventoryTesterBroker
	inventoryTesterHelper
	inventoryTesterEval
	inventoryTesterCommand
	inventoryTesterAgentNamed
	inventoryTesterOrphan
	inventoryPlannerInit
	inventoryPlannerShim
	inventoryPlannerWrapper
	inventoryReviewerInit
	inventoryReviewerShim
	inventoryReviewerBridge
	inventoryReviewerClaude
	inventoryReviewerMCP
	inventoryReviewerCommand
	inventoryReviewerFakeMCP
)

const plannerNamespace = "pid:[4026532300]"

func TestPodClassifierMarksTheAgentOfEachRoleAndNothingElse(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher := guardSelf
	bin := t.TempDir()
	omp := filepath.Join(bin, "omp")
	if err := testexec.WriteFile(omp, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "omp-link")
	if err := os.Symlink(omp, link); err != nil {
		t.Fatal(err)
	}
	ompStart := shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sh", "-c", `exec "$@"`, "legion-start", link}, AgentExecutable: link}
	agent, err := resolveAgentExecutable(ompStart, ompStart.Env)
	if err != nil {
		t.Fatalf("the Oh My Pi start's agent executable does not resolve: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(link); err != nil || agent != resolved || agent == link {
		t.Fatalf("the Oh My Pi start's agent executable is %q, want %q, its link %s resolved (%v)", agent, resolved, link, err)
	}
	claudeStart := shimwire.LauncherStart{ID: "start-2", Generation: 1, Argv: []string{exe, claudeBridgeArgument}, AgentExecutable: exe,
		Env: []string{claudelaunch.SessionVariable + "=" + claudelaunch.NewSessionID()}}
	claudeAgent, err := resolveAgentExecutable(claudeStart, claudeStart.Env)
	if err != nil || claudeAgent != "" {
		t.Fatalf("the Claude Code start's agent executable is %q (%v), want none and no error", claudeAgent, err)
	}
	for _, start := range []shimwire.LauncherStart{{Generation: 1}, {Generation: 1, AgentExecutable: "omp"}, {Generation: 1, AgentExecutable: filepath.Join(bin, "gone")}} {
		if got, err := resolveAgentExecutable(start, nil); err == nil || got != "" {
			t.Fatalf("a start naming the agent executable %q has the agent executable %q and the error %v, want none and an error", start.AgentExecutable, got, err)
		}
	}

	rolesDir := t.TempDir()
	data := filepath.Join(rolesDir, TestPGDirName, "data")
	const postgres = "/usr/lib/postgresql/17/bin/postgres"
	const node = "/opt/codegraph/node"
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: inventoryHeldScript, ppid: launcher, exe: "/usr/bin/dash", args: []string{"/bin/sh", "/usr/local/bin/legion-testpg", "ensure"}},
		guardProcess{pid: inventoryHeldChild, ppid: inventoryHeldScript, exe: "/usr/lib/postgresql/17/bin/pg_ctl", args: []string{"pg_ctl", "start"}},
		guardProcess{pid: inventoryPostmaster, ppid: launcher, exe: postgres, args: []string{postgres, "-D", data}, cwd: data, anon: 300 * guardMiB},
		guardProcess{pid: inventoryBackend, ppid: inventoryPostmaster, exe: postgres, args: []string{"postgres: legion_test legion_test 127.0.0.1(40000) idle"}, cwd: data},

		guardProcess{pid: inventoryTesterInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterShim, ppid: inventoryTesterInit, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterAgent, ppid: inventoryTesterShim, exe: agent, args: []string{link, "--mode", "rpc"}, ns: testerNamespace, anon: 2 * guardGiB},
		guardProcess{pid: inventoryTesterRenewer, ppid: inventoryTesterShim, exe: "/usr/local/bin/agent-secrets", args: []string{"agent-secrets", "renew"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterWorkspaceRead, ppid: inventoryTesterShim, exe: "/usr/local/bin/jj", args: []string{"jj", "log", "-R", "/workspace", "-r", "@", "--no-graph", "-T", "commit_id"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterWarmUpNode, ppid: inventoryTesterShim, exe: node, args: []string{node, "--liftoff-only", "/opt/codegraph/lib/dist/bin/codegraph.js", "index"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterWarmUpScript, ppid: inventoryTesterShim, exe: "/usr/bin/dash", args: []string{"/bin/sh", "/opt/codegraph/bin/codegraph", "init", "-i"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterCopyBuild, ppid: inventoryTesterInit, exe: exe, args: []string{exe, shimArgument, "host", "warm-codegraph-pod-run", "/workspace.d"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterBroker, ppid: inventoryTesterAgent, exe: agent, args: []string{link, "__omp_worker_daemon_broker"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterHelper, ppid: inventoryTesterBroker, exe: agent, args: []string{link, "__omp_worker_lsp_mux"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterEval, ppid: inventoryTesterAgent, exe: agent, args: []string{link, ompEvalKernel}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterCommand, ppid: inventoryTesterAgent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterAgentNamed, ppid: inventoryTesterCommand, exe: agent, args: []string{link, "--mode", "rpc"}, ns: testerNamespace},
		guardProcess{pid: inventoryTesterOrphan, ppid: inventoryTesterInit, exe: agent, args: []string{link, "--mode", "rpc"}, ns: testerNamespace},

		guardProcess{pid: inventoryPlannerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "planner"}, ns: plannerNamespace},
		guardProcess{pid: inventoryPlannerShim, ppid: inventoryPlannerInit, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon"}, ns: plannerNamespace},
		guardProcess{pid: inventoryPlannerWrapper, ppid: inventoryPlannerShim, exe: "/usr/bin/dash", args: []string{"/bin/sh", "-c", `exec "$@"`, "legion-start", link}, ns: plannerNamespace},

		guardProcess{pid: inventoryReviewerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "reviewer"}, ns: reviewerNamespace},
		guardProcess{pid: inventoryReviewerShim, ppid: inventoryReviewerInit, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon"}, ns: reviewerNamespace},
		guardProcess{pid: inventoryReviewerBridge, ppid: inventoryReviewerShim, exe: exe, args: []string{"legion", claudeBridgeArgument, "--", "/usr/local/bin/claude", "-p"}, ns: reviewerNamespace},
		guardProcess{pid: inventoryReviewerClaude, ppid: inventoryReviewerBridge, exe: "/usr/local/bin/claude", args: []string{"/usr/local/bin/claude", "-p"}, ns: reviewerNamespace, anon: guardGiB},
		guardProcess{pid: inventoryReviewerMCP, ppid: inventoryReviewerClaude, exe: "/usr/local/bin/bun", args: []string{"/usr/local/bin/bun", "/opt/legion" + claudeMCPServerSuffix}, ns: reviewerNamespace},
		guardProcess{pid: inventoryReviewerCommand, ppid: inventoryReviewerClaude, exe: "/usr/bin/bash", args: []string{"bash", "-c", "npm test"}, ns: reviewerNamespace},
		guardProcess{pid: inventoryReviewerFakeMCP, ppid: inventoryReviewerCommand, exe: "/usr/local/bin/bun", args: []string{"bun", "/work" + claudeMCPServerSuffix}, ns: reviewerNamespace},
	)
	managers := []*manager{
		{role: "tester", child: &child{pid: inventoryTesterInit, agent: agent}},
		{role: "planner", child: &child{pid: inventoryPlannerInit, agent: agent}},
		{role: "reviewer", child: &child{pid: inventoryReviewerInit, agent: claudeAgent}},
	}
	classes := newPodClassifier(rolesDir, managers, &pidGuard{pids: map[int]bool{inventoryHeldScript: true}}, guardSelf).classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid              int
		protected, agent bool
		what             string
	}{
		{launcher, true, false, "the launcher"},
		{inventoryHeldScript, true, false, "a process the launcher holds"},
		{inventoryHeldChild, true, false, "that process's child"},
		{inventoryPostmaster, true, false, "the test database"},
		{inventoryBackend, true, false, "a backend of the test database"},
		{inventoryTesterInit, true, false, "a role-init"},
		{inventoryTesterShim, true, false, "a shim"},
		{inventoryTesterAgent, true, true, "the agent, once its start wrapper exec'd it"},
		{inventoryTesterRenewer, true, false, "the secrets renewer"},
		{inventoryTesterWorkspaceRead, true, false, "the jj of a workspace read"},
		{inventoryTesterWarmUpNode, false, false, "the CodeGraph warm-up, node on codegraph.js"},
		{inventoryTesterWarmUpScript, false, false, "the CodeGraph warm-up, its script under its shell"},
		{inventoryTesterCopyBuild, false, false, "a task's working copy's detached build, which the role-init took over"},
		{inventoryTesterBroker, true, false, "the daemon broker, an Oh My Pi helper"},
		{inventoryTesterHelper, true, false, "an Oh My Pi helper the broker started"},
		{inventoryTesterEval, false, false, "the JavaScript eval kernel"},
		{inventoryTesterCommand, false, false, "a command"},
		{inventoryTesterAgentNamed, false, false, "a command that runs the agent's executable, no child of the shim"},
		{inventoryTesterOrphan, false, false, "an orphan the role-init adopted that runs the agent's executable"},
		{inventoryPlannerInit, true, false, "the planner's role-init"},
		{inventoryPlannerShim, true, false, "the planner's shim"},
		{inventoryPlannerWrapper, true, false, "a start wrapper that has not exec'd the agent yet"},
		{inventoryReviewerBridge, true, false, "a Claude Code bridge, a Legion process"},
		{inventoryReviewerClaude, true, false, "the bridge's claude"},
		{inventoryReviewerMCP, true, false, "claude's MCP server"},
		{inventoryReviewerCommand, false, false, "a command claude started"},
		{inventoryReviewerFakeMCP, false, false, "a lookalike of the MCP server under a command"},
	} {
		if got := classes[tc.pid]; got.Protected != tc.protected || got.Agent != tc.agent {
			t.Errorf("%s (pid %d): %+v, want protected %t and agent %t", tc.what, tc.pid, got, tc.protected, tc.agent)
		}
	}
	var agents []int
	for pid, class := range classes {
		if class.Agent {
			agents = append(agents, pid)
		}
	}
	if !slices.Equal(agents, []int{inventoryTesterAgent}) {
		t.Fatalf("the agents are %v, want the tester's %d alone", agents, inventoryTesterAgent)
	}
}

func TestPodClassifierProtectsOnlyTheDirectCodexAppServer(t *testing.T) {
	t.Parallel()
	const binary = "/opt/legion/codex/bin/codex"
	const (
		initPID = 3000 + iota
		shimPID
		bridgePID
		serverPID
		toolPID
		lookalikePID
	)
	exe, parent := launcherExe(t), guardSelf
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: initPID, ppid: parent, exe: exe, args: []string{"legion", "launcher", "role-init"}},
		guardProcess{pid: shimPID, ppid: initPID, exe: exe, args: []string{"legion", "worker-shim"}},
		guardProcess{pid: bridgePID, ppid: shimPID, exe: exe, args: []string{"legion", "codex-bridge", "--", binary, "app-server"}},
		guardProcess{pid: serverPID, ppid: bridgePID, exe: binary, args: []string{binary, "app-server", "--listen", "unix://"}},
		guardProcess{pid: toolPID, ppid: serverPID, exe: "/bin/sh", args: []string{"/bin/sh", "-c", "make"}},
		guardProcess{pid: lookalikePID, ppid: toolPID, exe: binary, args: []string{binary, "app-server"}},
	)
	managers := []*manager{{role: "implementer", child: &child{pid: initPID}}}
	classes := newPodClassifier(t.TempDir(), managers, &pidGuard{}, guardSelf).classify(scanTable(t, pod))
	for pid, want := range map[int]bool{bridgePID: true, serverPID: true, toolPID: false, lookalikePID: false} {
		if got := classes[pid]; got.Role != "implementer" || got.Protected != want {
			t.Errorf("pid %d: class %+v, want implementer and Protected=%t", pid, got, want)
		}
	}
}

func TestControllerClassifierMarksNoAgent(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, nil)
	m := &manager{role: "controller", child: &child{pid: ctlShim, agent: controllerOmp}}
	classes := newControllerClassifier(m, &pidGuard{pids: map[int]bool{ctlHeld: true}}, guardSelf).classify(scanTable(t, pod))
	if !classes[ctlOmp].Protected {
		t.Fatalf("the controller's Oh My Pi is %+v, want it protected", classes[ctlOmp])
	}
	for pid, class := range classes {
		if class.Agent {
			t.Errorf("pid %d is %+v, want no agent in the controller's pod", pid, class)
		}
	}
}

func agentKillReport(sequence uint64, pid int) shimwire.LauncherMemoryKill {
	r := guardKillReport(sequence, pid)
	r.Cause = shimwire.MemoryKillCauseGuardAgent
	return r
}

func guardKillReport(sequence uint64, pid int) shimwire.LauncherMemoryKill {
	return shimwire.LauncherMemoryKill{Guard: "0123456789abcdef", Sequence: sequence, PID: pid, Executable: "omp",
		SizeBytes: 1500 * guardMiB, ReadingBytes: 3200 * guardMiB, CounterBytes: 3900 * guardMiB, LimitBytes: guardLimit,
		At: time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)}
}

func agentKillsAck(agentKills bool) shimwire.LauncherHelloAck {
	ack := defaultsAck()
	ack.AgentKills = agentKills
	return ack
}

func TestMemoryGuardSendsAnAgentKillReportOnlyOnAConnectionWhoseAcknowledgementCarriesAgentKills(t *testing.T) {
	t.Parallel()
	const noAgentKills = "reason=this connection's acknowledgement carries no agentKills, so the daemon behind it may not know the report"
	cfg, tokens := issueRolesConfig(t, false, "tester")
	m, listener, stderr := servedManager(t, tokens[0], cfg, agentKillReport(1, 901), guardKillReport(2, 902))
	conn := acceptRole(t, listener)
	conn.acknowledgeWith(agentKillsAck(false))
	if got := conn.nextMemoryKill(); got != guardKillReport(2, 902) {
		t.Fatalf("the connection without agentKills carries %+v, want the command's report behind the agent's, %+v", got, guardKillReport(2, 902))
	}
	conn.noMemoryKill("after the command's report, the connection without agentKills")
	dropped := func(sequence uint64, pid int) string {
		return fmt.Sprintf("tester: launcher: memory guard: report dropped sequence=%d pid=%d %s", sequence, pid, noAgentKills)
	}
	if !strings.Contains(stderr.String(), dropped(1, 901)) {
		t.Fatalf("the launcher logged %s, want the line %q", stderr.String(), dropped(1, 901))
	}

	reconnect := func(conn *roleConn, report shimwire.LauncherMemoryKill, ack shimwire.LauncherHelloAck) *roleConn {
		t.Helper()
		ended := func() int { return strings.Count(stderr.String(), "tester: launcher: daemon connection: ") }
		before := ended()
		_ = conn.conn.Close()
		if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool { return ended() > before }) {
			t.Fatalf("the launcher never saw the tester's connection end; its log: %s", stderr.String())
		}
		m.queueMemoryKill(report)
		next := acceptRole(t, listener)
		next.acknowledgeWith(ack)
		return next
	}
	conn = reconnect(conn, agentKillReport(3, 903), agentKillsAck(true))
	if got := conn.nextMemoryKill(); got != agentKillReport(3, 903) {
		t.Fatalf("the connection with agentKills carries %+v, want the agent's report queued before it, %+v", got, agentKillReport(3, 903))
	}
	conn.noMemoryKill("after the agent's report, the connection with agentKills")
	conn = reconnect(conn, agentKillReport(4, 904), agentKillsAck(false))
	conn.noMemoryKill("a connection without agentKills, with an agent's report queued before it")
	if !strings.Contains(stderr.String(), dropped(4, 904)) {
		t.Fatalf("the launcher logged %s, want the line %q", stderr.String(), dropped(4, 904))
	}
	if strings.Contains(stderr.String(), "report dropped sequence=3 ") || strings.Contains(stderr.String(), "report dropped sequence=2 ") {
		t.Fatalf("the launcher logged %s, want no line dropping a report a connection carried", stderr.String())
	}
}

const (
	agentTesterInit = 2600 + iota
	agentTesterShim
	agentTesterAgent
	agentTesterCommand
	agentReviewerInit
	agentReviewerShim
	agentReviewerAgent
	agentReviewerCommand
)

func agentRoles(t *testing.T, command uint64) (*guardPod, *guardRig, map[string]*roleConn, *lockedBuffer) {
	t.Helper()
	exe := launcherExe(t)
	launcher := guardSelf
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: agentTesterInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: agentTesterShim, ppid: agentTesterInit, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: agentTesterAgent, ppid: agentTesterShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, ns: testerNamespace, anon: guardGiB},
		guardProcess{pid: agentTesterCommand, ppid: agentTesterAgent, exe: "/usr/bin/python3.13", args: []string{"python3", "build.py"}, ns: testerNamespace, anon: command},
		guardProcess{pid: agentReviewerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "reviewer"}, ns: reviewerNamespace},
		guardProcess{pid: agentReviewerShim, ppid: agentReviewerInit, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon"}, ns: reviewerNamespace},
		guardProcess{pid: agentReviewerAgent, ppid: agentReviewerShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, ns: reviewerNamespace, anon: guardGiB},
		guardProcess{pid: agentReviewerCommand, ppid: agentReviewerAgent, exe: "/usr/bin/python3.13", args: []string{"python3", "test.py"}, ns: reviewerNamespace, anon: 100 * guardMiB},
	)
	rig := useGuardPod(t, pod, nil)
	cfg, tokens := issueRolesConfig(t, false, "tester", "reviewer")
	listener := listenForLauncher(t, tokens...)
	stderr := &lockedBuffer{}
	cfg.Connect, cfg.PodUID, cfg.Stdout, cfg.Stderr, cfg.StopGrace = "tcp://"+listener.Addr().String(), "pod-1", stderr, stderr, 2*time.Second
	cfg.selfPID = guardSelf
	cfg = launcherFor(t, cfg)
	pids := &pidGuard{}
	managers, err := newManagers(cfg, pids)
	if err != nil {
		t.Fatal(err)
	}
	inits := map[string]int{"tester": agentTesterInit, "reviewer": agentReviewerInit}
	for _, m := range managers {
		m.mu.Lock()
		m.child = &child{generation: 7, pid: inits[m.role], agent: controllerOmp}
		m.mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	guarded := serveMemoryGuard(ctx, cfg, managers, pids)
	served := make([]chan struct{}, len(managers))
	for i, m := range managers {
		served[i] = make(chan struct{})
		go func() {
			defer close(served[i])
			_, err := m.serve(ctx, listener.Addr().String(), testDialTCP)
			listener.codeReturned(err)
		}()
	}
	t.Cleanup(func() {
		cancel()
		for what, done := range map[string]<-chan struct{}{"the tester's connection": served[0], "the reviewer's connection": served[1], "the memory guard": guarded} {
			select {
			case <-done:
			case <-time.After(cleanupBound(t)):
				t.Errorf("%s did not return after its context ended; the launcher's log: %s", what, stderr.String())
			}
		}
	})
	rig.started()
	conns := map[string]*roleConn{}
	for range managers {
		conn := acceptRole(t, listener)
		conns[conn.hello.Role] = conn
	}
	return pod, rig, conns, stderr
}

func (r *guardRig) baseStay() {
	r.t.Helper()
	r.pod.setAnon(2800 * guardMiB)
	if !testwait.Holds(testwait.Remaining(r.t), testwait.Poll, func() bool {
		r.tick()
		return strings.Contains(r.log(), "launcher: memory guard: processes trigger=band ")
	}) {
		r.t.Fatalf("the guard never wrote the band scan's processes line; its log:\n%s", r.log())
	}
}

func TestMemoryGuardEndsOnlyTheAgentOfARoleWhoseOwnAcknowledgementCarriesAgentKills(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		reviewer uint64
		ended    bool
	}{
		{"the reviewer's agent grew by the floor or more", 500 * guardMiB, true},
		{"the reviewer's agent grew by less than the floor", 300 * guardMiB, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod, rig, conns, stderr := agentRoles(t, 100*guardMiB)
			conns["tester"].acknowledgeWith(agentKillsAck(false))
			conns["reviewer"].acknowledgeWith(agentKillsAck(true))
			rig.baseStay()
			pod.add(
				guardProcess{pid: agentTesterAgent, ppid: agentTesterShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, ns: testerNamespace, anon: 2 * guardGiB},
				guardProcess{pid: agentReviewerAgent, ppid: agentReviewerShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, ns: reviewerNamespace, anon: guardGiB + tc.reviewer},
			)
			pod.setAnon(3200 * guardMiB)
			rig.tick()
			if !tc.ended {
				if kills := rig.signal.kills(); len(kills) != 0 {
					t.Fatalf("the guard killed %v, want none: the tester's acknowledgement lacks agentKills and the reviewer's agent grew by less than the floor; its log:\n%s", kills, rig.log())
				}
				if stopped := guardLines(stderr, "stopped for this rise reason=nothing to end "); len(stopped) != 1 {
					t.Fatalf("the stopped lines are %q, want one; its log:\n%s", stopped, rig.log())
				}
				for role, conn := range conns {
					conn.noMemoryKill("the " + role + "'s connection after a rise given up")
				}
				return
			}
			if kills := rig.signal.kills(); !slices.Equal(kills, []int{agentReviewerAgent}) {
				t.Fatalf("the guard killed %v, want the reviewer's agent %d alone and never the tester's %d; its log:\n%s", kills, agentReviewerAgent, agentTesterAgent, rig.log())
			}
			report := conns["reviewer"].nextMemoryKill()
			if report.PID != agentReviewerAgent || report.Cause != shimwire.MemoryKillCauseGuardAgent || report.SizeBytes != guardGiB+tc.reviewer || report.Guard != rig.id() {
				t.Fatalf("the reviewer's connection carries %+v, want the report of its agent %d at %d bytes with the guard-agent cause", report, agentReviewerAgent, guardGiB+tc.reviewer)
			}
			conns["tester"].noMemoryKill("the tester's connection")
			want := fmt.Sprintf("launcher: memory guard: ended pid=%d role=reviewer size=%d reading=%d ", agentReviewerAgent, guardGiB+tc.reviewer, 3200*guardMiB)
			if ended := guardLines(stderr, "ended "); len(ended) != 1 || !strings.HasPrefix(ended[0], want) || !strings.Contains(ended[0], " rule=agent sizes=reading ") {
				t.Fatalf("the ended lines are %q, want one starting %q of rule=agent", ended, want)
			}
		})
	}
}

func TestANewLauncherMeetingAnOlderDaemonEndsNoAgentAndKeepsItsOtherKills(t *testing.T) {
	t.Parallel()
	older := defaultsAck()
	if line, err := json.Marshal(older); err != nil || strings.Contains(string(line), "agentKills") {
		t.Fatalf("the older daemon's acknowledgement encodes as %s (%v), want no agentKills member", line, err)
	}
	pod, rig, conns, stderr := agentRoles(t, 600*guardMiB)
	for _, conn := range conns {
		conn.acknowledgeWith(older)
	}
	rig.baseStay()
	pod.add(guardProcess{pid: agentTesterAgent, ppid: agentTesterShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, ns: testerNamespace, anon: 2 * guardGiB})
	pod.setAnon(3200 * guardMiB)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{agentTesterCommand}) {
		t.Fatalf("the guard killed %v, want the tester's command %d; its log:\n%s", kills, agentTesterCommand, rig.log())
	}
	if report := conns["tester"].nextMemoryKill(); report.PID != agentTesterCommand || report.Cause != shimwire.MemoryKillCauseGuard {
		t.Fatalf("the tester's connection carries %+v, want the report of its command %d with the guard's own cause", report, agentTesterCommand)
	}
	rig.tick()
	rig.tickAfter(time.Duration(shimwire.MemoryGuardWaitDefault) * time.Second)
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{agentTesterCommand}) {
		t.Fatalf("the guard killed %v, want the tester's command alone and no agent; its log:\n%s", kills, rig.log())
	}
	if stopped := guardLines(stderr, "stopped for this rise reason=not fallen "); len(stopped) != 1 {
		t.Fatalf("the stopped lines are %q, want one of reason not fallen; its log:\n%s", guardLines(stderr, "stopped "), rig.log())
	}
	for role, conn := range conns {
		conn.noMemoryKill("the " + role + "'s connection after the rise was given up")
	}
	if strings.Contains(stderr.String(), "report dropped") {
		t.Fatalf("the launcher logged %s, want no report dropped: the guard made no report of an agent", stderr.String())
	}
}

const (
	runInit = 3100 + iota
	runAdapter
	runClaude
	runToolServer
	runCommand
	runBuild
	runClaudeUnderCommand
	runFakeToolServer
	runFakeCommandInit
	runOrphan
	runOrphanChild
	runDispatchInit
	runDispatch
	runDispatchChild
	runHeldJJ
)

const (
	runAdapterScript = "/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"
	runClaudeBinary  = "/legion/scratch/state/tester/claude-code/claude"
	runNamespace     = "pid:[4026532400]"
)

// Oh My Pi has no adapter, so what it starts is a command and not the agent.
func TestTheGuardKnowsOhMyPiOfARunOverACP(t *testing.T) {
	t.Parallel()
	const omp = "/opt/omp/bin/omp.real"
	const (
		initPID = 3300 + iota
		ompPID
		helperPID
		commandPID
		orphanPID
	)
	exe := launcherExe(t)
	run := func(pid int) *child {
		active := agentRunOf(pid)
		active.agent = omp
		return active
	}
	for name, tc := range map[string]struct {
		parent   int
		classify func(*memoryguard.Table) map[int]memoryguard.Class
		agent    bool
	}{
		"in a pod of roles":  {initPID, newPodClassifier(t.TempDir(), []*manager{{role: "tester", child: run(initPID)}}, &pidGuard{}, guardSelf).classify, true},
		"without namespaces": {guardSelf, newControllerClassifier(&manager{role: "tester", child: run(ompPID)}, &pidGuard{}, guardSelf).classify, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pod := newGuardPod(t)
			pod.addLauncher(exe, 0)
			if tc.parent == initPID {
				pod.add(guardProcess{pid: initPID, ppid: guardSelf, exe: exe, args: []string{"legion", "launcher", RoleInitSubcommand, "--role", "tester"}, ns: testerNamespace})
			}
			pod.add(
				guardProcess{pid: ompPID, ppid: tc.parent, exe: omp, args: []string{omp, "acp"}, ns: testerNamespace},
				guardProcess{pid: helperPID, ppid: ompPID, exe: omp, args: []string{omp, "__omp_worker_daemon_broker"}, ns: testerNamespace},
				guardProcess{pid: commandPID, ppid: ompPID, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make"}, ns: testerNamespace},
				guardProcess{pid: orphanPID, ppid: tc.parent, exe: omp, args: []string{omp, "-p", "a question"}, ns: testerNamespace},
			)
			classes := tc.classify(scanTable(t, pod))
			for pid, want := range map[int]memoryguard.Class{
				ompPID:     {Role: "tester", Protected: true, Session: true, Agent: tc.agent},
				helperPID:  {Role: "tester", Protected: true},
				commandPID: {Role: "tester"},
				orphanPID:  {Role: "tester"},
			} {
				if got := classes[pid]; got != want {
					t.Errorf("pid %d: %+v, want %+v", pid, got, want)
				}
			}
		})
	}
}

// Oh My Pi's start script runs in the place of the agent until it starts Oh My Pi, and the guard must not end it.
func TestTheGuardSparesTheStartScriptOfOhMyPiOverACP(t *testing.T) {
	t.Parallel()
	const (
		initPID = 3400 + iota
		scriptPID
		setupPID
	)
	active := agentRunOf(initPID)
	active.agent = "/opt/omp/bin/omp.real"
	pod := newGuardPod(t)
	exe := launcherExe(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: initPID, ppid: guardSelf, exe: exe, args: []string{"legion", "launcher", RoleInitSubcommand, "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: scriptPID, ppid: initPID, exe: "/usr/bin/dash", args: []string{"/bin/sh", "-c", `make setup && exec "$@"`, "legion-start", active.agent, "acp"}, ns: testerNamespace},
		guardProcess{pid: setupPID, ppid: scriptPID, exe: "/usr/bin/make", args: []string{"make", "setup"}, ns: testerNamespace},
	)
	classes := newPodClassifier(t.TempDir(), []*manager{{role: "tester", child: active}}, &pidGuard{}, guardSelf).classify(scanTable(t, pod))
	for pid, want := range map[int]memoryguard.Class{
		scriptPID: {Role: "tester", Protected: true, Session: true},
		setupPID:  {Role: "tester"},
	} {
		if got := classes[pid]; got != want {
			t.Errorf("pid %d: %+v, want %+v", pid, got, want)
		}
	}
}

func agentRunOf(pid int) *child { return &child{pid: pid, runEnded: make(chan struct{})} }

func agentRunTree(t *testing.T, sizes map[int]uint64, controller bool) *guardPod {
	t.Helper()
	exe, launcher := launcherExe(t), guardSelf
	roleInit := func(options ...string) []string {
		return slices.Concat([]string{exe, "launcher", RoleInitSubcommand, "--roles-dir", "/var/run/roles"}, options)
	}
	adapterParent, dispatchParent, namespace, dispatchNamespace := runInit, runDispatchInit, testerNamespace, runNamespace
	if controller {
		adapterParent, dispatchParent, namespace, dispatchNamespace = launcher, launcher, "", ""
	}
	pod := newGuardPod(t)
	pod.addLauncher(exe, sizes[launcher])
	processes := []guardProcess{
		{pid: runAdapter, ppid: adapterParent, exe: "/usr/local/bin/node", args: []string{"/usr/local/bin/node", runAdapterScript}, ns: namespace},
		{pid: runClaude, ppid: runAdapter, exe: runClaudeBinary, args: []string{runClaudeBinary, "--output-format", "stream-json"}, ns: namespace},
		{pid: runToolServer, ppid: runClaude, exe: "/usr/local/bin/bun", args: []string{"/usr/local/bin/bun", "/opt/legion" + claudeMCPServerSuffix}, ns: namespace},
		{pid: runCommand, ppid: runClaude, exe: "/usr/bin/bash", args: []string{"bash", "-c", "go test ./..."}, ns: namespace},
		{pid: runBuild, ppid: runCommand, exe: "/usr/local/go/bin/go", args: []string{"go", "test", "./..."}, ns: namespace},
		{pid: runClaudeUnderCommand, ppid: runCommand, exe: runClaudeBinary, args: []string{runClaudeBinary, "-p", "a question"}, ns: namespace},
		{pid: runFakeToolServer, ppid: runCommand, exe: "/usr/local/bin/bun", args: []string{"bun", "/work" + claudeMCPServerSuffix}, ns: namespace},
		{pid: runFakeCommandInit, ppid: runCommand, exe: exe, args: roleInit("--"+OwnHomeFlag, "--role", "reviewer", "--", "make"), ns: namespace},
		{pid: runOrphan, ppid: adapterParent, exe: "/usr/local/bin/node", args: []string{"/usr/local/bin/node", runAdapterScript}, ns: namespace},
		{pid: runOrphanChild, ppid: runOrphan, exe: runClaudeBinary, args: []string{runClaudeBinary}, ns: namespace},
		{pid: runDispatch, ppid: dispatchParent, exe: "/usr/local/bin/dispatch", args: []string{"dispatch", "resend", "--role", "reviewer"}, ns: dispatchNamespace},
		{pid: runDispatchChild, ppid: runDispatch, exe: "/usr/local/bin/agent-secrets", args: []string{"agent-secrets", "renew"}, ns: dispatchNamespace},
		{pid: runHeldJJ, ppid: launcher, exe: "/usr/local/bin/jj", args: []string{"jj", "log", "--role", "reviewer"}},
	}
	if !controller {
		processes = append(processes,
			guardProcess{pid: runInit, ppid: launcher, exe: exe, args: roleInit("--role", "tester", "--", "node", runAdapterScript), ns: namespace},
			guardProcess{pid: runDispatchInit, ppid: launcher, exe: exe, args: roleInit("--"+OwnHomeFlag, "--role", "tester", "--", "dispatch", "resend", "--role", "reviewer"), ns: dispatchNamespace})
	}
	for _, gp := range processes {
		gp.anon = sizes[gp.pid]
		pod.add(gp)
	}
	return pod
}

func TestPodClassifierKnowsTheAgentThatTheLauncherRunsItself(t *testing.T) {
	t.Parallel()
	pod := agentRunTree(t, nil, false)
	managers := []*manager{{role: "reviewer"}, {role: "tester", child: agentRunOf(runInit)}}
	pids := &pidGuard{pids: map[int]bool{runDispatchInit: true, runHeldJJ: true}}
	classes := newPodClassifier(t.TempDir(), managers, pids, guardSelf).classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid  int
		want memoryguard.Class
		what string
	}{
		{runInit, memoryguard.Class{Role: "tester", Protected: true, Session: true}, "the program's role-init"},
		{runAdapter, memoryguard.Class{Role: "tester", Protected: true, Session: true}, "the adapter"},
		{runClaude, memoryguard.Class{Role: "tester", Protected: true}, "Claude Code, the adapter's child"},
		{runToolServer, memoryguard.Class{Role: "tester", Protected: true}, "Claude Code's tool server"},
		{runCommand, memoryguard.Class{Role: "tester"}, "a command that Claude Code started"},
		{runBuild, memoryguard.Class{Role: "tester"}, "the build under that command"},
		{runClaudeUnderCommand, memoryguard.Class{Role: "tester"}, "a second Claude Code that the command started"},
		{runFakeToolServer, memoryguard.Class{Role: "tester"}, "a lookalike of the tool server under the command"},
		{runFakeCommandInit, memoryguard.Class{Role: "tester"}, "a lookalike of a role-init, naming another role, that the launcher did not start"},
		{runOrphan, memoryguard.Class{Role: "tester"}, "an orphan the role-init took over, with the adapter's own command line"},
		{runOrphanChild, memoryguard.Class{Role: "tester"}, "that orphan's Claude Code"},
		{runDispatchInit, memoryguard.Class{Role: "tester", Protected: true}, "the role-init of a command beside the program"},
		{runDispatch, memoryguard.Class{Role: "tester", Protected: true}, "a command beside the program"},
		{runDispatchChild, memoryguard.Class{Role: "tester", Protected: true}, "what that command started"},
		{runHeldJJ, memoryguard.Class{Protected: true}, "a jj of the launcher's own, for no role"},
		{guardSelf, memoryguard.Class{Protected: true}, "the launcher"},
	} {
		if got := classes[tc.pid]; got != tc.want {
			t.Errorf("%s (pid %d): %+v, want %+v", tc.what, tc.pid, got, tc.want)
		}
	}
}

func TestControllerClassifierKnowsTheAgentThatTheLauncherRunsItself(t *testing.T) {
	t.Parallel()
	pod := agentRunTree(t, nil, true)
	m := &manager{role: "controller", child: agentRunOf(runAdapter)}
	pids := &pidGuard{pids: map[int]bool{runDispatch: true, runHeldJJ: true}}
	classes := newControllerClassifier(m, pids, guardSelf).classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid                int
		protected, session bool
		what               string
	}{
		{runAdapter, true, true, "the adapter, the launcher's own child"},
		{runClaude, true, false, "Claude Code, the adapter's child"},
		{runToolServer, true, false, "Claude Code's tool server"},
		{runCommand, false, false, "a command that Claude Code started"},
		{runBuild, false, false, "the build under that command"},
		{runClaudeUnderCommand, false, false, "a second Claude Code that the command started"},
		{runFakeToolServer, false, false, "a lookalike of the tool server under the command"},
		{runOrphan, false, false, "an orphan the launcher took over, with the adapter's own command line"},
		{runOrphanChild, false, false, "that orphan's Claude Code"},
		{runDispatch, true, false, "a command beside the program"},
		{runDispatchChild, true, false, "what that command started"},
		{runHeldJJ, true, false, "a jj of the launcher's own"},
		{guardSelf, true, false, "the launcher"},
	} {
		want := memoryguard.Class{Role: "controller", Protected: tc.protected, Session: tc.session}
		if got := classes[tc.pid]; got != want {
			t.Errorf("%s (pid %d): %+v, want %+v", tc.what, tc.pid, got, want)
		}
	}
}

func TestMemoryGuardEndsTheBuildAndNeverTheAgentThatTheLauncherRunsItself(t *testing.T) {
	t.Parallel()
	sizes := map[int]uint64{runAdapter: 2000 * guardMiB, runClaude: 1900 * guardMiB, runToolServer: 1800 * guardMiB, runDispatch: 1700 * guardMiB, runBuild: 900 * guardMiB}
	for _, tc := range []struct {
		name       string
		controller bool
		role       string
		child      int
		held       int
	}{
		{"the pod of an issue", false, "tester", runInit, runDispatchInit},
		{"the controller's tree", true, "controller", runAdapter, runDispatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := agentRunTree(t, sizes, tc.controller)
			pod.setAnon(guardHigh)
			rig := useGuardPod(t, pod, nil)
			log := &roleLog{stderr: &lockedBuffer{}}
			_, own := log.writers(tc.role)
			m := &manager{role: tc.role, log: log, stderr: own, child: agentRunOf(tc.child)}
			cfg := Config{selfPID: guardSelf}
			if !tc.controller {
				cfg.RolesDir = t.TempDir()
			}
			serveControllerGuardOf(t, cfg, m, &pidGuard{pids: map[int]bool{tc.held: true}})
			rig.started()
			if kills := rig.signal.kills(); !slices.Equal(kills, []int{runBuild}) {
				t.Fatalf("the guard killed %v, want the build %d alone; its log:\n%s", kills, runBuild, rig.log())
			}
		})
	}
}
