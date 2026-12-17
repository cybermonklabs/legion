package shim_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// shimWith runs a shim of the pod's issue with env added to its environment, and answers the
// daemon's end of its stream once the shim has said hello.
func (pod *taskPod) shimWith(t *testing.T, env ...string) *peer {
	t.Helper()
	_, daemon := pod.launch(t, nil, env...)
	p := daemon.accept(t)
	p.open(t)
	return p
}

// launch starts a shim of the pod's issue with env added to its environment and change applied to
// its configuration, and answers it with the daemon's side of its stream.
func (pod *taskPod) launch(t *testing.T, change func(*shim.Config), env ...string) (*running, *stub) {
	t.Helper()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(append(fixtureenv.Isolated(pod.home), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+pod.issue, "LEGION_ISSUE=INFRA-1", workspace.AgentEnv+"="+pod.user), env...)
	if change != nil {
		change(&cfg)
	}
	return run(t, cfg, newClock()), daemon
}

// savedAndLost is the pod's unsaved work saved, then its copies as a new pod's disk holds them. It
// answers the task's working copy and the save's result.
func (pod *taskPod) savedAndLost(t *testing.T) (task string, saved shimwire.WorkspaceWorkResult) {
	t.Helper()
	saving := pod.shimWith(t)
	task = pod.unsavedWork(t)
	if saved = pod.save(t, saving); !saved.OK {
		t.Fatalf("the save answered %#v", saved)
	}
	pod.freshCopies(t, task)
	return task, saved
}

// A launch restores a session's own saved copies alone. A save the release before made of a
// branch's shared copy, here the issue's, belongs to whichever session works that branch, so the
// launch leaves it for the `legion working-copy` of that branch (workspace.RestoreSaved), which
// only a session that works the branch runs; and nothing is restored into the issue's own
// workspace, which holds no file and in which no session works.
func TestARestoringLaunchLeavesASaveOfTheReleaseBeforeForItsBranchsWorkingCopy(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	pod.savedAndLost(t)
	own, err := workspace.CopyDir(pod.issue, "legion/INFRA-1", claim.Agent(pod.user))
	if err != nil {
		t.Fatal(err)
	}

	_, daemon := pod.launch(t, nil, shimwire.RestoreSavedWorkEnv+"=1")
	daemon.accept(t).open(t)
	if _, err := os.Stat(filepath.Join(own, "committed.txt")); err == nil {
		t.Fatalf("the launch put the shared copy's save into the session's copy %s, want it left for that branch's `legion working-copy`", own)
	}
	if _, err := os.Stat(filepath.Join(pod.issue, "committed.txt")); err == nil {
		t.Fatalf("the launch restored the shared copy's save into the issue's own workspace %s", pod.issue)
	}
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1 ") {
		t.Fatalf("the remote's saved refs after the launch are %q, want the shared copy's kept for its branch's `legion working-copy`", refs)
	}
}

// The restore is the launch's alone: a shim whose stream to the daemon drops and comes back makes
// and restores no working copy again, not even a task's copy its launch could not make, since the
// agent may already work beside it. That copy waits for its task's `legion working-copy`.
func TestARestoringLaunchRestoresOnceWhateverItsReconnects(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	task, _ := pod.savedAndLost(t)
	const branch = "refs/heads/legion/INFRA-1.d"
	remote := func(args ...string) string {
		return pod.git(t, filepath.Dir(pod.remote), append([]string{"--git-dir=" + pod.remote}, args...)...)
	}
	head := strings.TrimSpace(remote("rev-parse", branch))
	remote("update-ref", "-d", branch)
	sh, daemon := pod.launch(t, nil, shimwire.RestoreSavedWorkEnv+"=1")
	p := daemon.accept(t)
	p.open(t)
	remote("update-ref", branch, head)

	_ = p.conn.Close()
	sh.log.await(t, "reconnecting", 1)
	p = daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	p.send(t, shimwire.GetState{ID: "probe"})
	if raw := p.next(t).(shimwire.Response); raw.ID != "probe" {
		t.Fatalf("the probe was answered as %#v", raw)
	}
	if _, err := os.Stat(filepath.Join(task, "task.txt")); err == nil {
		t.Fatal("a reconnect made the task's copy again and restored it")
	}
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1.d.agent.tester ") {
		t.Fatalf("the remote's saved refs after a reconnect are %q, want the task copy's kept for its `legion working-copy`", refs)
	}
}

