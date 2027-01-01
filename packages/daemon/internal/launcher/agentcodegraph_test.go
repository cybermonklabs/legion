package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/memoryguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

const aCodegraphBuild = `#!/bin/sh
mkdir .codegraph
echo '{"subcommand":"init","started":"2026-12-31T00:00:00Z","outcome":"running","codegraph":"1.6.4","cap_bytes":1,"pid":'$$',"run":"'"$LEGION_AGENT_RUN"'"}' > .codegraph/legion-warm.build
for left in codegraph.lock rebuild.pid writer.pid; do echo $$ > .codegraph/$left; done
printf '%s %s' "$LEGION_AGENT_RUN" $$ > .codegraph/legion-warm.lock
echo "$@" "$LEGION_AGENT_RUN" > asked
while :; do echo tick >> ticks; sleep 0.05; done
`

const indexNotBuilt = "the CodeGraph index of "

func standInForTheLauncher(t *testing.T, script string) func() (string, error) {
	t.Helper()
	self := filepath.Join(testtmp.Dir(t, "legion"), "legion")
	if err := execfile.Write(self, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() (string, error) { return self, nil }
}

func buildAsked(t *testing.T, dir string) string {
	t.Helper()
	var asked []byte
	testwait.Eventually(t, "the build of the CodeGraph index to be asked for", func() (whole bool) {
		asked, _ = os.ReadFile(filepath.Join(dir, "asked"))
		return strings.HasSuffix(string(asked), "\n")
	})
	return strings.TrimSpace(string(asked))
}

func TestTheCodeGraphIndexIsBuiltBesideTheAgentAndEndsWithIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		role string
		live func(*testing.T, Config) *agentLive
	}{
		"in the namespaces of the role": {"a", newNamespacedAgentLiveOf},
		"without namespaces":            {"tester", newAgentLiveOf},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const generation = 7
			// The launcher takes the stopped build back slowly, so a stop that answers before that ends shows.
			slowly := func(dir, run string) error {
				time.Sleep(300 * time.Millisecond)
				return workspace.ForgetStoppedCodegraphBuild(dir, run)
			}
			a := tc.live(t, Config{launcherExecutable: standInForTheLauncher(t, aCodegraphBuild), forgetCodegraphBuild: slowly})
			order := a.order(tc.role, generation)
			order.Env = append(order.Env, shimwire.WarmCodegraphEnv+"=1")
			if result := a.conn.start(order); !result.OK {
				t.Fatalf("the start of the agent run: %q; the launcher's log:\n%s", result.Error, a.log.String())
			}
			conversation := a.conversation(t)
			if asked, want := buildAsked(t, a.work), "worker-shim host warm-codegraph-pod-run "+a.work+" "+runName(tc.role, generation); asked != want {
				t.Errorf("the launcher asked for the index with %q, want %q", asked, want)
			}
			if answer, ok := a.prompt(t, generation, conversation, "say what you are").(launcherwire.TurnStarted); !ok {
				t.Fatalf("while the index is built, the agent's socket answered %#v, want a started turn", answer)
			}
			if ended := a.turnEnd(t); ended.End.Reason != "completed" {
				t.Errorf("a turn while the index is built ended as %q, want completed", ended.End.Reason)
			}
			before := time.Now()
			a.conn.stop(generation)
			if took := time.Since(before); took > writersStopWithin {
				t.Errorf("the stop of the agent took %s beside a build of the index", took)
			}
			ticks := func() int64 {
				info, err := os.Stat(filepath.Join(a.work, "ticks"))
				if err != nil {
					t.Fatal(err)
				}
				return info.Size()
			}
			if left, err := os.ReadDir(filepath.Join(a.work, ".codegraph")); err != nil || len(left) != 0 {
				t.Errorf("when the stop was answered, the build that it ended had left %v (%v), so the next start would wait for a dead build and count it as a failed one", left, err)
			}
			first := ticks()
			time.Sleep(500 * time.Millisecond)
			if again := ticks(); again != first {
				t.Errorf("the build of the index wrote %d bytes after the stop was answered", again-first)
			}
			if said := a.log.String(); strings.Contains(said, indexNotBuilt) {
				t.Errorf("a stop is told as a failed build of the index:\n%s", said)
			}
		})
	}
}

