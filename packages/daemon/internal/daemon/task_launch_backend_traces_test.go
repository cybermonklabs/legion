package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	tracedUnsavedEdit    = "unsaved shared edit\n"
	tracedCommittedBase  = "base\n"
	tracedFirstAttempt   = "00000000-0000-4000-8000-000000000001"
	tracedTaskStartBound = time.Minute
)

// TestTmuxAndSandboxStartOneTaskAtOneRevisionOnDistinctRoutes starts the same task at the same commit
// once under the tmux runtime and once under the Sandbox runtime, each beside a worker that is already
// running in the issue's shared copy, which holds an unsaved edit. The Sandbox launcher stand-in opens
// the task's copy with the pod's own provisioning code. One recorder keeps what each start left
// behind: the runtime on the daemon's record, the pane or the pod, the start, the process's parent,
// the copy and commit the process reports, the shared copy after the start, and whether the worker
// that was there first still runs. It wants one record from each runtime, each made the way that
// runtime starts a task, the two apart, both at the task's commit, and both shared copies and first
// workers left as they were.
func TestTmuxAndSandboxStartOneTaskAtOneRevisionOnDistinctRoutes(t *testing.T) {
	t.Parallel()
	const repo, task = "acme/widgets", "build"
	layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(custodyTestIssue), strings.ToLower(custodyTestIssue))
	final := layout.Push(layout.Commit("main", map[string]string{"a.txt": "final\n"}, "the task's commit"), "final")
	layout.Do(layout.Clone, "git", "fetch", "--quiet", "origin")
	podVolume, podShared := podSharedCopy(t, layout)
	sharedHead := layout.Do(layout.Issue, "git", "rev-parse", "HEAD")
	if podHead := layout.Do(podShared, "git", "rev-parse", "HEAD"); final == sharedHead || podHead != sharedHead {
		t.Fatalf("fixture needs one shared head %s in both shared copies (the pod's is at %s), apart from the task's commit %s", sharedHead, podHead, final)
	}
	for _, shared := range []string{layout.Issue, podShared} {
		if err := os.WriteFile(filepath.Join(shared, "base.txt"), []byte(tracedUnsavedEdit), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	worktree := "worktree"
	definition := dispatch.WorkflowTask{ID: task, Agent: string(claim.RoleImplementer), Role: string(claim.RoleImplementer),
		Repository: repo, Workspace: &worktree}
	placement := report.Placement{Workspace: worktree, PlaceKey: custodyTestIssue + "/" + task, Repository: repo, Revision: final}
	name := workspace.NativeTaskWorktree(custodyTestIssue, placement.PlaceKey)
	hostDir, err := workspace.TaskDir(layout.Issue, name)
	if err != nil {
		t.Fatal(err)
	}
	podDir, err := workspace.TaskDir(podShared, name)
	if err != nil {
		t.Fatal(err)
	}
	traces := &backendTraces{}

	traceTmuxTask(t, layout, definition, placement, traces)
	keptPod := traceSandboxTask(t, layout, podVolume, podShared, definition, placement, traces)

	tmuxTraces, podTraces := traces.of(runtime.RuntimeTmux), traces.of(runtime.RuntimeSandbox)
	t.Logf("tmux records %+v", tmuxTraces)
	t.Logf("Sandbox records %+v", podTraces)
	if len(tmuxTraces) != 1 || len(podTraces) != 1 {
		t.Fatalf("a runtime left no start of task %s: %d tmux and %d Sandbox records, want one of each", task, len(tmuxTraces), len(podTraces))
	}
	onTmux, inPod := tmuxTraces[0], podTraces[0]
	if onTmux.runtime != runtime.RuntimeTmux || !strings.HasPrefix(onTmux.place, "%") || !strings.HasPrefix(onTmux.parent, "tmux") ||
		onTmux.directory != hostDir || onTmux.recorded != "" {
		t.Errorf("the tmux start is not the tmux way: runtime %q, pane %q, parent %q, directory %q, pod worktree on record %q; "+
			"want a tmux pane's process in the daemon's own task copy %s and no pod worktree on record", onTmux.runtime, onTmux.place, onTmux.parent,
			onTmux.directory, onTmux.recorded, hostDir)
	}
	if inPod.runtime != runtime.RuntimeSandbox || inPod.place != keptPod || inPod.ordered != name+" at "+final || inPod.recorded != name ||
		inPod.directory != podDir {
		t.Errorf("the Sandbox start is not the Sandbox way: runtime %q, pod %q, order %q, pod worktree on record %q, directory %q; "+
			"want the Start order in the sibling's pod %s to name %s at %s and the pod's code to open %s", inPod.runtime, inPod.place,
			inPod.ordered, inPod.recorded, inPod.directory, keptPod, name, final, podDir)
	}
	if onTmux.runtime == inPod.runtime || onTmux.place == inPod.place || onTmux.start == inPod.start || onTmux.parent == inPod.parent ||
		onTmux.directory == inPod.directory {
		t.Errorf("the tmux and Sandbox records do not differ: tmux %+v, Sandbox %+v", onTmux, inPod)
	}
	if onTmux.revision != final || inPod.revision != final || filepath.Base(onTmux.directory) != filepath.Base(inPod.directory) {
		t.Errorf("the tmux process runs in %s at %q and the Sandbox process in %s at %q, want one task copy at commit %s",
			filepath.Base(onTmux.directory), onTmux.revision, filepath.Base(inPod.directory), inPod.revision, final)
	}
	wantShared := fmt.Sprintf("%q at %s", tracedUnsavedEdit, sharedHead)
	for _, trace := range []backendTrace{onTmux, inPod} {
		if trace.shared != wantShared || trace.copied != tracedCommittedBase || !trace.firstAlive {
			t.Errorf("the %s start disturbed the issue's shared copy or its first worker: shared copy %s, task copy's base.txt %q, "+
				"first worker %s still running %t; want %s, %q and the first worker still running", trace.runtime, trace.shared, trace.copied,
				trace.first, trace.firstAlive, wantShared, tracedCommittedBase)
		}
	}
}

type backendTrace struct {
	runtime    string
	place      string
	start      string
	parent     string
	ordered    string
	recorded   string
	directory  string
	revision   string
	shared     string
	copied     string
	first      string
	firstAlive bool
}

type backendTraces struct {
	mu     sync.Mutex
	traces map[string][]backendTrace
}

func (b *backendTraces) record(backend string, trace backendTrace) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.traces == nil {
		b.traces = make(map[string][]backendTrace)
	}
	b.traces[backend] = append(b.traces[backend], trace)
}