// The copies a launch makes again share the launch's restore budget, so a large repository cannot
// hold the agent past its registration deadline: a copy the budget does not reach is made and put
// back by its task's `legion working-copy`, and its saved branch waits on origin for it. The
// issue's own workspace is restored into by nothing.
func TestARestoringLaunchLeavesACopyPastItsBudgetToItsWorkingCopyCommand(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	task, _ := pod.savedAndLost(t)
	_, daemon := pod.launch(t, func(cfg *shim.Config) { cfg.RestoreBudget = time.Nanosecond }, shimwire.RestoreSavedWorkEnv+"=1")
	daemon.accept(t).open(t)

	if _, err := os.Stat(filepath.Join(pod.issue, "committed.txt")); err == nil {
		t.Fatal("the launch restored a save into the issue's own workspace")
	}
	if _, err := os.Stat(filepath.Join(task, "task.txt")); err == nil {
		t.Fatal("the task's copy was made again past the launch's restore budget")
	}
	refs := pod.savedRefs(t)
	for _, ref := range []string{"refs/heads/legion-saved/INFRA-1/infra-1 ", "refs/heads/legion-saved/INFRA-1/infra-1.d.agent.tester "} {
		if !strings.Contains(refs, ref) {
			t.Fatalf("the remote's saved refs are %q, want %s kept for its `legion working-copy`", refs, strings.TrimSpace(ref))
		}
	}
}

// save sends one workspace-work frame that asks for the save, and answers the shim's result.
func (pod *taskPod) save(t *testing.T, p *peer) shimwire.WorkspaceWorkResult {
	t.Helper()
	p.send(t, shimwire.WorkspaceWork{ID: "save-1", Issue: "INFRA-1", TimeoutMs: 120_000, Save: true})
	got, ok := p.next(t).(shimwire.WorkspaceWorkResult)
	if !ok || got.ID != "save-1" {
		t.Fatalf("the shim answered %#v, want the result of save-1", got)
	}
	return got
}

