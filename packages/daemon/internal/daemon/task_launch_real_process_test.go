package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const realTaskShim = `#!/bin/sh
dir=
while [ "$#" -gt 0 ]; do
  case $1 in
    --dir) dir=$2; shift 2 ;;
    --) shift; break ;;
    *) shift ;;
  esac
done
cd "$dir" || exit 1
exec "$@"
`

const realTaskAgent = `#!/bin/sh
prompt=
while [ "$#" -gt 0 ]; do
  case $1 in
    --append-system-prompt) prompt=$2; shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p taken
echo "$$" >taken/pid
cp "$prompt" taken/prompt.tmp && mv taken/prompt.tmp taken/prompt
sleep 3600
`

const realTaskRolePrompt = "You are the stand-in tester of a launch that a crash interrupted."

type realTaskPanes struct {
	opts       tmux.Options
	tmuxPath   string
	environ    []string
	socket     string
	stateDir   string
	rolePrompt string
}

func newRealTaskPanes(t *testing.T, project string) *realTaskPanes {
	t.Helper()
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatalf("the test opens its panes on a tmux server of its own: %v", err)
	}
	dir := t.TempDir()
	p := &realTaskPanes{tmuxPath: tmuxPath, socket: "legion-" + project, stateDir: filepath.Join(dir, "state"),
		rolePrompt: filepath.Join(dir, "tester.md")}
	home, standIns := filepath.Join(dir, "home"), filepath.Join(dir, "stand-ins")
	for _, made := range []string{p.stateDir, home, standIns} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	shim, agent := filepath.Join(standIns, "legion"), filepath.Join(standIns, "omp")
	for path, text := range map[string]string{shim: realTaskShim, agent: realTaskAgent} {
		if err := execfile.Write(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(p.rolePrompt, []byte(realTaskRolePrompt+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmuxDir := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), p.socket))
	p.environ = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMUX_TMPDIR=" + tmuxDir, "TERM=xterm-256color"}
	t.Cleanup(func() { _, _ = p.tmux("kill-server") })
	cfg := config.Config{StateDir: p.stateDir, DaemonURL: "http://127.0.0.1:9", EnvoyURL: "http://127.0.0.1:9",
		WorkerStopTimeout: 5 * time.Second, ProbeInterval: time.Minute}
	launchers := map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, agent)}
	p.opts = tmuxOptions(cfg, project, launchers, "", "", tmuxReads{environ: p.environ, tmuxPath: tmuxPath}, quietLogger(), shim)
	p.opts.StreamAddress = "unix://" + filepath.Join(dir, "no-stream.sock")
	p.opts.Conns = fake.NewConns()
	return p
}

// runtime builds the tmux runtime as a boot builds it: one built after another stands for a daemon
// that crashed and booted again, since it keeps nothing of the first in memory.
func (p *realTaskPanes) runtime(t *testing.T) *tmux.Runtime {
	t.Helper()
	rt, err := tmux.New(p.opts)
	if err != nil {
		t.Fatalf("build the tmux runtime as boot builds it: %v", err)
	}
	return rt
}

func (p *realTaskPanes) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{p.rolePrompt}}}, nil
}