// TestAStopTakesBackABuildThatEndedBeforeTheStopWasSeen has both there before the launcher looks at either: the build,
// which a signal ended, and the stop. The end of the whole agent can end the build in that order.
func TestAStopTakesBackABuildThatEndedBeforeTheStopWasSeen(t *testing.T) {
	t.Parallel()
	const run = "this/a/7"
	m, work := agentManager(t), t.TempDir()
	m.cfg.RolesDir, m.child = t.TempDir(), &child{generation: 7}
	m.cfg.launcherExecutable = standInForTheLauncher(t, strings.Replace(aCodegraphBuild, "while :; do", "while [ ! -e end ]; do", 1)+"kill -KILL $$\n")
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	over := make(chan struct{})
	go func() {
		defer close(over)
		(&agentHost{m: m, generation: 7}).warmCodegraph(ctx, append(os.Environ(), shimwire.AgentRunEnv+"="+run), work)
	}()
	buildAsked(t, work)
	// The launcher removes the home of the build's command after it saw the end of the build, and then waits for m.mu.
	homes := filepath.Join(m.cfg.RolesDir, RoleHomesDir, m.role, roleCommandsDir)
	m.mu.Lock()
	ended := os.WriteFile(filepath.Join(work, "end"), nil, 0o600)
	testwait.Eventually(t, "the launcher to see the end of the build", func() bool {
		left, err := os.ReadDir(homes)
		return ended != nil || err == nil && len(left) == 0
	})
	stop()
	m.mu.Unlock()
	testwait.Receive(t, "the launcher to be done with the build", over)
	if ended != nil {
		t.Fatal(ended)
	}
	if left, err := os.ReadDir(filepath.Join(work, ".codegraph")); err != nil || len(left) != 0 {
		t.Errorf("the stop left %v (%v) of a build that ended first, so the next start would wait for it and count it as a failed one", left, err)
	}
}

func TestABuildThatTheStopCouldNotEndIsNotTakenBack(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	m.cfg.launcherExecutable = func() (string, error) {
		stop()
		return "", fmt.Errorf("%w: a build", errCommandLeft)
	}
	m.cfg.forgetCodegraphBuild = func(string, string) error {
		t.Error("the launcher removed the lease and the locks of a build that still runs")
		return nil
	}
	(&agentHost{m: m, generation: 7}).warmCodegraph(ctx, nil, t.TempDir())
	if ctx.Err() == nil {
		t.Fatal("the build was not asked for, so this test shows nothing")
	}
}

func TestOnlyAStartThatAsksForTheCodeGraphIndexBuildsIt(t *testing.T) {
	t.Parallel()
	a := newAgentLiveOf(t, Config{launcherExecutable: standInForTheLauncher(t, aCodegraphBuild)})
	a.turnOf(t, "tester", 7, "say what you are")
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(a.work, "asked")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a start without %s asked for the index (%v)", shimwire.WarmCodegraphEnv, err)
	}
	a.conn.stop(7)
}

func TestABuildOfTheCodeGraphIndexThatFailsCostsTheIndexAlone(t *testing.T) {
	t.Parallel()
	a := newAgentLiveOf(t, Config{launcherExecutable: standInForTheLauncher(t, "#!/bin/sh\necho \"$@\" > asked\nexit 3\n")})
	order := a.order("tester", 7)
	order.Env = append(order.Env, shimwire.WarmCodegraphEnv+"=1")
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start of the agent run: %q; the launcher's log:\n%s", result.Error, a.log.String())
	}
	conversation := a.conversation(t)
	buildAsked(t, a.work)
	testwait.Eventually(t, "the launcher's line on the index that is not built", func() bool { return strings.Contains(a.log.String(), indexNotBuilt) })
	if answer, ok := a.prompt(t, 7, conversation, "say what you are").(launcherwire.TurnStarted); !ok {
		t.Fatalf("after a failed build of the index, the agent's socket answered %#v, want a started turn", answer)
	}
	if ended := a.turnEnd(t); ended.End.Reason != "completed" {
		t.Errorf("a turn after a failed build of the index ended as %q, want completed", ended.End.Reason)
	}
	if said := a.log.String(); strings.Count(said, indexNotBuilt) != 1 {
		t.Errorf("the launcher said %d times that the index is not built, want once:\n%s", strings.Count(said, indexNotBuilt), said)
	}
	a.conn.stop(7)
}