// savedRefs is each saved branch on the pod's remote, as "<ref> <commit>" lines.
func (pod *taskPod) savedRefs(t *testing.T) string {
	t.Helper()
	return pod.git(t, filepath.Dir(pod.remote), "--git-dir="+pod.remote, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/legion-saved")
}

// unsavedWork leaves the issue's own working copy holding a commit origin does not hold and an
// edit, and the working copy of task d, made as a role's `legion working-copy` makes it, holding
// an edit.
func (pod *taskPod) unsavedWork(t *testing.T) string {
	t.Helper()
	task := pod.taskCopy(t, "legion/INFRA-1.d")
	for dir, name := range map[string]string{pod.issue: "committed.txt", task: "task.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pod.jj(t, pod.issue, "commit", "-R", pod.issue, "-m", "unpushed work")
	if err := os.WriteFile(filepath.Join(pod.issue, "edit.txt"), []byte("edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return task
}

// freshCopies puts the issue's own working copy on a new commit at its branch, which leaves its
// work beside it, and removes the session's working copy of the task, as a new pod's disk holds
// them.
func (pod *taskPod) freshCopies(t *testing.T, task string) {
	t.Helper()
	pod.jj(t, pod.issue, "new", "-R", pod.issue, "legion/INFRA-1@origin")
	pod.jj(t, pod.issue, "workspace", "forget", "-R", pod.issue, filepath.Base(task))
	if err := os.RemoveAll(task); err != nil {
		t.Fatal(err)
	}
}

// The save a move to backlog asks of a role's shim pushes each working copy's unsaved work to
// origin under the issue's saved refs, and the answer names each ref at the commit it holds.
func TestAWorkspaceSaveFramePushesEachWorkingCopysUnsavedWork(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	p := pod.shimWith(t)
	task := pod.unsavedWork(t)

	got := pod.save(t, p)
	if err := got.Validate(); err != nil || !got.OK || !got.Save {
		t.Fatalf("the save answered %#v (%v), want a save that succeeded", got, err)
	}
	own := pod.jj(t, pod.issue, "log", "-R", pod.issue, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
	taskHead := pod.jj(t, task, "log", "-R", task, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
	want := []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/INFRA-1/infra-1", Commit: own}, {Ref: "refs/heads/legion-saved/INFRA-1/infra-1.d.agent.tester", Commit: taskHead}}
	if len(got.Saved) != 2 || got.Saved[0] != want[0] || got.Saved[1] != want[1] {
		t.Fatalf("the save named %+v, want %+v", got.Saved, want)
	}
	if refs := pod.savedRefs(t); refs != want[0].Ref+" "+own+"\n"+want[1].Ref+" "+taskHead {
		t.Fatalf("the remote's saved refs are\n%s", refs)
	}
}

// A launch that asks for the restore puts each working copy of its session back on its saved work
// before its agent starts: a role that resumes mid-task must not work on a copy without its work.
// The session's copy of a task's branch is made again on that branch, then put back. The save of
// the issue's shared copy, which the release before made, stays on origin for the `legion
// working-copy` of the issue's branch (TestARestoringLaunchLeavesASaveOfTheReleaseBeforeForItsBranchsWorkingCopy).
func TestARestoringLaunchPutsEachCopyBackBeforeItsAgentStarts(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	saving := pod.shimWith(t)
	task := pod.unsavedWork(t)
	if got := pod.save(t, saving); !got.OK {
		t.Fatalf("the save answered %#v", got)
	}
	pod.freshCopies(t, task)

	pod.shimWith(t, shimwire.RestoreSavedWorkEnv+"=1")
	if _, err := os.Stat(filepath.Join(task, "task.txt")); err != nil {
		t.Fatalf("the session's copy of task d at launch lacks its saved task.txt: %v", err)
	}
	if refs := pod.savedRefs(t); !strings.HasPrefix(refs, "refs/heads/legion-saved/INFRA-1/infra-1 ") || strings.Contains(refs, "infra-1.d.agent.tester") {
		t.Fatalf("the remote's saved refs after the launch are %q, want the issue's shared copy's alone, the session's own deleted", refs)
	}
}

// A launch that does not ask for the restore leaves the saved work on origin and makes no task
// copy.
func TestALaunchThatAsksNoRestoreLeavesTheSavedWork(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	saving := pod.shimWith(t)
	task := pod.unsavedWork(t)
	if got := pod.save(t, saving); !got.OK {
		t.Fatalf("the save answered %#v", got)
	}
	pod.freshCopies(t, task)

	pod.shimWith(t)
	if _, err := os.Stat(filepath.Join(task, "task.txt")); err == nil {
		t.Fatal("the task's copy holds its saved edit with no restore asked for")
	}
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1.d.agent.tester ") {
		t.Fatalf("the remote's saved refs are %q, want the task's kept", refs)
	}
}

// A tmux pane's shim (Config.RemoveOwnCopies) removes its session's working copies once its agent
// has exited, each that holds nothing origin does not hold: the session's copy of the issue's
// branch, which stands where provisioning left it, goes, and its copy of task d, which holds an edit
// no push carried, stays for the session's next launch, with its edit.
func TestAPanesShimRemovesItsSessionsPushedCopiesWhenItsAgentEnds(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	own := pod.taskCopy(t, "legion/INFRA-1")
	task := pod.taskCopy(t, "legion/INFRA-1.d")
	if err := os.WriteFile(filepath.Join(task, "unpushed.txt"), []byte("work no push carried\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh, daemon := pod.launch(t, func(cfg *shim.Config) { cfg.RemoveOwnCopies = true })
	p := daemon.accept(t)
	p.open(t)

	p.send(t, shimwire.Shutdown{})
	sh.wait(t)

	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatalf("the session's copy %s of the issue's branch after its agent ended = %v, want it removed: it held nothing unpushed", own, err)
	}
	if body, err := os.ReadFile(filepath.Join(task, "unpushed.txt")); err != nil || string(body) != "work no push carried\n" {
		t.Fatalf("the session's copy %s of task d holds unpushed.txt as %q, %v after its agent ended; want it kept with its edit", task, body, err)
	}
}

// A pane's shim holds its agent session's lease while its agent runs, so the removal of the
// generation before of the same agent, which runs at that generation's end, keeps the copies this
// session makes or uses: a removal while the agent runs removes nothing, and says why.
func TestAPanesShimKeepsItsCopiesFromARemovalWhileItsAgentRuns(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	own := pod.taskCopy(t, "legion/INFRA-1")
	sh, daemon := pod.launch(t, func(cfg *shim.Config) { cfg.RemoveOwnCopies = true })
	p := daemon.accept(t)
	p.open(t)

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	run := workspace.NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": git, "jj": jj})
	var logged []string
	removed, err := workspace.RemoveSessionCopies(context.Background(), run, pod.issue, "INFRA-1", claim.Agent(pod.user), func(line string) { logged = append(logged, line) })
	if err != nil || len(removed) != 0 {
		t.Fatalf("a removal while the agent runs removed %q (%v), want nothing: the shim holds its session's lease", removed, err)
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatalf("the session's copy %s after a removal while its agent runs: %v, want it kept", own, err)
	}
	if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "holds the lease") }) {
		t.Fatalf("the removal logged %q, want a line saying a later session holds the lease", logged)
	}
	p.send(t, shimwire.Shutdown{})
	sh.wait(t)
}

// A pane's shim whose LEGION_WORKSPACE is no issue's workspace, or one whose directory is not
// there, has no working copies and no lease to hold on them: it starts its agent, says why it holds
// no lease, and removes nothing when the agent ends.
func TestAPanesShimWithNoIssueWorkspaceStartsItsAgent(t *testing.T) {
	for name, dir := range map[string]string{
		"no issue's workspace":         t.TempDir(),
		"an issue workspace not there": filepath.Join(t.TempDir(), "state", "workspaces", "acme", "widgets", "infra-1"),
	} {
		t.Run(name, func(t *testing.T) {
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t)
			cfg := config(t, path, child)
			cfg.Env = append(cfg.Env, "LEGION_WORKSPACE="+dir, "LEGION_ISSUE=INFRA-1", workspace.AgentEnv+"=tester")
			cfg.RemoveOwnCopies = true
			sh := run(t, cfg, newClock())
			p := daemon.accept(t)
			p.open(t)
			p.send(t, shimwire.Shutdown{})
			sh.wait(t)
		})
	}
}

// noFile leaves the pod's issue workspace as this release's provisioning leaves it: on a new
// commit at the issue's branch, whose tree holds f.txt, with the one sparse pattern `.git`, so it
// holds no file of that tree.
func (pod *taskPod) noFile(t *testing.T) {
	t.Helper()
	pod.jj(t, pod.issue, "new", "-R", pod.issue, "legion/INFRA-1@origin")
	if _, err := os.Stat(filepath.Join(pod.issue, "f.txt")); err != nil {
		t.Fatalf("fixture: the issue's workspace %s on its branch lacks the branch's f.txt: %v", pod.issue, err)
	}
	pod.jj(t, pod.issue, "sparse", "set", "-R", pod.issue, "--clear", "--add", ".git")
	if _, err := os.Stat(filepath.Join(pod.issue, "f.txt")); err == nil {
		t.Fatalf("fixture: the issue's workspace %s holds f.txt under the pattern .git, want no file", pod.issue)
	}
}

// patterns is the sparse patterns of the pod's issue workspace, one per line.
func (pod *taskPod) patterns(t *testing.T) string {
	t.Helper()
	return pod.jj(t, pod.issue, "sparse", "list", "-R", pod.issue, "--ignore-working-copy", "--color=never")
}

// A daemon of the release before, after a rollback, launches roles into the pods this release made,
// which keep this image, and names no agent session to them: its roles work in the issue's
// workspace, which this release provisioned with no file, and its task of the issue's own branch
// names no `legion working-copy`. The launch checks that workspace out whole before its agent
// starts, and a launch whose checkout fails ends with the failure, its agent not started. A launch
// of this release names its agent session and leaves the workspace as provisioning made it.
func TestALaunchOfTheReleaseBeforeChecksTheIssuesWorkspaceOutWhole(t *testing.T) {
	testbin.RequireJJFilters(t)
	t.Run("a launch of the release before, which names no agent", func(t *testing.T) {
		pod := newTaskPod(t)
		pod.noFile(t)
		pod.shimWith(t, workspace.AgentEnv+"=")
		if body, err := os.ReadFile(filepath.Join(pod.issue, "f.txt")); err != nil || string(body) != "one\n" {
			t.Fatalf("the issue's workspace holds f.txt as %q, %v once the shim said hello; want the branch's file", body, err)
		}
		if got := pod.patterns(t); got != "." {
			t.Fatalf("the issue's workspace's patterns once the shim said hello = %q, want the whole tree, .", got)
		}
	})
	t.Run("a launch of this release, which names its agent", func(t *testing.T) {
		pod := newTaskPod(t)
		pod.noFile(t)
		pod.shimWith(t)
		if _, err := os.Stat(filepath.Join(pod.issue, "f.txt")); err == nil {
			t.Fatal("a launch that names its agent session checked the issue's workspace out")
		}
		if got := pod.patterns(t); got != ".git" {
			t.Fatalf("the issue's workspace's patterns after a launch that names its agent = %q, want .git as provisioning left them", got)
		}
	})
	t.Run("a launch of the release before whose checkout fails", func(t *testing.T) {
		pod := newTaskPod(t)
		pod.noFile(t)
		// The jj the shim finds on PATH is the pod's own wrapper (newTaskPod), which a jj that
		// refuses the checkout now stands in front of.
		jj, err := exec.LookPath("jj")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(jj, jj+"-wrapped"); err != nil {
			t.Fatal(err)
		}
		refusing := "#!/bin/sh\ncase \" $* \" in *' sparse reset '*) echo 'the checkout is refused' >&2; exit 1;; esac\nexec '" + jj + "-wrapped' \"$@\"\n"
		if err := testexec.WriteFile(jj, []byte(refusing), 0o700); err != nil {
			t.Fatal(err)
		}
		sh, _ := pod.launch(t, nil, workspace.AgentEnv+"=")
		// A launch that goes on to its agent runs until the test stops it, so the wait is bounded
		// well inside the test binary's deadline.
		if !testwait.Holds(2*time.Minute, testwait.Poll, sh.exited) {
			t.Fatalf("the launch whose checkout fails is still running after 2m; want it ended before its agent starts; log:\n%s", sh.log)
		}
		if sh.code != 1 || !strings.Contains(sh.err(), "check out the issue's workspace") || !strings.Contains(sh.err(), "the checkout is refused") {
			t.Fatalf("the launch whose checkout fails ended %d, %q; want exit 1 and the checkout's failure", sh.code, sh.err())
		}
		if strings.Contains(sh.log.String(), "spawned") {
			t.Fatalf("the launch whose checkout fails started its agent; log:\n%s", sh.log)
		}
	})
}

// savedBeforeRollback is the pod's work as a launch of the release before saved it, then lost, as
// a pod this release provisioned holds it: the issue's workspace held a commit and an edit, a
// shared copy of task d (as that release made it) an edit, and this release's session copy of task
// b.2 an edit; each was saved, the two copies are gone, and the issue's workspace stands on a new
// commit at its branch, which leaves its work beside it, with no file. It answers the shared
// copy's directory and the session copy's.
func (pod *taskPod) savedBeforeRollback(t *testing.T) (shared, session string) {
	t.Helper()
	saving := pod.shimWith(t, workspace.AgentEnv+"=")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	run := workspace.NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": git, "jj": jj})
	made, _, err := workspace.ProvisionShared(context.Background(), context.Background(), run, pod.issue, "legion/INFRA-1.d", func(string) {})
	if err != nil {
		t.Fatalf("make the shared copy of task d: %v", err)
	}
	shared, session = made.Dir, pod.taskCopy(t, "legion/INFRA-1.b.2")
	for dir, name := range map[string]string{pod.issue: "committed.txt", shared: "task.txt", session: "session.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pod.jj(t, pod.issue, "commit", "-R", pod.issue, "-m", "unpushed work")
	if err := os.WriteFile(filepath.Join(pod.issue, "edit.txt"), []byte("edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := pod.save(t, saving); !got.OK || len(got.Saved) != 3 {
		t.Fatalf("the save answered %#v, want the issue's workspace, the shared copy and the session's copy saved", got)
	}
	for _, dir := range []string{shared, session} {
		pod.jj(t, pod.issue, "workspace", "forget", "-R", pod.issue, filepath.Base(dir))
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	pod.noFile(t)
	return shared, session
}

// A launch of the release before that asks for the restore puts back the saves that release made,
// as its own launch did, before its agent starts: the issue's workspace, checked out whole first,
// and each shared copy of a task's branch, <key>.<part>, made again beside it. The save of a
// session's copy, which this release made before the rollback, waits on origin for a launch of
// that session.
func TestARestoringLaunchOfTheReleaseBeforePutsTheSharedCopiesBack(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	shared, session := pod.savedBeforeRollback(t)

	pod.shimWith(t, workspace.AgentEnv+"=", shimwire.RestoreSavedWorkEnv+"=1")
	for _, file := range []string{filepath.Join(pod.issue, "committed.txt"), filepath.Join(pod.issue, "edit.txt"), filepath.Join(shared, "task.txt")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("after the launch of the release before, %s is not back: %v", file, err)
		}
	}
	if _, err := os.Stat(session); err == nil {
		t.Fatalf("the launch of the release before made the session's copy %s again, want its save left for a launch of that session", session)
	}
	if refs := pod.savedRefs(t); refs == "" || strings.Count(refs, "\n") != 0 || !strings.HasPrefix(refs, "refs/heads/legion-saved/INFRA-1/infra-1.b.2.agent.tester ") {
		t.Fatalf("the remote's saved refs after the launch are %q, want the session copy's alone", refs)
	}
}

// A launch of the release before that cannot put the issue's workspace back on its save ends with
// the restore's failure before its agent starts, as that release's launch did: here the workspace
// holds a commit of its own, a described one, so the restore refuses rather than move it, and the
// save stays on origin.
func TestARestoringLaunchOfTheReleaseBeforeFailsWhereTheIssuesWorkspaceCannotComeBack(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	pod.savedBeforeRollback(t)
	pod.jj(t, pod.issue, "describe", "-R", pod.issue, "-m", "work of its own")

	sh, _ := pod.launch(t, nil, workspace.AgentEnv+"=", shimwire.RestoreSavedWorkEnv+"=1")
	// A launch that goes on to its agent runs until the test stops it, so the wait is bounded
	// well inside the test binary's deadline.
	if !testwait.Holds(2*time.Minute, testwait.Poll, sh.exited) {
		t.Fatalf("the launch whose restore of the issue's workspace fails is still running after 2m; want it ended before its agent starts; log:\n%s", sh.log)
	}
	if sh.code != 1 || !strings.Contains(sh.err(), "restore the saved work of "+pod.issue) {
		t.Fatalf("the launch whose restore of the issue's workspace fails ended %d, %q; want exit 1 and the restore's failure", sh.code, sh.err())
	}
	if strings.Contains(sh.log.String(), "spawned") {
		t.Fatalf("the launch whose restore of the issue's workspace fails started its agent; log:\n%s", sh.log)
	}
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1 ") {
		t.Fatalf("the remote's saved refs after the failed restore are %q, want the issue workspace's kept", refs)
	}
}
