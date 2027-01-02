//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	backendsTask               = "isolated"
	backendsUnavailable        = "unavailable"
	backendsWriter             = "writer"
	backendsFinalBranch        = "engine-authorities-final"
	backendsFinalFile          = "engine-authorities-final.txt"
	backendsFinalText          = "the final revision of the task assignment"
	backendsUnpushedFile       = "engine-authorities-unpushed.txt"
	backendsDirtyFile          = "engine-authorities-dirty.txt"
	backendsDirtyText          = "retained dirty work"
	backendsProgressFile       = ".engine-authorities-progress"
	backendsWriterAttempt      = "5d0f6a52-9c1e-4d3b-8a47-000000000001"
	backendsTaskAttempt        = "5d0f6a52-9c1e-4d3b-8a47-000000000002"
	backendsUnavailableAttempt = "5d0f6a52-9c1e-4d3b-8a47-000000000003"
	backendsHostRoute          = "host"
	backendsPodRoute           = "pod-launcher"
	backendsAbsent             = "<absent>"
	backendsStartBound         = 10 * time.Minute
)

var (
	backendsMissingRevision = strings.Repeat("d", 40)
	backendsCommitWord      = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	backendsFirstLine       = regexp.MustCompile(`ENGINE-AUTHORITIES-FIRST ([0-9a-f]{40}) (\S+)`)
)

type backendsAssignment struct {
	Issue     string           `json:"issue"`
	Task      string           `json:"task"`
	Agent     string           `json:"agent"`
	Role      string           `json:"role"`
	Placement report.Placement `json:"placement"`
}

type backendsProcess struct {
	PID      int      `json:"pid"`
	Lineage  []string `json:"lineage"`
	ReadPID  int      `json:"readPid"`
	Cwd      string   `json:"cwd"`
	Revision string   `json:"revision"`
	Final    string   `json:"final"`
	Dirty    string   `json:"dirty"`
	Unread   string   `json:"unread,omitempty"`
}

type backendsShared struct {
	Dir      string `json:"dir"`
	Head     string `json:"head"`
	InOrigin bool   `json:"inOrigin"`
	Dirty    string `json:"dirty"`
}

type backendsFirst struct {
	Claim    string `json:"claim"`
	Process  string `json:"process"`
	Progress int    `json:"progress"`
}

type backendsFailure struct {
	Task     string `json:"task"`
	Revision string `json:"revision"`
	Mismatch bool   `json:"mismatch"`
	Process  bool   `json:"process"`
	Dir      bool   `json:"dir"`
	Error    string `json:"error"`
}

type backendsTrace struct {
	Backend      string              `json:"backend"`
	Product      string              `json:"product"`
	ProductRead  string              `json:"productRead"`
	Assignment   *backendsAssignment `json:"assignment,omitempty"`
	Claim        string              `json:"claim,omitempty"`
	Runtime      string              `json:"runtime,omitempty"`
	Place        string              `json:"place,omitempty"`
	Route        string              `json:"route,omitempty"`
	Recorded     string              `json:"recorded,omitempty"`
	Assigned     string              `json:"assigned"`
	Task         *backendsProcess    `json:"task,omitempty"`
	TaskAfter    *backendsProcess    `json:"taskAfter,omitempty"`
	Missing      string              `json:"missing,omitempty"`
	SharedBefore backendsShared      `json:"sharedBefore"`
	SharedAfter  backendsShared      `json:"sharedAfter"`
	FirstBefore  backendsFirst       `json:"firstBefore"`
	FirstAfter   backendsFirst       `json:"firstAfter"`
	FirstAlive   bool                `json:"firstAlive"`
	Failed       backendsFailure     `json:"failed"`
}

type backendsReceipt struct {
	Checkout string        `json:"checkout"`
	Base     string        `json:"base"`
	Revision string        `json:"revision"`
	Tmux     backendsTrace `json:"tmux"`
	Sandbox  backendsTrace `json:"sandbox"`
}

func engineAuthoritiesBackends(t *testing.T) {
	fixtureenv.Live(t)
	driverLog := roleProfileEnv(t, liveDaemonLogEnv)
	t.Setenv(liveDaemonLogEnv, filepath.Join(filepath.Dir(driverLog), "workspace-backends", "daemon.log"))
	r := newUpgradeRun(t)
	defer r.writeReport()
	receipt := backendsReceipt{Checkout: backendsCheckout(t), Base: r.origin.head(claim.IssueBranch(r.issue))}
	receipt.Revision = backendsFinalRevision(t, r)
	repository := upgradeRepository.String()
	assignment := backendsAssignment{Issue: r.issue, Task: backendsTask, Agent: backendsTask, Role: string(claim.RoleImplementer),
		Placement: report.Placement{Workspace: "worktree", PlaceKey: r.issue + "/" + backendsTask, Repository: repository, Revision: receipt.Revision}}
	unavailable := backendsAssignment{Issue: r.issue, Task: backendsUnavailable, Agent: backendsUnavailable, Role: string(claim.RoleImplementer),
		Placement: report.Placement{Workspace: "worktree", PlaceKey: r.issue + "/" + backendsUnavailable, Repository: repository, Revision: backendsMissingRevision}}
	fmt.Printf("   task assignment %s %s at %s; the shared copies start at %s; checkout %s\n", assignment.Issue, assignment.Task,
		receipt.Revision, receipt.Base, receipt.Checkout)
	defer func() {
		body, err := json.MarshalIndent(receipt, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(r.evidence, "workspace-backends.json"), body, 0o644)
		}
		if err != nil {
			t.Errorf("write the workspace backends receipt: %v", err)
		}
	}()
	r.step("tmux-launch-workspace-trace", func(s *upgradeStep) {
		receipt.Tmux = traceTmuxBackend(t, r, assignment, unavailable)
		s.note("tmux trace: %s", backendsSummary(receipt.Tmux))
	})
	r.step("sandbox-pod-workspace-trace", func(s *upgradeStep) {
		receipt.Sandbox = traceSandboxBackend(t, s, r, assignment, unavailable)
		s.note("Sandbox trace: %s", backendsSummary(receipt.Sandbox))
	})
	r.step("joined-backend-traces", func(s *upgradeStep) {
		problems := joinBackendTraces(receipt, assignment)
		for _, problem := range problems {
			s.note("%s", problem)
		}
		if len(problems) != 0 {
			s.fail("%s", strings.Join(problems, " | "))
		}
		s.note("joined receipt %s", filepath.Join(r.evidence, "workspace-backends.json"))
	})
}