func (p *realTaskPanes) tmux(args ...string) (string, error) {
	cmd := exec.Command(p.tmuxPath, append([]string{"-L", p.socket}, args...)...)
	cmd.Env = p.environ
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (p *realTaskPanes) panes(t *testing.T) []string {
	t.Helper()
	out, err := p.tmux("list-panes", "-a", "-F", "#{pane_pid} #{pane_dead}")
	if err != nil {
		t.Fatalf("list the panes of the test's tmux server: %v: %s", err, out)
	}
	return strings.Split(strings.TrimSpace(out), "\n")
}

func (p *realTaskPanes) taken(issue string) string {
	workspace, err := tmux.WorkspaceDir(p.stateDir, ghrepo.Repository{}, issue)
	if err != nil {
		return ""
	}
	return filepath.Join(workspace, "taken")
}

// workTaken answers why the locator names no live process that took the work of its issue's launch,
// or "" when it does: the process at the locator's pid started at the locator's ticks, is the
// agent that wrote its own pid, and read the system prompt this launch wrote for it.
func (p *realTaskPanes) workTaken(issue string, loc *runtime.Locator) string {
	if loc == nil {
		return "no locator"
	}
	pidText, ticksText, _ := strings.Cut(loc.Incarnation, ":")
	stat, err := os.ReadFile("/proc/" + pidText + "/stat")
	if err != nil {
		return fmt.Sprintf("the incarnation %s names no process: %v", loc.Incarnation, err)
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[19] != ticksText {
		return fmt.Sprintf("the incarnation %s names a process that reads %q", loc.Incarnation, fields)
	}
	agent, err := os.ReadFile(filepath.Join(p.taken(issue), "pid"))
	if err != nil || strings.TrimSpace(string(agent)) != pidText {
		return fmt.Sprintf("the incarnation %s is no agent that took its work: the agent of %s wrote the pid %q (%v)", loc.Incarnation, issue, agent, err)
	}
	prompt, err := os.ReadFile(filepath.Join(p.taken(issue), "prompt"))
	if err != nil || !strings.Contains(string(prompt), realTaskRolePrompt) {
		return fmt.Sprintf("the agent %s did not read the system prompt of its launch: %q (%v)", pidText, prompt, err)
	}
	return ""
}

func (r *issueRig) intendTaskLaunch(ctx context.Context, t *testing.T, st *store.Store, issue, attempt string) supervise.Claim {
	t.Helper()
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Recover a launch a crash interrupted', 'testing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
		t.Fatal(err)
	}
	_, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(r.project, issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	const task = "test-build"
	take, err := st.ReserveTaskTake(ctx, issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue,
		Role: claim.RoleTester, State: supervise.StateLaunching, Generation: 1, BootTokenHash: supervise.HashBootToken("boot-" + issue)}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestABootAdoptsTheRealProcessACrashedLaunchStartedAndRecordsNoneForOneItDidNotStart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newIssueRig(t)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	r.sup.store, r.sup.deps.Store = st, st
	panes := newRealTaskPanes(t, r.project)
	started := r.intendTaskLaunch(ctx, t, st, "LEGION-209", "209db86a-35ed-4f17-a283-25dc38cccd76")
	unstarted := r.intendTaskLaunch(ctx, t, st, "LEGION-210", "210db86a-35ed-4f17-a283-25dc38cccd76")

	original, err := panes.runtime(t).Spawn(ctx, runtime.SpawnSpec{Claim: started.Token, Project: r.project, Tree: started.Issue,
		Issue: started.Issue, Role: started.Role, Generation: started.Generation, BootToken: "boot-" + started.Issue,
		Prompt: runtime.PromptParts{RolePromptPaths: []string{panes.rolePrompt}}})
	if err != nil {
		t.Fatalf("the start call of %s: %v", started.Issue, err)
	}
	testwait.Until(t, "the started agent to take its work (the last read is why it has not)", func() (string, bool) {
		why := panes.workTaken(started.Issue, &original)
		return why, why == ""
	})

	restarted := panes.runtime(t)
	r.sup.deps.Runtime, r.sup.deps.Specs = restarted, panes
	unfinished, err := r.sup.restore(ctx, []supervise.Claim{started, unstarted})
	if err != nil || len(unfinished) != 2 {
		t.Fatalf("restore the two interrupted launches: %v, %v", unfinished, err)
	}
	s := &supervision{log: quietLogger(), supervisor: r.sup, runtime: restarted}
	if held := s.launchUnfinished(ctx, waitingLaunches(unfinished)); len(held) != 0 {
		t.Fatalf("the exact tmux search left starts held: %v", held)
	}

	var pending store.SavedTaskLaunch
	for _, c := range []supervise.Claim{started, unstarted} {
		read, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found {
			t.Fatalf("read the claim of %s: found %v, %v", c.Issue, found, err)
		}
		launches, err := st.TaskClaimLaunches(ctx, c.Token)
		if err != nil || len(launches) != 1 {
			t.Fatalf("read the launch of %s: %+v, %v", c.Issue, launches, err)
		}
		launch := launches[0]
		for what, receipt := range map[string]*runtime.Locator{"claim": read.Locator, "launch": launch.ProcessLocator} {
			if why := panes.workTaken(c.Issue, receipt); receipt != nil && why != "" {
				t.Errorf("the %s of %s records the process %s, which is no live process that took its work: %s", what, c.Issue, receipt.Incarnation, why)
			}
		}
		switch c.Token {
		case started.Token:
			if read.Locator == nil || launch.ProcessLocator == nil || read.Locator.Incarnation != original.Incarnation ||
				launch.ProcessLocator.Incarnation != original.Incarnation || read.Generation != c.Generation || launch.ProcessGeneration != c.Generation {
				t.Errorf("the boot recorded the claim's process %+v at generation %d and the launch's %+v at generation %d for %s, want the process the start call opened, %s, at generation %d",
					read.Locator, read.Generation, launch.ProcessLocator, launch.ProcessGeneration, c.Issue, original.Incarnation, c.Generation)
			}
		case unstarted.Token:
			pending = launch
			if read.Locator != nil || launch.ProcessLocator != nil || launch.ProcessGeneration != 0 || read.State != supervise.StateQueued {
				t.Errorf("the boot left %s, whose start call never ran, in the state %s with the claim's process %+v and the launch's %+v at generation %d, want it queued with no process and its launch unbound",
					c.Issue, read.State, read.Locator, launch.ProcessLocator, launch.ProcessGeneration)
			}
			if _, err := os.Stat(panes.taken(c.Issue)); err == nil {
				t.Errorf("an agent took the work of %s, whose start call never ran", c.Issue)
			}
		}
	}
	pid, _, _ := strings.Cut(original.Incarnation, ":")
	if live := panes.panes(t); len(live) != 1 || live[0] != pid+" 0" {
		t.Errorf("the tmux server holds the panes %q (pid, dead) once the boot settled both launches, want only the live pane %s the start call opened", live, pid)
	}
	m, ok := r.sup.Machine(unstarted.Token)
	if !ok {
		t.Fatal("the supervisor lost the interrupted claim")
	}
	bind := func(ctx context.Context, generation uint64, _ string) error {
		return st.BindTaskProcess(ctx, pending, generation)
	}
	for range 2 {
		if err := m.StartTaskProcess(ctx, pending.BindingID, false, supervise.EndsWithIssue, bind); err != nil {
			t.Fatalf("start the interrupted task: %v", err)
		}
	}
	retried, err := st.ReadTaskLaunch(ctx, pending.TaskLaunch, pending.TeamRun)
	if err != nil || retried.BindingID != pending.BindingID || retried.ProcessGeneration != unstarted.Generation+1 || retried.ProcessLocator == nil {
		t.Fatalf("the retry recorded launch %+v, error %v, want the original binding in one successor generation", retried, err)
	}
	testwait.Until(t, "the retried pane to take its work", func() (string, bool) {
		why := panes.workTaken(unstarted.Issue, retried.ProcessLocator)
		return why, why == ""
	})
	if live := panes.panes(t); len(live) != 2 {
		t.Fatalf("the two retries left the panes %q, want the adopted pane and one new pane", live)
	}
}

type realTaskFinderMiss struct {
	*tmux.Runtime
	calls []uint64
}

func (r *realTaskFinderMiss) FindTaskProcess(_ context.Context, _ claim.Token, generation uint64) (runtime.Locator, bool, error) {
	r.calls = append(r.calls, generation)
	return runtime.Locator{}, false, nil
}

func (*realTaskFinderMiss) TaskProcessMissProvesAbsence() bool { return false }

func TestTaskBootRecoveryPreservesAnIssuedGenerationWhenTheFinderMisses(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"LocatedOriginal", "NeverIssuedReservation", "FinderMissWithLiveOriginal"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			r := newIssueRig(t)
			st := openOutboxStore(t, isolatedOutboxPool(t))
			r.sup.store, r.sup.deps.Store = st, st
			panes := newRealTaskPanes(t, r.project)
			const issue, attempt = "LEGION-209", "209db86a-35ed-4f17-a283-25dc38cccd76"
			saved := r.intendTaskLaunch(ctx, t, st, issue, attempt)
			launches, err := st.TaskClaimLaunches(ctx, saved.Token)
			if err != nil || len(launches) != 1 {
				t.Fatalf("read the reserved launch: %+v, %v", launches, err)
			}
			before := launches[0]
			neverIssued := name == "NeverIssuedReservation"
			var original runtime.Locator
			if !neverIssued {
				original, err = panes.runtime(t).Spawn(ctx, runtime.SpawnSpec{
					Claim: saved.Token, Project: r.project, Tree: issue, Issue: issue, Role: saved.Role,
					Generation: saved.Generation, BootToken: "boot-" + issue,
					Prompt: runtime.PromptParts{RolePromptPaths: []string{panes.rolePrompt}},
				})
				if err != nil {
					t.Fatalf("issue the original start: %v", err)
				}
				testwait.Until(t, "the original process to take its task", func() (string, bool) {
					why := panes.workTaken(issue, &original)
					return why, why == ""
				})
			}
			restarted := panes.runtime(t)
			var rt runtime.Runtime = restarted
			var miss *realTaskFinderMiss
			if name == "FinderMissWithLiveOriginal" {
				miss = &realTaskFinderMiss{Runtime: restarted}
				rt = miss
			}
			r.sup.deps.Runtime, r.sup.deps.Specs = rt, panes
			unfinished, err := r.sup.restore(ctx, []supervise.Claim{saved})
			if err != nil || len(unfinished) != 1 {
				t.Fatalf("restore the interrupted launch: %v, %v", unfinished, err)
			}
			s := &supervision{log: quietLogger(), supervisor: r.sup, runtime: rt}
			held := s.launchUnfinished(ctx, waitingLaunches(unfinished))
			got, found, err := st.ReadClaim(ctx, saved.Token)
			if err != nil || !found {
				t.Fatalf("read the recovered claim: %+v, found=%t, %v", got, found, err)
			}
			after, err := st.ReadTaskLaunch(ctx, before.TaskLaunch, before.TeamRun)
			if err != nil || after.BindingID != before.BindingID || after.Claim != before.Claim || after.TaskLaunchProof != before.TaskLaunchProof {
				t.Fatalf("the boot changed launch custody: before=%+v after=%+v error=%v", before, after, err)
			}
			switch {
			case neverIssued:
				if len(held) != 0 || got.State != supervise.StateQueued || got.Locator != nil ||
					after.ProcessLocator != nil || after.ProcessGeneration != 0 {
					t.Fatalf("a never-issued reservation must return to the queue: held=%v claim=%+v launch=%+v", held, got, after)
				}
				if _, err := os.Stat(panes.taken(issue)); !os.IsNotExist(err) {
					t.Fatalf("the never-issued task's process marker should be absent: %v", err)
				}
				out, err := panes.tmux("list-panes", "-a", "-F", "#{pane_pid}")
				missingSocket := strings.HasPrefix(out, "error connecting to ") && strings.HasSuffix(strings.TrimSpace(out), "(No such file or directory)")
				if err == nil || !strings.HasPrefix(out, "no server running") && !missingSocket {
					t.Fatalf("the never-issued reservation left a tmux server or an unreadable pane count: output=%q error=%v", out, err)
				}
				t.Logf("%s binding=%s claim-generation=%d->%d bound-generation=%d->%d pid=0 start-ticks=0 physical-panes=0",
					name, before.BindingID, saved.Generation, got.Generation, before.ProcessGeneration, after.ProcessGeneration)
				return
			case miss != nil:
				if len(miss.calls) != 1 || miss.calls[0] != saved.Generation {
					t.Fatalf("the miss was not delivered for the issued generation: %v", miss.calls)
				}
				if len(held) != 1 || got.State != supervise.StateLaunching || got.Locator != nil ||
					after.ProcessLocator != nil || after.ProcessGeneration != saved.Generation {
					t.Errorf("the finder miss must hold the unaccounted generation: held=%v claim=%+v launch=%+v", held, got, after)
				}
				m, ok := r.sup.Machine(saved.Token)
				if !ok {
					t.Fatal("the recovered claim has no state machine")
				}
				if err := m.StartTaskProcess(ctx, before.BindingID, false, supervise.EndsWithIssue,
					func(ctx context.Context, generation uint64, _ string) error {
						return st.BindTaskProcess(ctx, before, generation)
					}); err == nil || !strings.Contains(err.Error(), "the task claim is launching") {
					t.Errorf("reoffer must refuse while the original is unaccounted for: %v", err)
				}
				still, err := st.ReadTaskLaunch(ctx, before.TaskLaunch, before.TeamRun)
				if err != nil || still.ProcessGeneration != saved.Generation || still.ProcessLocator != nil {
					t.Errorf("the reoffer changed the unresolved generation: %+v, %v", still, err)
				}
			default:
				if len(held) != 0 || got.Locator == nil || after.ProcessLocator == nil ||
					got.Locator.Incarnation != original.Incarnation || after.ProcessLocator.Incarnation != original.Incarnation ||
					after.ProcessGeneration != saved.Generation {
					t.Errorf("the boot did not adopt the original process %s: held=%v claim=%+v launch=%+v", original.Incarnation, held, got, after)
				}
			}
			if got.Generation != saved.Generation {
				t.Errorf("the boot changed the issued generation from %d to %d", saved.Generation, got.Generation)
			}
			if why := panes.workTaken(issue, &original); why != "" {
				t.Errorf("independent process and start-time read after boot: %s", why)
			}
			pid, ticks, _ := strings.Cut(original.Incarnation, ":")
			live := panes.panes(t)
			if len(live) != 1 || live[0] != pid+" 0" {
				t.Fatalf("boot or retry changed the physical launches: panes=%q, want only original PID %s", live, pid)
			}
			t.Logf("%s binding=%s claim-generation=%d->%d bound-generation=%d->%d pid=%s start-ticks=%s physical-panes=%d",
				name, before.BindingID, saved.Generation, got.Generation, before.ProcessGeneration, after.ProcessGeneration, pid, ticks, len(live))
		})
	}
}