func (b *backendTraces) of(backend string) []backendTrace {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]backendTrace(nil), b.traces[backend]...)
}

func (trace *backendTrace) traceShared(t *testing.T, layout *fixturegit.IssueLayout, shared string) {
	t.Helper()
	edit, err := os.ReadFile(filepath.Join(shared, "base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	trace.shared = fmt.Sprintf("%q at %s", edit, layout.Do(shared, "git", "rev-parse", "HEAD"))
	copied, err := os.ReadFile(filepath.Join(trace.directory, "base.txt"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	trace.copied = string(copied)
}

func launchTracedTask(t *testing.T, w *workflowRuntime, st *store.Store, client *nativeTaskPlacementClient, attemptID string,
	definition dispatch.WorkflowTask, placement report.Placement,
) (store.SavedTaskLaunch, error) {
	t.Helper()
	ctx := t.Context()
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, definition.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attemptID); err != nil {
		t.Fatal(err)
	}
	client.placements[attemptID] = placement
	attempt := dispatch.WorkflowAttempt{ID: attemptID, TaskKey: definition.ID, TeamRun: take.TeamRun, Current: true, Definition: definition}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
	slot := dispatch.WorkflowTaskSlot{Key: definition.ID, TeamRun: take.TeamRun, Attempt: attemptID, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		return store.SavedTaskLaunch{}, err
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, definition.ID, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	if !found || launch.ProcessLocator == nil {
		return store.SavedTaskLaunch{}, fmt.Errorf("task %s has no launch with a process (found %t, %+v, mismatch %q)", definition.ID, found, launch, client.mismatch)
	}
	return launch, nil
}

func traceTmuxTask(t *testing.T, layout *fixturegit.IssueLayout, definition dispatch.WorkflowTask, placement report.Placement, traces *backendTraces) {
	t.Helper()
	ctx := t.Context()
	const writer = "shared-writer"
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	processes := nativeTaskPlacementTmux(t, st, r, layout, writer)
	stateDir := filepath.Join(layout.Root, "state")
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime = st, st, processes
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", hostWorkspaces: true, prompts: composer,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse(placement.Repository), DefaultBranch: "main"}, nil
		}}
	client := &nativeTaskPlacementClient{placements: make(map[string]report.Placement)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	first, err := launchTracedTask(t, w, st, client, tracedFirstAttempt,
		dispatch.WorkflowTask{ID: writer, Agent: writer, Role: string(claim.RoleImplementer), Repository: placement.Repository},
		report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: placement.Repository})
	if err != nil {
		t.Fatalf("start the first worker in the shared copy: %v", err)
	}
	progress := filepath.Join(layout.Issue, "writer-progress")
	written := func() int64 {
		info, err := os.Stat(progress)
		if err != nil {
			return 0
		}
		return info.Size()
	}
	testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "the first worker to write in the shared copy", func() bool { return written() > 0 })

	launch, err := launchTracedTask(t, w, st, client, custodyTestAttempt, definition, placement)
	if err != nil {
		t.Logf("the tmux start of task %s left no process: %v", definition.ID, err)
		return
	}
	loc := *launch.ProcessLocator
	var receipt []string
	if !testwait.Holds(tracedTaskStartBound, testwait.Poll, func() bool {
		raw, err := os.ReadFile(filepath.Join(layout.Root, string(launch.Claim)+".started"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		receipt = strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		return len(receipt) == 4 && strings.HasSuffix(string(raw), "\n")
	}) {
		t.Logf("the tmux start of task %s at %+v wrote no receipt", definition.ID, loc)
		return
	}
	trace := backendTrace{runtime: loc.Runtime, start: loc.Incarnation, recorded: launch.SandboxWorktree, revision: receipt[1]}
	if loc.Tmux != nil {
		pid, _, _ := strings.Cut(loc.Incarnation, ":")
		cwd, err := os.Readlink(filepath.Join("/proc", pid, "cwd"))
		if err != nil || cwd != receipt[0] {
			t.Fatalf("pane %s's process %s runs in %q (%v), but its process reported %q", loc.Tmux.Pane, pid, cwd, err, receipt[0])
		}
		trace.place, trace.parent, trace.directory = loc.Tmux.Pane, parentCommand(t, pid), cwd
	}
	trace.traceShared(t, layout, layout.Issue)
	writing := written()
	firstLoc := *first.ProcessLocator
	observed, err := processes.Probe(ctx, firstLoc)
	trace.first = firstLoc.Incarnation
	if firstLoc.Tmux != nil {
		trace.first = "pane " + firstLoc.Tmux.Pane + " process " + firstLoc.Incarnation
	}
	trace.firstAlive = err == nil && observed.Kind == runtime.Alive && observed.Locator.Incarnation == firstLoc.Incarnation &&
		testwait.Holds(tracedTaskStartBound, testwait.Poll, func() bool { return written() > writing })
	traces.record(runtime.RuntimeTmux, trace)
}

func traceSandboxTask(t *testing.T, layout *fixturegit.IssueLayout, podVolume, podShared string, definition dispatch.WorkflowTask, placement report.Placement,
	traces *backendTraces,
) (keptPod string) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	sibling := mustClaimToken(t, custodyTestIssue, claim.RoleTester)
	podName := sandbox.SandboxName(sibling)
	cluster := newIssueSandboxAPI(suspendedTaskSandbox(podName, "issue-sandbox", custodyTestIssue))
	cluster.reportSuspensions()
	opts := issueSandboxOptions(t, st, quietLogger())
	opts.BootTimeout = 10 * time.Second
	pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts)
	if err != nil {
		t.Fatal(err)
	}
	launcher := podLauncherStandIn(t, layout, podVolume)
	cluster.onPodReady = func(pod, uid string, roles map[string]string) {
		for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer} {
			key := roles[string(role)]
			if key == "" {
				continue
			}
			id := "trace-" + string(role)
			go func() {
				_ = serveImplementerOrders(ctx, pods, pod, uid, key, nil, implementerOrderPeer{launcherID: id, role: role, taskWorktrees: true,
					answer: func(start shimwire.LauncherStart, write *shimwire.Writer) error {
						return write.WriteFrame(launcher.start(ctx, pod+"/"+uid, id, start))
					}})
			}()
		}
	}
	cluster.run(t)
	builder := recoveredTaskSpecs(t, r.project, ghrepo.MustParse(placement.Repository))
	builder.runtimeName = "kubernetes"
	r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime, r.sup.deps.Specs = st, st, pods, builder
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: sibling, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: sibling}); err != nil {
		t.Fatalf("start the sibling %s in the issue's pod: %v", sibling, err)
	}
	kept := m.Claim().Locator
	if kept == nil || kept.Sandbox == nil {
		t.Fatalf("the sibling %s has no pod: %+v", sibling, kept)
	}
	keptPod = kept.Sandbox.Name + "/" + kept.Sandbox.PodUID
	client := &nativeTaskPlacementClient{placements: make(map[string]report.Placement)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	launch, err := launchTracedTask(t, w, st, client, custodyTestAttempt, definition, placement)
	if err != nil {
		t.Logf("the Sandbox start of task %s left no process: %v", definition.ID, err)
		return keptPod
	}
	loc := *launch.ProcessLocator
	started := launcher.of(string(launch.Claim))
	if len(started) == 0 {
		t.Logf("the Sandbox start of task %s at %+v sent its launcher no Start order", definition.ID, loc)
		return keptPod
	}
	for _, trace := range started {
		trace.runtime, trace.recorded = loc.Runtime, launch.SandboxWorktree
		if loc.Sandbox == nil || loc.Sandbox.Name+"/"+loc.Sandbox.PodUID != trace.place {
			trace.place = fmt.Sprintf("%s, but the daemon recorded %+v", trace.place, loc.Sandbox)
		}
		trace.traceShared(t, layout, podShared)
		observed, err := pods.Probe(ctx, *kept)
		trace.first = "sibling " + string(sibling) + " in pod " + keptPod
		trace.firstAlive = err == nil && observed.Kind == runtime.Alive && observed.Locator == *kept
		traces.record(runtime.RuntimeSandbox, trace)
	}
	cluster.requireServed(t)
	return keptPod
}