func backendsSummary(trace backendsTrace) string {
	body, _ := json.Marshal(trace)
	return string(body)
}

func backendsCheckout(t *testing.T) string {
	t.Helper()
	root := roleProfileEnv(t, "LEGION_E2E_REPO_ROOT")
	out, err := exec.Command("git", "-c", "safe.directory=*", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("read the checkout's commit in %s: %v", root, err)
	}
	return strings.TrimSpace(string(out))
}

func backendsFinalRevision(t *testing.T, r *upgradeRun) string {
	t.Helper()
	seed := filepath.Join(r.work, "engine-authorities-final")
	r.origin.must("", "clone", "--quiet", r.origin.bare, seed)
	writeProofFile(t, filepath.Join(seed, backendsFinalFile), backendsFinalText+"\n")
	r.origin.must(seed, "add", backendsFinalFile)
	r.origin.must(seed, "commit", "--quiet", "-m", "Engine authorities: the final revision")
	r.origin.must(seed, "push", "--quiet", "origin", "HEAD:refs/heads/"+backendsFinalBranch)
	final := r.origin.head(backendsFinalBranch)
	if !backendsCommitWord.MatchString(final) {
		t.Fatalf("the origin names no final revision on %s: %q", backendsFinalBranch, final)
	}
	return final
}

func backendsProductOf(out string, err error) (string, string) {
	read := strings.TrimSpace(out)
	if err != nil {
		return "", fmt.Sprintf("%s: %v", read, err)
	}
	return backendsCommitWord.FindString(read), read
}

func backendsInOrigin(r *upgradeRun, commit string) bool {
	if commit == "" {
		return false
	}
	_, err := r.origin.try("", "--git-dir="+r.origin.bare, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

type backendsDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	mu         sync.Mutex
	placements map[string]report.Placement
	mismatches []string
}

func newBackendsDispatch(fallback *dispatch.HTTPClient) *backendsDispatch {
	c := &backendsDispatch{placements: make(map[string]report.Placement)}
	if fallback != nil {
		c.Client, c.TaskWorkflowClient, c.RunReports = fallback, fallback, fallback
	}
	return c
}

func (c *backendsDispatch) place(attempt string, placement report.Placement) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.placements[attempt] = placement
}

func (c *backendsDispatch) ConfirmTaskLaunch(_ context.Context, _ string, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	p, ok := c.placements[attempt]
	c.mu.Unlock()
	if !ok || binding.Repository != p.Repository || binding.Revision != "" && binding.Revision != p.Revision {
		return report.Confirmation{}, fmt.Errorf("unexpected placement confirmation for %s of %s at %q", attempt, binding.Repository, binding.Revision)
	}
	return report.Confirmation{Placement: &p, ReportWriteRoute: report.DurableWriteRoute}, nil
}

func (c *backendsDispatch) EndTaskCheckoutMismatch(_ context.Context, launch claim.TaskLaunch, _ claim.TaskLaunchProof) (report.Retirement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mismatches = append(c.mismatches, launch.Task)
	return report.Retirement{}, nil
}

func (c *backendsDispatch) ended(task string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.mismatches, task)
}