func runName(role string, generation uint64) string {
	return fmt.Sprintf("%s/%s/%d", launcherLife, role, generation)
}

func TestTheCodeGraphIndexWaitsForTheConversationAndNothingWaitsForIt(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	m.cfg.launcherExecutable = standInForTheLauncher(t, aCodegraphBuild)
	asked := filepath.Join(command.Agent.Directory, "asked")
	opened := make(chan time.Duration, 1)
	m.cfg.runAgent = func(ctx context.Context, settings agentrun.Settings, _ agentrun.Program, host agentrun.Host, daemon agentrun.Daemon, _ agentrun.Dispatch) error {
		if run, want := shimwire.EnvValue(settings.Environment, shimwire.AgentRunEnv), runName(m.role, command.Generation); run != want {
			t.Errorf("the agent has the run %q in its environment, want %q: the builds of its working copies name it", run, want)
		}
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 60"}})
		if err != nil {
			return err
		}
		defer func() {
			end, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			_, _ = process.End(end), process.Close()
		}()
		time.Sleep(300 * time.Millisecond)
		if _, err := os.Stat(asked); err == nil {
			t.Error("the build of the index began before the conversation was open")
		}
		before := time.Now()
		daemon.Opened(nil)
		opened <- time.Since(before)
		<-ctx.Done()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.startAgentRun(ctx, command, append(env, shimwire.WarmCodegraphEnv+"=1"), dir, active, startMark{stopped: make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	if took := testwait.Receive(t, "the runner's word that the conversation is open", opened); took > time.Second {
		t.Errorf("the runner waited %s for the build of the index", took)
	}
	buildAsked(t, command.Agent.Directory)
	cancel()
	<-active.runEnded
}

func TestTheMemoryGuardMayEndTheBuildOfALauncherCommandAndNotTheCommand(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	const node, namespace = "/opt/codegraph/node", "pid:[4026532500]"
	const agentInit, commandInit, command, build, git = 760, 761, 762, 763, 764
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: agentInit, ppid: guardSelf, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: commandInit, ppid: guardSelf, exe: exe, args: []string{"legion", "launcher", "role-init", "--" + OwnHomeFlag, "--role", "tester"}, ns: namespace},
		guardProcess{pid: command, ppid: commandInit, exe: exe, args: []string{exe, shimArgument, "host", shimwire.OpWarmCodegraphPodRun, "/legion/workspaces/legion-209"}, ns: namespace},
		guardProcess{pid: build, ppid: command, exe: node, args: []string{node, "/opt/codegraph/lib/dist/bin/codegraph.js", "init"}, ns: namespace, anon: 900 * guardMiB},
		guardProcess{pid: git, ppid: build, exe: "/usr/bin/git", args: []string{"git", "ls-files"}, ns: namespace},
	)
	managers := []*manager{{role: "tester", child: agentRunOf(agentInit)}}
	pids := &pidGuard{pids: map[int]bool{commandInit: true}}
	classes := newPodClassifier(t.TempDir(), managers, pids, guardSelf).classify(scanTable(t, pod))
	want := map[int]memoryguard.Class{
		commandInit: {Role: "tester", Protected: true},
		command:     {Role: "tester", Protected: true},
		build:       {Role: "tester", WarmUp: build},
		git:         {Role: "tester", WarmUp: build},
	}
	for _, pid := range slices.Sorted(func(yield func(int) bool) {
		for pid := range want {
			if !yield(pid) {
				return
			}
		}
	}) {
		if classes[pid] != want[pid] {
			t.Errorf("process %d is %+v, want %+v", pid, classes[pid], want[pid])
		}
	}
}
