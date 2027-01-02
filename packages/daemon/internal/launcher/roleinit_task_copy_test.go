//go:build linux

package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func init() {
	mainHelpers[taskCopyHelperEnv] = runTaskCopyHelper
}

const taskCopyHelperEnv = "LAUNCHER_TASK_COPY_HELPER"

func runTaskCopyHelper() {
	if err := privateMounts(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := mountProc("/proc"); err != nil {
		fmt.Fprintln(os.Stderr, "mount the role's own /proc:", err)
		os.Exit(1)
	}
	if err := roleWorkspace(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if selected := os.Getenv("LEGION_WORKSPACE"); selected != dir {
		fmt.Fprintf(os.Stderr, "LEGION_WORKSPACE names %s, role starts in %s\n", selected, dir)
		os.Exit(1)
	}
	if body := os.Getenv(taskCopyHelperEnv); body != "-" {
		if err := os.WriteFile("same.txt", []byte(body), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Println("cwd=" + dir)
}

type taskCopyPod struct {
	t       *testing.T
	layout  *fixturegit.IssueLayout
	issue   workspace.Workspace
	path    string
	headA   string
	headB   string
	nameA   string
	nameB   string
	copyA   workspace.Workspace
	copyB   workspace.Workspace
	issueID string
}

type taskCopyScratch struct{ *testing.T }

func (s taskCopyScratch) TempDir() string { return namespaceScratch(s.T, "") }

func newTaskCopyPod(t *testing.T) *taskCopyPod {
	t.Helper()
	requireRoleNamespaces(t)
	const issue = "ACME-1"
	layout := fixturegit.NewIssueLayout(taskCopyScratch{t}, claim.IssueBranch(issue), strings.ToLower(issue))
	headA := layout.Push(layout.Commit("main", map[string]string{"a.txt": "A\n"}, "start A"), "source-a")
	headB := layout.Push(layout.Commit("main", map[string]string{"b.txt": "B\n"}, "start B"), "source-b")
	layout.Do(layout.Clone, "git", "fetch", "--quiet", "origin")
	located, err := workspace.Location(filepath.Join(layout.Root, "state"), ghrepo.MustParse("acme/widgets"), issue)
	if err != nil {
		t.Fatal(err)
	}
	if located.Dir != layout.Issue {
		t.Fatalf("the fixture's issue copy %s is not the one Location names, %s", layout.Issue, located.Dir)
	}
	p := &taskCopyPod{t: t, layout: layout, issue: located, headA: headA, headB: headB, issueID: issue,
		nameA: workspace.NativeTaskWorktree(issue, issue+"/a"), nameB: workspace.NativeTaskWorktree(issue, issue+"/b")}
	if p.copyA, err = workspace.TaskLocation(located, p.nameA); err != nil {
		t.Fatal(err)
	}
	if p.copyB, err = workspace.TaskLocation(located, p.nameB); err != nil {
		t.Fatal(err)
	}
	p.path = strings.Join([]string{filepath.Join(layout.Root, "bin"), filepath.Dir(fixturegit.CompiledGit(t)), os.Getenv("PATH")}, string(os.PathListSeparator))
	return p
}

// start runs the role's setup for a task. An empty name starts a task in the shared copy.
func (p *taskCopyPod) start(name, revision, body string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	attr, err := roleNamespaceAttr(false)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithDeadline(p.t.Context(), reentryEnd(p.t))
	defer cancel()
	cmd := exec.CommandContext(ctx, self)
	cmd.SysProcAttr = attr
	cmd.Env = append(os.Environ(), "PATH="+p.path, "HOME="+filepath.Join(p.layout.Root, "home"), taskCopyHelperEnv+"="+body,
		"LEGION_WORKSPACE="+p.issue.Dir, "LEGION_ISSUE="+p.issueID, workspace.TaskDefaultBranchVariable+"=main")
	if name != "" {
		cmd.Env = append(cmd.Env, workspace.TaskWorktreeNameVariable+"="+name, workspace.TaskWorktreeHeadVariable+"="+revision)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("the role setup ended with %v: %s", err, out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if dir, ok := strings.CutPrefix(line, "cwd="); ok {
			return dir, nil
		}
	}
	return "", fmt.Errorf("the role setup printed no directory: %s", out)
}

func (p *taskCopyPod) file(dir, name string) string {
	p.t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, name))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		p.t.Fatal(err)
	}
	return string(body)
}

// Two tasks of one issue that each ask for a working copy of their own start in the same pod at the
// same time and write the same file name; each copy keeps its own content at its own revision, and
// the issue's shared copy keeps neither.
func TestTwoTaskCopiesInOnePodKeepTheirOwnFiles(t *testing.T) {
	t.Parallel()
	p := newTaskCopyPod(t)
	sharedHead := p.layout.Do(p.issue.Dir, "git", "rev-parse", "HEAD")
	var wg sync.WaitGroup
	dirs, errs := make([]string, 2), make([]error, 2)
	for i, task := range []struct{ name, revision, body string }{{p.nameA, p.headA, "task A\n"}, {p.nameB, p.headB, "task B\n"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dirs[i], errs[i] = p.start(task.name, task.revision, task.body)
		}()
	}
	wg.Wait()
	for i, want := range []workspace.Workspace{p.copyA, p.copyB} {
		if errs[i] != nil || dirs[i] != want.Dir {
			t.Fatalf("task %d started in %q (%v), want its own copy %s; the shared copy is %s", i, dirs[i], errs[i], want.Dir, p.issue.Dir)
		}
	}
	if a, b := p.file(p.copyA.Dir, "same.txt"), p.file(p.copyB.Dir, "same.txt"); a != "task A\n" || b != "task B\n" {
		t.Fatalf("same.txt holds %q in A's copy and %q in B's, want each task's own", a, b)
	}
	if p.file(p.copyA.Dir, "a.txt") != "A\n" || p.file(p.copyA.Dir, "b.txt") != "" ||
		p.file(p.copyB.Dir, "b.txt") != "B\n" || p.file(p.copyB.Dir, "a.txt") != "" {
		t.Fatal("a task's copy is not at its own revision")
	}
	if got := p.file(p.issue.Dir, "same.txt"); got != "" {
		t.Fatalf("the shared copy holds same.txt %q, want none", got)
	}
	if head := p.layout.Do(p.issue.Dir, "git", "rev-parse", "HEAD"); head != sharedHead {
		t.Fatalf("the shared copy moved from %s to %s", sharedHead, head)
	}
}

// A task's start after a restart opens the copy it had: its unpushed commit and its unsaved file stay,
// at no reset to the requested revision.
func TestARestartedTaskKeepsItsCopysUnpushedWork(t *testing.T) {
	t.Parallel()
	p := newTaskCopyPod(t)
	if dir, err := p.start(p.nameA, p.headA, "task A\n"); err != nil || dir != p.copyA.Dir {
		t.Fatalf("the first start was in %q (%v), want %s", dir, err, p.copyA.Dir)
	}
	if err := os.WriteFile(filepath.Join(p.copyA.Dir, "unpushed.txt"), []byte("unpushed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.layout.Do(p.copyA.Dir, "jj", "commit", "-m", "unpushed work")
	unpushed := p.layout.Do(p.copyA.Dir, "jj", "log", "--no-graph", "-r", "@-", "-T", "commit_id")
	if unpushed == "" {
		t.Fatal("the first start left no unpushed commit to preserve")
	}
	if err := os.WriteFile(filepath.Join(p.copyA.Dir, "unsaved.txt"), []byte("unsaved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dir, err := p.start(p.nameA, p.headA, "-"); err != nil || dir != p.copyA.Dir {
		t.Fatalf("the restarted task started in %q (%v), want its copy %s", dir, err, p.copyA.Dir)
	}
	for name, want := range map[string]string{"same.txt": "task A\n", "unpushed.txt": "unpushed\n", "unsaved.txt": "unsaved\n"} {
		if got := p.file(p.copyA.Dir, name); got != want {
			t.Errorf("after the restart %s holds %q, want %q", name, got, want)
		}
	}
	if kept := p.layout.Do(p.copyA.Dir, "jj", "log", "--no-graph", "-r", `::@ & `+unpushed, "-T", "commit_id"); kept != unpushed {
		t.Fatalf("after the restart, the working copy's ancestry has commit %q, want %s", kept, unpushed)
	}
}

// A task with no copy of its own starts in the issue's shared copy and changes nothing there.
func TestASharedTaskStartsInTheSharedCopy(t *testing.T) {
	t.Parallel()
	p := newTaskCopyPod(t)
	if err := os.WriteFile(filepath.Join(p.issue.Dir, "base.txt"), []byte("unsaved shared edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	head := p.layout.Do(p.issue.Dir, "git", "rev-parse", "HEAD")
	if dir, err := p.start("", "", "-"); err != nil || dir != p.issue.Dir {
		t.Fatalf("the shared task started in %q (%v), want the shared copy %s", dir, err, p.issue.Dir)
	}
	if got := p.file(p.issue.Dir, "base.txt"); got != "unsaved shared edit\n" {
		t.Fatalf("the shared copy's unsaved edit is %q after the start", got)
	}
	if now := p.layout.Do(p.issue.Dir, "git", "rev-parse", "HEAD"); now != head {
		t.Fatalf("the shared copy moved from %s to %s", head, now)
	}
	entries, err := os.ReadDir(filepath.Dir(p.issue.Dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(p.issue.Dir)+".") {
			t.Fatalf("the shared task made the task copy %s", entry.Name())
		}
	}
}

func newTaskCopyFleet(t *testing.T, role string) *fleet {
	t.Helper()
	f := newFleetDialedIn(t, Config{StopGrace: waitBound(t)}, namespaceScratch(t, ""), role)
	f.role(role).acknowledge()
	return f
}

func TestASandboxTaskReceivesOnlyItsOwnWorkspaceRecoveryNotice(t *testing.T) {
	t.Parallel()
	p := newTaskCopyPod(t)
	if dir, err := p.start(p.nameA, p.headA, "-"); err != nil || dir != p.copyA.Dir {
		t.Fatalf("the assigned checkout opened in %q (%v), want %s", dir, err, p.copyA.Dir)
	}
	issueHead := p.layout.Head(claim.IssueBranch(p.issueID))
	for _, record := range []struct{ dir, commit string }{{p.issue.Dir, issueHead}, {p.copyA.Dir, p.headA}} {
		path := filepath.Join(record.dir, ".jj", "legion-stale-recovery-"+record.commit)
		if err := os.WriteFile(path, []byte(record.commit+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	const role, generation = "tester", 1
	const original = "Read the assigned files.\nKeep the existing edits."
	f := newTaskCopyFleet(t, role)
	conn := f.role(role)
	promptFile := filepath.Join(generationDir(filepath.Join(f.fixed, RolePrivateDir), generation), runtime.SystemPromptFile)
	start := conn.start(shimwire.LauncherStart{
		ID: "start-assigned", Generation: generation,
		Argv: []string{"/bin/sh", "-ec", `pwd -P > /tmp/checkout; /bin/cat "$2" > /tmp/prompt`,
			"capture-role-prompt", "--append-system-prompt", promptFile},
		Env: []string{
			"PATH=" + p.path, "HOME=" + filepath.Join(p.layout.Root, "home"),
			"LEGION_ISSUE=" + p.issueID, "LEGION_WORKSPACE=" + p.issue.Dir,
			workspace.TaskDefaultBranchVariable + "=main",
			workspace.TaskWorktreeNameVariable + "=" + p.nameA,
			workspace.TaskWorktreeHeadVariable + "=" + p.headA,
		},
		Files: map[string]string{runtime.SystemPromptFile: original},
	})
	if !start.OK {
		t.Fatalf("start of the assigned task = %+v; launcher's log: %s", start, f.stderr.String())
	}
	if exit := conn.awaitExit(generation); exit.Code != 0 || exit.Signal != "" {
		t.Fatalf("the assigned role exited as %+v; launcher's log: %s", exit, f.stderr.String())
	}
	if got := f.roleFile(f.roleTmp(role, "checkout")); got != p.copyA.Dir+"\n" {
		t.Fatalf("the role started in %q, want the assigned checkout %s", got, p.copyA.Dir)
	}
	got := f.roleFile(f.roleTmp(role, "prompt"))
	if !strings.HasPrefix(got, original+"\n\n") ||
		strings.Count(got, "jj diff -r ") != 1 ||
		!strings.Contains(got, "jj diff -r "+p.headA) ||
		!strings.Contains(got, p.copyA.Dir) ||
		strings.Contains(got, issueHead) {
		t.Fatalf("the role's prompt = %q, want the original prompt and only the recovery notice for task checkout %s at %s (issue checkout has %s)",
			got, p.copyA.Dir, p.headA, issueHead)
	}
}

func TestASandboxTaskFindsALateWriteInItsRecoveryArchive(t *testing.T) {
	t.Parallel()
	p := newTaskCopyPod(t)
	if dir, err := p.start(p.nameA, p.headA, "-"); err != nil || dir != p.copyA.Dir {
		t.Fatalf("the assigned checkout opened in %q (%v), want %s", dir, err, p.copyA.Dir)
	}
	held := fixturegit.NewDisplacedFile(t, p.copyA.Dir)
	if notices, err := workspace.RecoveryNotices(p.copyA.Dir, p.issueID); err != nil || len(notices) != 0 {
		t.Fatalf("the fixture should start with a matching archived preimage, got %q (%v)", notices, err)
	}
	issueHead := p.layout.Head(claim.IssueBranch(p.issueID))
	if err := os.WriteFile(filepath.Join(p.issue.Dir, ".jj", "legion-stale-recovery-"+issueHead), []byte(issueHead+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const role, generation = "tester", 1
	const original = "Read the assigned files."
	f := newTaskCopyFleet(t, role)
	conn := f.role(role)
	promptFile := filepath.Join(generationDir(filepath.Join(f.fixed, RolePrivateDir), generation), runtime.SystemPromptFile)
	reader, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := conn.start(shimwire.LauncherStart{
		ID: "start-assigned", Generation: generation,
		Argv: []string{"/bin/sh", "-ec", fixturegit.ObserveRecoveryPrompt + `observe_recovery_prompt "$@"`,
			"capture-role-prompt", held.Exchange, reader, "--append-system-prompt", promptFile},
		Env: []string{
			"PATH=" + p.path, "HOME=" + filepath.Join(p.layout.Root, "home"),
			"LEGION_ISSUE=" + p.issueID, "LEGION_WORKSPACE=" + p.issue.Dir,
			workspace.TaskDefaultBranchVariable + "=main",
			workspace.TaskWorktreeNameVariable + "=" + p.nameA,
			workspace.TaskWorktreeHeadVariable + "=" + p.headA,
		},
		Files: map[string]string{runtime.SystemPromptFile: original},
	})
	if !start.OK {
		t.Fatalf("start of the assigned task = %+v; launcher's log: %s", start, f.stderr.String())
	}
	held.WriteBeforePrompt()
	if exit := conn.awaitExit(generation); exit.Code != 0 || exit.Signal != "" {
		t.Fatalf("the assigned role exited as %+v; launcher's log: %s", exit, f.stderr.String())
	}
	if got := held.CheckPrompt(original); strings.Contains(got, issueHead) {
		t.Fatalf("the assigned role's prompt included the issue checkout's recovery commit %s: %q", issueHead, got)
	}
}

func (p *taskCopyPod) agent(cfg Config) (*agentLive, shimwire.LauncherStart) {
	p.t.Helper()
	a := newNamespacedAgentLiveOf(p.t, cfg)
	order := a.order("a", 1)
	order.Agent.Issue = p.issueID
	order.Agent.Directory = p.issue.Dir
	order.Files = map[string]string{runtime.SystemPromptFile: "Read the assigned files."}
	order.Agent.RoleTextFile = filepath.Join(generationDir(a.roleView, 1), runtime.SystemPromptFile)
	order.Env = append(order.Env,
		"PATH="+p.path, "LEGION_ISSUE="+p.issueID, "LEGION_WORKSPACE="+p.issue.Dir,
		"XDG_CACHE_HOME="+filepath.Join(a.state, "cache"),
		workspace.TaskDefaultBranchVariable+"=main", workspace.TaskWorktreeNameVariable+"="+p.nameA,
		workspace.TaskWorktreeHeadVariable+"="+p.headA)
	order.Argv = append([]string{"/bin/sh", "-ec",
		`tee "$XDG_STATE_HOME/requests" | "$@"`, "capture-agent-input"}, order.Argv...)
	return a, order
}

func readTaskCopyAgentSession(t *testing.T, a *agentLive, method string) (string, string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(a.state, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(body)) {
		var request struct {
			Method string
			Params struct {
				Cwd  string
				Meta struct {
					SystemPrompt struct{ Append string }
				} `json:"_meta"`
			}
		}
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatal(err)
		}
		if request.Method == method {
			return request.Params.Cwd, request.Params.Meta.SystemPrompt.Append
		}
	}
	t.Fatalf("the started adapter received no %s request", method)
	return "", ""
}

type publishArchiveOnStart struct {
	agentrun.Host
	staged, record string
}

func (h publishArchiveOnStart) Start(ctx context.Context, cmd agentrun.Command) (agentrun.Process, error) {
	if err := os.Rename(h.staged, h.record); err != nil {
		return nil, err
	}
	return h.Host.Start(ctx, cmd)
}

func TestASandboxACPTaskReadsRecoveryRecordedAtProgramStart(t *testing.T) {
	t.Parallel()
	p := newTaskCopyPod(t)
	if _, err := p.start(p.nameA, p.headA, "-"); err != nil {
		t.Fatal(err)
	}
	fixturegit.NewDisplacedFile(t, p.copyA.Dir)
	records, err := filepath.Glob(filepath.Join(p.copyA.Dir, ".jj", "legion-stale-archive-*"))
	if err != nil || len(records) != 1 {
		t.Fatalf("archive record fixture: %v (%v)", records, err)
	}
	staged := filepath.Join(filepath.Dir(records[0]), "late-archive-fixture")
	if err := os.Rename(records[0], staged); err != nil {
		t.Fatal(err)
	}
	if notices, err := workspace.RecoveryPromptNotices(p.copyA.Dir, p.issueID); err != nil || len(notices) != 0 {
		t.Fatalf("recovery records before the agent's start = %q (%v), want none", notices, err)
	}

	startedHost := make(chan *agentHost, 1)
	a, order := p.agent(Config{runAgent: func(ctx context.Context, settings agentrun.Settings, program agentrun.Program,
		host agentrun.Host, daemon agentrun.Daemon, dispatch agentrun.Dispatch) error {
		startedHost <- host.(*agentHost)
		return agentrun.Run(ctx, settings, program, publishArchiveOnStart{Host: host, staged: staged, record: records[0]}, daemon, dispatch)
	}})
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("start of the ACP task: %s\n%s", result.Error, a.log.String())
	}
	a.conversation(t)
	_, prompt := readTaskCopyAgentSession(t, a, "session/new")
	archive, err := os.ReadFile(records[0])
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(p.copyA.Dir, ".jj", strings.TrimSpace(string(archive)), "removed")
	if !strings.Contains(prompt, "Read the assigned files.") || strings.Count(prompt, want) != 1 {
		t.Fatalf("the adapter's system prompt = %q, want the role instructions and one notice naming %s", prompt, want)
	}

	host := <-startedHost
	var out, said bytes.Buffer
	oldAssignment := mergeEnv(order.Env, []string{workspace.TaskWorktreeHeadVariable + "=invalid-revision"})
	if err := host.m.Beside(t.Context(), roleCommand{Argv: []string{"/bin/pwd"},
		Env: oldAssignment, Generation: order.Generation, Stdout: &out, Stderr: &said}); err != nil {
		t.Fatalf("the command beside the started adapter reopened the assignment: %v\n%s", err, &said)
	}
	if directory := strings.TrimSpace(out.String()); directory != p.copyA.Dir {
		t.Errorf("the command beside the started adapter used %q, want %s", directory, p.copyA.Dir)
	}
}

func TestASandboxACPTaskOpensAndResumesInItsOwnWorkingCopy(t *testing.T) {
	t.Parallel()
	p := newTaskCopyPod(t)
	a, order := p.agent(Config{})
	for i, method := range []string{"session/new", "session/load"} {
		order.ID = method
		order.Generation = uint64(i + 1)
		order.Agent.RoleTextFile = filepath.Join(generationDir(a.roleView, order.Generation), runtime.SystemPromptFile)
		if result := a.conn.start(order); !result.OK {
			t.Fatalf("%s start of the ACP task: %s\n%s", method, result.Error, a.log.String())
		}
		conversation := a.conversation(t)
		if cwd, _ := readTaskCopyAgentSession(t, a, method); cwd != p.copyA.Dir {
			t.Errorf("%s working directory = %q, want %s", method, cwd, p.copyA.Dir)
		}
		if method == "session/new" {
			if answer, ok := a.prompt(t, order.Generation, conversation, "Remember the assigned working copy").(launcherwire.TurnStarted); !ok {
				t.Fatalf("the adapter could not start a turn to save the conversation: %#v", answer)
			}
			a.turnEnd(t)
		}
		a.conn.stop(order.Generation)
		a.conn.awaitExit(order.Generation)
		order.Agent.Conversation = conversation
	}
}