func backendsLaunch(ctx context.Context, w *workflowRuntime, st *store.Store, client *backendsDispatch, project, attempt string,
	a backendsAssignment,
) (store.SavedTaskLaunch, error) {
	take, err := st.ReserveTaskTake(ctx, a.Issue, a.Task, 5)
	if err != nil {
		return store.SavedTaskLaunch{}, fmt.Errorf("reserve the take of %s: %w", a.Task, err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		return store.SavedTaskLaunch{}, fmt.Errorf("record the take of %s: %w", a.Task, err)
	}
	client.place(attempt, a.Placement)
	definition := dispatch.WorkflowTask{ID: a.Task, Agent: a.Agent, Role: a.Role, Repository: a.Placement.Repository}
	if a.Placement.Workspace != "issue" {
		workspace := a.Placement.Workspace
		definition.Workspace = &workspace
	}
	row := dispatch.WorkflowAttempt{ID: attempt, TaskKey: a.Task, TeamRun: take.TeamRun, Current: true, Definition: definition}
	snapshot := dispatch.WorkflowSnapshot{Issue: a.Issue, Project: project, Open: true, Attempts: []dispatch.WorkflowAttempt{row}}
	slot := dispatch.WorkflowTaskSlot{Key: a.Task, TeamRun: take.TeamRun, Attempt: attempt, LaunchReady: true, ReadinessRevision: 6}
	launchErr := w.launchSelectedTask(ctx, snapshot, slot)
	launch, found, err := st.LatestTaskLaunch(ctx, a.Issue, a.Task, attempt)
	if err != nil {
		return store.SavedTaskLaunch{}, errors.Join(launchErr, err)
	}
	if !found || launch.ProcessLocator == nil {
		return launch, errors.Join(launchErr, fmt.Errorf("task %s has no launch with a process (found %t, %+v)", a.Task, found, launch))
	}
	return launch, launchErr
}

func backendsRoute(launch store.SavedTaskLaunch) string {
	if launch.SandboxWorktree == "" {
		return backendsHostRoute
	}
	return backendsPodRoute
}

type backendsHost struct {
	root, state, clone, issue, jj string
	run                           fixturegit.Runner
}

func newBackendsHost(t *testing.T, r *upgradeRun) *backendsHost {
	t.Helper()
	root := testtmp.Dir(t, "backends-host")
	h := &backendsHost{root: root, state: filepath.Join(root, "state"), jj: fixturegit.CompiledJJ(t)}
	located, err := workspace.Location(h.state, upgradeRepository, r.issue)
	if err != nil {
		t.Fatal(err)
	}
	h.clone, h.issue = located.Clone, located.Dir
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{bin, filepath.Dir(h.clone), filepath.Dir(h.issue)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(h.jj, filepath.Join(bin, "jj")); err != nil {
		t.Fatal(err)
	}
	h.run = fixturegit.Isolated(t, filepath.Join(root, "home")).With("PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"JJ_USER=Engine authorities proof", "JJ_EMAIL=engine-authorities@example.invalid")
	branch := claim.IssueBranch(r.issue)
	h.run.Run(filepath.Dir(h.clone), h.jj, "git", "clone", "--colocate", r.origin.bare, h.clone)
	h.run.Run(h.clone, h.jj, "sparse", "set", "--clear", "-R", h.clone)
	h.run.Run(h.clone, h.jj, "config", "set", "--repo", "git.abandon-unreachable-commits", "false", "-R", h.clone)
	h.run.Run(h.clone, h.jj, "bookmark", "track", branch+"@origin", "--ignore-working-copy", "-R", h.clone)
	h.run.Run(h.clone, h.jj, "workspace", "add", h.issue, "--name", filepath.Base(h.issue), "-r", branch, "--sparse-patterns", "empty", "-R", h.clone)
	h.run.Run(h.issue, h.jj, "sparse", "reset", "-R", h.issue)
	writeProofFile(t, filepath.Join(h.issue, backendsUnpushedFile), "retained unpushed work\n")
	h.run.Run(h.issue, h.jj, "commit", "-m", "Engine authorities: unpushed work", "-R", h.issue)
	writeProofFile(t, filepath.Join(h.issue, backendsDirtyFile), backendsDirtyText+"\n")
	return h
}

func (h *backendsHost) shared(r *upgradeRun) backendsShared {
	head, _ := exec.Command("git", "-c", "safe.directory=*", "-C", h.issue, "rev-parse", "HEAD").Output()
	dirty, _ := os.ReadFile(filepath.Join(h.issue, backendsDirtyFile))
	read := backendsShared{Dir: h.issue, Head: strings.TrimSpace(string(head)), Dirty: strings.TrimSpace(string(dirty))}
	read.InOrigin = backendsInOrigin(r, read.Head)
	return read
}

func (h *backendsHost) progress() int {
	info, err := os.Stat(filepath.Join(h.issue, backendsProgressFile))
	if err != nil {
		return 0
	}
	return int(info.Size())
}

func backendsHostProcess(pid int) backendsProcess {
	read := backendsProcess{PID: pid, ReadPID: pid}
	for at, steps := pid, 0; at > 1 && steps < 16; steps++ {
		stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(at), "stat"))
		if err != nil {
			read.Lineage = append(read.Lineage, fmt.Sprintf("%d <unread: %v>", at, err))
			break
		}
		open, end := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
		if open < 0 || end < open {
			break
		}
		comm := string(stat[open+1 : end])
		read.Lineage = append(read.Lineage, fmt.Sprintf("%d %s", at, comm))
		if strings.HasPrefix(comm, "tmux") {
			break
		}
		fields := strings.Fields(string(stat[end+1:]))
		if len(fields) < 2 {
			break
		}
		at, _ = strconv.Atoi(fields[1])
	}
	cwd, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "cwd"))
	if err != nil {
		read.Unread = err.Error()
		return read
	}
	read.Cwd = cwd
	head, err := exec.Command("git", "-c", "safe.directory=*", "-C", cwd, "rev-parse", "HEAD").Output()
	if err != nil {
		read.Unread = "git rev-parse HEAD: " + err.Error()
	}
	read.Revision = strings.TrimSpace(string(head))
	read.Final, read.Dirty = backendsFileText(filepath.Join(cwd, backendsFinalFile)), backendsFileText(filepath.Join(cwd, backendsDirtyFile))
	return read
}

func backendsFileText(path string) string {
	body, err := os.ReadFile(path)
	if err != nil {
		return backendsAbsent
	}
	return strings.TrimSpace(string(body))
}