func podSharedCopy(t *testing.T, layout *fixturegit.IssueLayout) (volume, shared string) {
	t.Helper()
	volume = filepath.Join(t.TempDir(), "state")
	issue := filepath.Base(layout.Issue)
	clone := filepath.Join(volume, "repos", "github.com", "acme", "widgets")
	shared = filepath.Join(volume, "workspaces", "acme", "widgets", issue)
	for _, dir := range []string{filepath.Dir(clone), filepath.Dir(shared)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	branch := claim.IssueBranch(custodyTestIssue)
	layout.Do(filepath.Dir(clone), layout.JJ, "git", "clone", "--colocate", layout.Origin, clone)
	layout.Do(clone, layout.JJ, "sparse", "set", "--clear", "-R", clone)
	layout.Do(clone, layout.JJ, "config", "set", "--repo", "git.abandon-unreachable-commits", "false", "-R", clone)
	layout.Do(clone, layout.JJ, "bookmark", "track", branch+"@origin", "--ignore-working-copy", "-R", clone)
	layout.Do(clone, layout.JJ, "workspace", "add", shared, "--name", issue, "-r", branch, "--sparse-patterns", "empty", "-R", clone)
	layout.Do(shared, layout.JJ, "sparse", "reset", "-R", shared)
	return volume, shared
}

type podLauncher struct {
	run    workspace.Runner
	git    string
	env    []string
	volume string
	mu     sync.Mutex
	starts map[string][]backendTrace
}

func podLauncherStandIn(t *testing.T, layout *fixturegit.IssueLayout, volume string) *podLauncher {
	t.Helper()
	git := fixturegit.CompiledGit(t)
	env := fixturegit.Isolated(t, filepath.Join(t.TempDir(), "home")).Env
	return &podLauncher{run: workspace.NewRunnerIn(procgroup.NoReaper, env, workspace.CommandTimeout, map[string]string{"git": git, "jj": layout.JJ}),
		git: git, env: env, volume: volume, starts: make(map[string][]backendTrace)}
}

func (p *podLauncher) start(ctx context.Context, pod, launcherID string, start shimwire.LauncherStart) shimwire.LauncherStartResult {
	name := shimwire.EnvValue(start.Env, workspace.TaskWorktreeNameVariable)
	revision := shimwire.EnvValue(start.Env, workspace.TaskWorktreeHeadVariable)
	trace := backendTrace{place: pod, start: fmt.Sprintf("%s generation %d", start.ID, start.Generation),
		parent: "launcher " + launcherID + " of " + pod, ordered: name + " at " + revision}
	refuse := func(err error) shimwire.LauncherStartResult {
		return shimwire.LauncherStartResult{ID: start.ID, Error: err.Error()}
	}
	rel, err := filepath.Rel(sandbox.TreeRoot, shimwire.EnvValue(start.Env, "LEGION_WORKSPACE"))
	if err != nil || strings.HasPrefix(rel, "..") {
		return refuse(fmt.Errorf("the order names workspace %q outside %s", shimwire.EnvValue(start.Env, "LEGION_WORKSPACE"), sandbox.TreeRoot))
	}
	dir := filepath.Join(p.volume, rel)
	if name != "" || revision != "" {
		opened, err := workspace.ProvisionPodTaskAt(ctx, p.run, dir, "main", name, revision, workspace.GitOrigin{}, func(string) {})
		if err != nil {
			return refuse(err)
		}
		dir = opened.Dir
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `pwd -P && "$0" rev-parse HEAD`, p.git)
	cmd.Dir, cmd.Env = dir, p.env
	out, err := cmd.Output()
	reported := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil || len(reported) != 2 {
		return refuse(fmt.Errorf("the process in %s reported %q: %v", dir, out, err))
	}
	trace.directory, trace.revision = reported[0], reported[1]
	p.mu.Lock()
	defer p.mu.Unlock()
	p.starts[start.Claim] = append(p.starts[start.Claim], trace)
	return shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation}
}

func (p *podLauncher) of(token string) []backendTrace {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]backendTrace(nil), p.starts[token]...)
}

func parentCommand(t *testing.T, pid string) string {
	t.Helper()
	stat, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 2 {
		t.Fatalf("process %s has no parent in %q", pid, stat)
	}
	comm, err := os.ReadFile(filepath.Join("/proc", fields[1], "comm"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(comm)) + " " + fields[1]
}