func backendsTmuxRuntime(t *testing.T, st *store.Store, r *upgradeRun, h *backendsHost, writer claim.Token) runtime.Runtime {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatalf("the installed tmux: %v", err)
	}
	worker := filepath.Join(h.root, "pane-worker")
	script := `#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    --dir) cd "$2" || exit 1; shift ;;
    --boot-token-file) claim=${2##*/}; shift ;;
    --) break ;;
  esac
  shift
done
pwd -P > ` + shellQuote(h.root) + `/"$claim.started"
while :; do
  if [ "$claim" = ` + shellQuote(string(writer)) + ` ]; then
    printf 'writing\n' >> ` + backendsProgressFile + `
  fi
  sleep 0.2
done
`
	if err := execfile.Write(worker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	socket := "legion-" + r.ptoken
	sockets := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), socket))
	cfg := testConfig(t)
	cfg.Project = r.project
	cfg.StateDir = h.state
	cfg.WorkerStopTimeout = time.Second
	env := tmuxBootEnviron(cfg.StateDir, "TMUX_TMPDIR="+sockets, "HOME="+h.root, "SHELL=/bin/sh", "LEGION_TMUX_PATH="+bin)
	log := quietLogger()
	p, err := prepare(cfg, log, overrides{environ: env, paneLegion: worker, getenv: getenvOf(map[string]string{"LEGION_OMP_PATH": worker})})
	if err != nil {
		t.Fatalf("prepare the tmux runtime: %v", err)
	}
	p.stream = "tcp://127.0.0.1:0"
	runner := workspace.NewRunnerIn(procgroup.NoReaper, fixturegit.Isolated(t, h.root).Env, workspace.CommandTimeout,
		map[string]string{"jj": h.jj, "git": fixturegit.CompiledGit(t)})
	p.provisionTask = func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string, task runtime.TaskWorktree) (string, error) {
		located, err := workspace.Location(cfg.StateDir, repo, issue)
		if err != nil {
			return "", err
		}
		located.DefaultBranch = defaultBranch
		made, err := workspace.ProvisionTaskAt(ctx, runner, located, task.Name, task.Revision, func(string) {}, nil, workspace.ReviewOrigin{})
		return made.Dir, err
	}
	started, err := openSupervision(t.Context(), cfg, log, *p, st, liveClaimsOf(t, st, p.project), nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatalf("open the tmux supervision: %v", err)
	}
	t.Cleanup(started.stop)
	t.Cleanup(func() {
		cmd := exec.Command(bin, "-L", socket, "kill-server")
		cmd.Env = env
		_ = cmd.Run()
	})
	return started.runtime
}

func backendsTmuxSupervisor(t *testing.T, st *store.Store, r *upgradeRun, rt runtime.Runtime, specs specs) *supervisor {
	t.Helper()
	sup := newSupervisor(context.Background(), st, r.ptoken, r.project, t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: specs, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
	}
	t.Cleanup(sup.stop)
	return sup
}

func traceTmuxBackend(t *testing.T, r *upgradeRun, a, unavailable backendsAssignment) backendsTrace {
	t.Helper()
	ctx := testwait.Context(t)
	trace := backendsTrace{Backend: runtime.RuntimeTmux}
	if legion, err := exec.LookPath("legion"); err != nil {
		trace.ProductRead = "no installed legion: " + err.Error()
	} else {
		out, err := exec.Command(legion, "version").CombinedOutput()
		trace.Product, trace.ProductRead = backendsProductOf(string(out), err)
	}
	h := newBackendsHost(t, r)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, $1, 'Engine authorities workspace backends', 'implementing', 1, 'in_progress', 'A', 1)`, r.issue, r.project); err != nil {
		t.Fatalf("seed the tmux daemon's issue: %v", err)
	}
	writer, err := claim.AgentToken(r.ptoken, r.issue, claim.Agent(backendsWriter))
	if err != nil {
		t.Fatal(err)
	}
	processes := backendsTmuxRuntime(t, st, r, h, writer)
	composer, err := prompts.New(h.state)
	if err != nil {
		t.Fatal(err)
	}
	sup := backendsTmuxSupervisor(t, st, r, processes, specs{stateDir: h.state, project: r.ptoken, runtimeName: "tmux", hostWorkspaces: true, prompts: composer,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: upgradeRepository, DefaultBranch: r.origin.branch}, nil
		}})
	client := newBackendsDispatch(nil)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: r.project, projectID: r.ptoken,
		outbox: &outbox{supervisor: sup}, log: quietLogger()}
	name := workspace.NativeTaskWorktree(a.Issue, a.Placement.PlaceKey)
	if trace.Assigned, err = workspace.TaskDir(h.issue, name); err != nil {
		t.Fatal(err)
	}
	trace.SharedBefore = h.shared(r)
	first, err := backendsLaunch(ctx, w, st, client, r.project, backendsWriterAttempt, backendsAssignment{Issue: a.Issue, Task: backendsWriter,
		Agent: backendsWriter, Role: a.Role, Placement: report.Placement{Workspace: "issue", PlaceKey: a.Issue, Repository: a.Placement.Repository}})
	if err != nil {
		t.Fatalf("start the first worker in the tmux shared copy: %v", err)
	}
	testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "the tmux first worker writing in the shared copy", func() bool { return h.progress() > 0 })
	firstLoc := *first.ProcessLocator
	trace.FirstBefore = backendsFirst{Claim: string(first.Claim), Process: firstLoc.Incarnation, Progress: h.progress()}

	launch, err := backendsLaunch(ctx, w, st, client, r.project, backendsTaskAttempt, a)
	switch {
	case err != nil:
		trace.Missing = err.Error()
	case launch.ProcessLocator.Tmux == nil:
		trace.Missing = fmt.Sprintf("the launch names no pane: %+v", *launch.ProcessLocator)
	}
	if trace.Missing == "" {
		loc := *launch.ProcessLocator
		assigned := a
		trace.Assignment, trace.Claim, trace.Runtime, trace.Place = &assigned, string(launch.Claim), loc.Runtime, loc.Tmux.Pane
		trace.Route, trace.Recorded = backendsRoute(launch), launch.SandboxWorktree
		pid, _, _ := strings.Cut(loc.Incarnation, ":")
		n, _ := strconv.Atoi(pid)
		read := backendsHostProcess(n)
		trace.Task = &read
	}

	failed, failure := backendsLaunch(ctx, w, st, client, r.project, backendsUnavailableAttempt, unavailable)
	trace.Failed = backendsFailure{Task: unavailable.Task, Revision: unavailable.Placement.Revision, Mismatch: client.ended(unavailable.Task),
		Process: failed.ProcessLocator != nil}
	if failure != nil {
		trace.Failed.Error = failure.Error()
	}
	if failed.Claim != "" {
		if _, err := os.Stat(filepath.Join(h.root, string(failed.Claim)+".started")); err == nil {
			trace.Failed.Process = true
		}
	}
	if dir, err := workspace.TaskDir(h.issue, workspace.NativeTaskWorktree(unavailable.Issue, unavailable.Placement.PlaceKey)); err == nil {
		_, statErr := os.Stat(dir)
		trace.Failed.Dir = statErr == nil
	}
	if trace.Task != nil {
		again := backendsHostProcess(trace.Task.PID)
		trace.TaskAfter = &again
	}
	trace.SharedAfter = h.shared(r)
	writing := h.progress()
	observed, err := processes.Probe(ctx, firstLoc)
	trace.FirstAlive = err == nil && observed.Kind == runtime.Alive && observed.Locator.Incarnation == firstLoc.Incarnation &&
		testwait.Holds(time.Minute, testwait.Poll, func() bool { return h.progress() > writing })
	trace.FirstAfter = backendsFirst{Claim: string(first.Claim), Process: observed.Locator.Incarnation, Progress: h.progress()}
	return trace
}

type backendsPod struct {
	t    *testing.T
	r    *upgradeRun
	name string
}

func (p backendsPod) exec(args ...string) (string, error) {
	argv := append([]string{"--kubeconfig", p.r.kubeconfig, "--context", p.r.kubeContext, "-n", roleProfileNamespace,
		"exec", p.name, "-c", runtime.IssuePodContainer, "--"}, args...)
	cmd := exec.CommandContext(testwait.Context(p.t), "kubectl", argv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return strings.TrimSpace(string(out)), fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func (p backendsPod) sh(script string, args ...string) (string, error) {
	return p.exec(append([]string{"sh", "-c", script, "backends"}, args...)...)
}

type backendsPodProcess struct {
	pid, ppid int
	args      string
}

func (p backendsPod) processes() (map[int]backendsPodProcess, error) {
	out, err := p.exec("ps", "-eo", "pid=,ppid=,args=")
	if err != nil {
		return nil, err
	}
	table := map[int]backendsPodProcess{}
	for _, line := range strings.Split(out, "\n") {
		words := strings.Fields(line)
		if len(words) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(words[0])
		ppid, err2 := strconv.Atoi(words[1])
		if err1 != nil || err2 != nil {
			continue
		}
		table[pid] = backendsPodProcess{pid: pid, ppid: ppid, args: strings.Join(words[2:], " ")}
	}
	return table, nil
}

func backendsRoleInit(table map[int]backendsPodProcess, slot string) int {
	for _, pid := range slices.Sorted(mapKeys(table)) {
		words := strings.Fields(table[pid].args)
		if len(words) < 3 || words[1] != "launcher" || words[2] != "role-init" {
			continue
		}
		for i := 3; i+1 < len(words); i++ {
			if words[i] == "--role" && words[i+1] == slot {
				return pid
			}
		}
	}
	return 0
}

func mapKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func backendsLeaf(table map[int]backendsPodProcess, pid int) int {
	for steps := 0; steps < 16; steps++ {
		var children []int
		for _, child := range table {
			if child.ppid == pid {
				children = append(children, child.pid)
			}
		}
		if len(children) == 0 {
			return pid
		}
		slices.Sort(children)
		pid = children[0]
	}
	return pid
}

func backendsPodLineage(table map[int]backendsPodProcess, pid int) []string {
	var lineage []string
	for at, steps := pid, 0; at > 0 && steps < 16; steps++ {
		row, held := table[at]
		if !held {
			lineage = append(lineage, fmt.Sprintf("%d <not listed>", at))
			break
		}
		args := row.args
		if len(args) > 200 {
			args = args[:200]
		}
		lineage = append(lineage, fmt.Sprintf("%d %s", at, args))
		if at == 1 {
			break
		}
		at = row.ppid
	}
	return lineage
}

const backendsPodRead = `set -u
p=$1
cwd=$(readlink "/proc/$p/cwd") || exit 3
printf '%s\n' "$cwd"
git -c safe.directory='*' -C "/proc/$p/cwd" rev-parse HEAD || printf '\n'
if [ -e "/proc/$p/cwd/$2" ]; then tr '\n' ' ' < "/proc/$p/cwd/$2"; printf '\n'; else printf '%s\n' '<absent>'; fi
if [ -e "/proc/$p/cwd/$3" ]; then tr '\n' ' ' < "/proc/$p/cwd/$3"; printf '\n'; else printf '%s\n' '<absent>'; fi
`

func (p backendsPod) process(slot string) (backendsProcess, error) {
	table, err := p.processes()
	if err != nil {
		return backendsProcess{}, err
	}
	init := backendsRoleInit(table, slot)
	if init == 0 {
		return backendsProcess{}, fmt.Errorf("pod %s lists no role-init of %s", p.name, slot)
	}
	leaf := backendsLeaf(table, init)
	read := backendsProcess{PID: leaf, Lineage: backendsPodLineage(table, leaf)}
	var unread []string
	for at := leaf; at != 0; at = table[at].ppid {
		out, err := p.sh(backendsPodRead, strconv.Itoa(at), backendsFinalFile, backendsDirtyFile)
		rows := strings.Split(out, "\n")
		if err != nil || len(rows) < 4 {
			unread = append(unread, fmt.Sprintf("%d: %v %q", at, err, out))
		} else {
			read.ReadPID, read.Cwd, read.Revision = at, rows[0], strings.TrimSpace(rows[1])
			read.Final, read.Dirty = strings.TrimSpace(rows[2]), strings.TrimSpace(rows[3])
			break
		}
		if at == init {
			break
		}
	}
	read.Unread = strings.Join(unread, "; ")
	return read, nil
}

func (p backendsPod) shared(dir string) backendsShared {
	read := backendsShared{Dir: dir}
	read.Head, _ = p.exec("git", "-c", "safe.directory=*", "-C", dir, "rev-parse", "HEAD")
	read.Dirty, _ = p.sh(`cat "$1" 2>/dev/null || printf '%s' '<absent>'`, filepath.Join(dir, backendsDirtyFile))
	read.InOrigin = backendsInOrigin(p.r, read.Head)
	return read
}

func (p backendsPod) progress(dir string) int {
	out, err := p.sh(`wc -c < "$1"`, filepath.Join(dir, backendsProgressFile))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	return n
}

func (p backendsPod) exists(path string) bool {
	_, err := p.exec("test", "-e", path)
	return err == nil
}

func backendsFirstCommand(issue string) string {
	return strings.Join([]string{
		`set -u`,
		`cd "${LEGION_WORKSPACE:-$PWD}" || exit 1`,
		`printf '%s\n' 'retained unpushed work' > ` + backendsUnpushedFile + ` || exit 1`,
		`jj commit -m 'Engine authorities: unpushed work' || exit 1`,
		`unpushed=$(jj log --no-graph --limit 1 -r @- -T commit_id) || exit 1`,
		`printf '%s\n' '` + backendsDirtyText + `' > ` + backendsDirtyFile + ` || exit 1`,
		`writer='while :; do date +%s%N >> ` + backendsProgressFile + `; sleep 1; done'`,
		`if command -v setsid >/dev/null 2>&1; then setsid -f sh -c "$writer" </dev/null >/dev/null 2>&1; else nohup sh -c "$writer" </dev/null >/dev/null 2>&1 & fi`,
		`printf 'ENGINE-AUTHORITIES-FIRST %s %s %s\n' "$unpushed" "$(pwd -P)" '` + issue + `'`,
	}, "\n")
}

func backendsBoot(s *upgradeStep, r *upgradeRun, captured *atomic.Pointer[supervisor]) {
	t := r.t
	r.boots++
	dir := filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := writeUpgradeConfig(t, upgradeFile{
		Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.apiPort, WorkerStreamPort: r.streamPort, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort)),
		EnvoyURL: r.listener, DispatchURL: r.front.url, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: r.images[0], Kubeconfig: r.kubeconfig, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
	})
	r.cfg = loadRoleProfileConfig(t, path)
	r.seed(s)
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLoggingFor(t, t, r.cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort), streamListen: upgradeSocketListen(r.streamSocket, r.streamPort),
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github, idleTick: upgradeTick, orphanSweep: upgradeTick,
		bootSupervisor: func(sup *supervisor) { captured.Store(sup) },
	}, log)
	s.note("the daemon serves at %s on the worker image %s, its log %s", r.cfg.DaemonURL, r.images[0], filepath.Join(dir, "daemon.log"))
}

func traceSandboxBackend(t *testing.T, s *upgradeStep, r *upgradeRun, a, unavailable backendsAssignment) backendsTrace {
	t.Helper()
	trace := backendsTrace{Backend: runtime.RuntimeSandbox}
	r.model.mu.Lock()
	r.model.queue = []upgradeAction{{kind: "backends", command: backendsFirstCommand(r.issue), holdEnd: true}}
	r.model.mu.Unlock()
	var captured atomic.Pointer[supervisor]
	backendsBoot(s, r, &captured)
	var unpushed, sharedDir string
	s.await(20*time.Minute, "the Sandbox first worker's retained work", func() (bool, string) {
		for _, req := range r.model.since(0, "implementer") {
			if id, out, ok := r.model.output(req.seq); ok && strings.HasPrefix(id, "upgrade_backends_") {
				if match := backendsFirstLine.FindStringSubmatch(out); match != nil {
					unpushed, sharedDir = match[1], match[2]
					return true, out
				}
				return false, out
			}
		}
		return false, r.claimLine()
	})
	pods := r.livePods(s)
	if len(pods) != 1 {
		s.fail("the first worker runs in %d pods, %+v, where one issue pod is wanted", len(pods), pods)
	}
	pod := backendsPod{t: t, r: r, name: pods[0].Name}
	wantShared, err := rolestart.WorkspaceDir(upgradeRepository, r.issue)
	if err != nil {
		t.Fatal(err)
	}
	if sharedDir != wantShared {
		s.fail("the first worker's shared copy is %s, want %s", sharedDir, wantShared)
	}
	out, err := pod.exec("legion", "version")
	trace.Product, trace.ProductRead = backendsProductOf(out, err)
	name := workspace.NativeTaskWorktree(a.Issue, a.Placement.PlaceKey)
	if trace.Assigned, err = workspace.TaskDir(wantShared, name); err != nil {
		t.Fatal(err)
	}
	trace.SharedBefore = pod.shared(wantShared)
	if trace.SharedBefore.Head != unpushed {
		s.note("the first worker reported unpushed work %s, and the shared copy's HEAD reads %q", unpushed, trace.SharedBefore.Head)
	}
	firstProcess, running, err := readPodRoleProcess(r.kubeconfig, r.kubeContext, roleProfileNamespace, pod.name, claim.RoleImplementer)
	if err != nil || !running {
		s.fail("read the first worker's process in pod %s: running %t, error %v", pod.name, running, err)
	}
	testwait.WithinPolling(t, 2*time.Minute, testwait.Poll, "the Sandbox first worker writing in the shared copy", func() bool { return pod.progress(wantShared) > 0 })
	trace.FirstBefore = backendsFirst{Claim: string(r.implementer), Process: fmt.Sprintf("%d %s", firstProcess.PID, firstProcess.Started),
		Progress: pod.progress(wantShared)}
	sup := captured.Load()
	if sup == nil {
		s.fail("the daemon booted without a supervisor")
	}
	client := newBackendsDispatch(dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), http.DefaultTransport))
	w := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatch: client, dispatchProject: r.project, projectID: r.ptoken,
		outbox: &outbox{supervisor: sup}, log: quietLogger()}
	launching, cancel := context.WithTimeout(testwait.Context(t), backendsStartBound)
	defer cancel()

	launch, err := backendsLaunch(launching, w, r.st, client, r.project, backendsTaskAttempt, a)
	switch {
	case err != nil:
		trace.Missing = err.Error()
	case launch.ProcessLocator.Sandbox == nil:
		trace.Missing = fmt.Sprintf("the launch names no pod: %+v", *launch.ProcessLocator)
	}
	slot := ""
	if trace.Missing == "" {
		loc := *launch.ProcessLocator
		assigned := a
		trace.Assignment, trace.Claim, trace.Runtime = &assigned, string(launch.Claim), loc.Runtime
		trace.Place = loc.Sandbox.Name + "/" + loc.Sandbox.PodUID
		trace.Route, trace.Recorded = backendsRoute(launch), launch.SandboxWorktree
		agent, _ := launch.Claim.Slot()
		slot = string(agent)
		var read backendsProcess
		if !testwait.Holds(3*time.Minute, testwait.Poll, func() bool {
			read, err = pod.process(slot)
			return err == nil && read.Cwd != ""
		}) {
			s.note("the task process of %s in pod %s: %+v, error %v", slot, pod.name, read, err)
		}
		if err != nil {
			trace.Missing = err.Error()
		} else {
			trace.Task = &read
		}
	}
	s.note("the task launch of %s: %+v, missing %q", a.Task, launch, trace.Missing)

	failed, failure := backendsLaunch(launching, w, r.st, client, r.project, backendsUnavailableAttempt, unavailable)
	trace.Failed = backendsFailure{Task: unavailable.Task, Revision: unavailable.Placement.Revision, Mismatch: client.ended(unavailable.Task),
		Process: failed.ProcessLocator != nil}
	if failure != nil {
		trace.Failed.Error = failure.Error()
	}
	if table, err := pod.processes(); err == nil {
		for _, named := range []string{backendsUnavailable, backendsSlot(failed.Claim)} {
			if named != "" && backendsRoleInit(table, named) != 0 {
				trace.Failed.Process = true
			}
		}
	}
	if dir, err := workspace.TaskDir(wantShared, workspace.NativeTaskWorktree(unavailable.Issue, unavailable.Placement.PlaceKey)); err == nil {
		trace.Failed.Dir = pod.exists(dir)
	}
	s.note("the failed checkout of %s: %+v, launch %+v", unavailable.Task, trace.Failed, failed)
	if trace.Task != nil {
		again, err := pod.process(slot)
		if err != nil {
			again.Unread = err.Error()
		}
		trace.TaskAfter = &again
	}
	trace.SharedAfter = pod.shared(wantShared)
	writing := pod.progress(wantShared)
	after, running, err := readPodRoleProcess(r.kubeconfig, r.kubeContext, roleProfileNamespace, pod.name, claim.RoleImplementer)
	served := operatorClaimOf(r.listed(r.implementer))
	trace.FirstAlive = err == nil && running && after == firstProcess && served.Session != "" &&
		testwait.Holds(time.Minute, testwait.Poll, func() bool { return pod.progress(wantShared) > writing })
	trace.FirstAfter = backendsFirst{Claim: string(r.implementer), Process: fmt.Sprintf("%d %s", after.PID, after.Started), Progress: pod.progress(wantShared)}
	return trace
}

func backendsSlot(token claim.Token) string {
	slot, _ := token.Slot()
	return string(slot)
}

func joinBackendTraces(receipt backendsReceipt, a backendsAssignment) []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	tmux, pod := receipt.Tmux, receipt.Sandbox
	if tmux.Task == nil {
		fail("backends: the tmux trace is missing: %s", tmux.Missing)
	}
	if pod.Task == nil {
		fail("backends: the Sandbox trace is missing: %s", pod.Missing)
	}
	if receipt.Checkout == "" || tmux.Product != receipt.Checkout || pod.Product != receipt.Checkout {
		fail("backends: product commit: checkout %q, tmux runs %q (%s), the Sandbox runs %q (%s); want one commit",
			receipt.Checkout, tmux.Product, tmux.ProductRead, pod.Product, pod.ProductRead)
	}
	if tmux.Task != nil && pod.Task != nil {
		if tmux.Route != backendsHostRoute || pod.Route != backendsPodRoute {
			fail("backends: route swap: tmux records %q (%q) and the Sandbox records %q (%q); want %q on tmux and %q in the Sandbox",
				tmux.Route, tmux.Recorded, pod.Route, pod.Recorded, backendsHostRoute, backendsPodRoute)
		}
		if tmux.Runtime == pod.Runtime || tmux.Place == pod.Place || slices.Equal(tmux.Task.Lineage, pod.Task.Lineage) {
			fail("backends: the traces do not differ: tmux %s at %s, the Sandbox %s at %s", tmux.Runtime, tmux.Place, pod.Runtime, pod.Place)
		}
		if tmux.Assignment == nil || pod.Assignment == nil || *tmux.Assignment != a || *pod.Assignment != a {
			fail("backends: task assignment: tmux %+v, the Sandbox %+v; want %+v", tmux.Assignment, pod.Assignment, a)
		}
	}
	for _, trace := range []backendsTrace{tmux, pod} {
		checkBackendTrace(fail, receipt, trace)
	}
	return problems
}

func checkBackendTrace(fail func(string, ...any), receipt backendsReceipt, trace backendsTrace) {
	label := map[string]string{runtime.RuntimeTmux: "tmux", runtime.RuntimeSandbox: "Sandbox"}[trace.Backend]
	if task := trace.Task; task != nil {
		var lineage bool
		if trace.Backend == runtime.RuntimeTmux {
			last := task.Lineage[len(task.Lineage)-1]
			lineage = trace.Runtime == runtime.RuntimeTmux && strings.HasPrefix(trace.Place, "%") && len(task.Lineage) > 1 &&
				strings.HasPrefix(strings.Fields(last)[1], "tmux") && !slices.ContainsFunc(task.Lineage, backendsRoleInitLine)
		} else {
			slot := backendsSlot(claim.Token(trace.Claim))
			lineage = trace.Runtime == runtime.RuntimeSandbox && len(task.Lineage) > 1 &&
				strings.HasPrefix(task.Lineage[len(task.Lineage)-1], "1 ") &&
				slices.ContainsFunc(task.Lineage, func(line string) bool {
					return backendsRoleInitLine(line) && strings.Contains(line, " --role "+slot+" ")
				}) &&
				!slices.ContainsFunc(task.Lineage, func(line string) bool { return strings.Contains(line, "tmux") })
		}
		if !lineage {
			fail("backends: %s lineage: runtime %q place %q claim %s lineage %q", label, trace.Runtime, trace.Place, trace.Claim, task.Lineage)
		}
		if task.Cwd != trace.Assigned {
			fail("backends: %s cwd: process %d runs in %q, want its assigned task copy %s (%s)", label, task.ReadPID, task.Cwd, trace.Assigned, task.Unread)
		}
		if task.Revision != receipt.Revision || task.Final != backendsFinalText || task.Dirty != backendsAbsent {
			fail("backends: %s revision: process %d is at %q with %s %q and %s %q; want %s with the final file and no shared work",
				label, task.ReadPID, task.Revision, backendsFinalFile, task.Final, backendsDirtyFile, task.Dirty, receipt.Revision)
		}
	}
	before, after := trace.SharedBefore, trace.SharedAfter
	if before.Head == "" || before.Head == receipt.Base || before.InOrigin || before.Dirty != backendsDirtyText || after != before {
		fail("backends: %s retained work: before %+v, after %+v; want the same unpushed commit on top of %s and the dirty file kept", label, before, after, receipt.Base)
	}
	failed := trace.Failed
	kept := trace.Task == nil || trace.TaskAfter != nil && trace.TaskAfter.ReadPID == trace.Task.ReadPID &&
		trace.TaskAfter.Cwd == trace.Task.Cwd && trace.TaskAfter.Revision == trace.Task.Revision
	if !failed.Mismatch || failed.Process || failed.Dir || !kept {
		fail("backends: %s failed checkout: %+v, the task process before %+v and after %+v; want a refused checkout of %s, no process, no copy and the task process kept",
			label, failed, trace.Task, trace.TaskAfter, failed.Revision)
	}
	if !trace.FirstAlive || trace.FirstBefore.Process != trace.FirstAfter.Process || trace.FirstAfter.Progress <= trace.FirstBefore.Progress {
		fail("backends: %s first worker: before %+v, after %+v, alive %t; want the same live process still writing", label, trace.FirstBefore, trace.FirstAfter, trace.FirstAlive)
	}
}

func backendsRoleInitLine(line string) bool {
	return strings.Contains(line, " launcher role-init ")
}
