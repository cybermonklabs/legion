package shim_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// shimWith runs a shim as taskPod.shim does, with env added to its environment.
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
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+pod.issue, "LEGION_ISSUE=INFRA-1"), env...)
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
	task = pod.unsavedWork(t, saving)
	if saved = pod.save(t, saving); !saved.OK {
		t.Fatalf("the save answered %#v", saved)
	}
	pod.freshCopies(t, task)
	return task, saved
}

// A launch that cannot put the issue's own working copy back on its saved work ends before its
// agent starts, so the daemon reads a failed launch and the role never works on a copy without its
// work. The saved branch stays on origin.
func TestARestoringLaunchThatCannotPutTheIssuesCopyBackFails(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	pod.savedAndLost(t)
	if err := os.WriteFile(filepath.Join(pod.issue, "other.txt"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sh, _ := pod.launch(t, nil, shimwire.RestoreSavedWorkEnv+"=1")
	testwait.Until(t, "the shim to end", func() (string, bool) { return "log: " + sh.log.String(), sh.exited() })
	if sh.code != 1 || sh.failure == nil || !strings.Contains(sh.failure.Error(), "legion-saved/INFRA-1/infra-1") {
		t.Fatalf("the launch ended %d, %v; want 1 with the restore's failure naming the saved branch", sh.code, sh.failure)
	}
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1 ") {
		t.Fatalf("the remote's saved refs after the failed launch are %q, want the issue's copy's kept", refs)
	}
}

// The restore is the launch's alone: a shim whose stream to the daemon drops and comes back makes
// and restores no working copy again, not even a task's copy its launch could not make, since the
// agent may already work beside it. That copy waits for its adoption.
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
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1.d ") {
		t.Fatalf("the remote's saved refs after a reconnect are %q, want the task copy's kept for its adoption", refs)
	}
}

// The task copies a launch makes again share the launch's restore budget, so a large repository
// cannot hold the agent past its registration deadline: a copy the budget does not reach is made
// and put back at its adoption, and its saved branch waits on origin for it. The issue's own copy
// is put back all the same.
func TestARestoringLaunchLeavesATaskCopyPastItsBudgetToItsAdoption(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	task, _ := pod.savedAndLost(t)
	_, daemon := pod.launch(t, func(cfg *shim.Config) { cfg.RestoreBudget = time.Nanosecond }, shimwire.RestoreSavedWorkEnv+"=1")
	daemon.accept(t).open(t)

	if _, err := os.Stat(filepath.Join(pod.issue, "committed.txt")); err != nil {
		t.Fatalf("the issue's copy at launch lacks its saved commit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(task, "task.txt")); err == nil {
		t.Fatal("the task's copy was made again past the launch's restore budget")
	}
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1.d ") {
		t.Fatalf("the remote's saved refs are %q, want the task copy's kept for its adoption", refs)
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
// edit, and the working copy of task d holding an edit, after an adoption made that copy.
func (pod *taskPod) unsavedWork(t *testing.T, p *peer) string {
	t.Helper()
	if got := pod.adopt(t, p, "legion/INFRA-1.d"); !got.OK {
		t.Fatalf("the adoption of legion/INFRA-1.d answered %#v", got)
	}
	task, err := workspace.TaskDir(pod.issue, "legion/INFRA-1.d")
	if err != nil {
		t.Fatal(err)
	}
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
// work beside it, and removes the task's working copy, so the next adoption provisions both as a
// new pod's disk holds them.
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
	task := pod.unsavedWork(t, p)

	got := pod.save(t, p)
	if err := got.Validate(); err != nil || !got.OK || !got.Save {
		t.Fatalf("the save answered %#v (%v), want a save that succeeded", got, err)
	}
	own := pod.jj(t, pod.issue, "log", "-R", pod.issue, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
	taskHead := pod.jj(t, task, "log", "-R", task, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
	want := []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/INFRA-1/infra-1", Commit: own}, {Ref: "refs/heads/legion-saved/INFRA-1/infra-1.d", Commit: taskHead}}
	if len(got.Saved) != 2 || got.Saved[0] != want[0] || got.Saved[1] != want[1] {
		t.Fatalf("the save named %+v, want %+v", got.Saved, want)
	}
	if refs := pod.savedRefs(t); refs != want[0].Ref+" "+own+"\n"+want[1].Ref+" "+taskHead {
		t.Fatalf("the remote's saved refs are\n%s", refs)
	}
}

// A launch that asks for the restore puts each working copy its adoptions provision back on its
// saved work before the adoption runs: the issue's own copy at any adoption, and the task's copy at
// the adoption that makes it. The saved refs are gone once the copies are back.
func TestAnAdoptionOfARestoringLaunchPutsEachCopyBackOnItsSavedWork(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	saving := pod.shimWith(t)
	task := pod.unsavedWork(t, saving)
	if got := pod.save(t, saving); !got.OK {
		t.Fatalf("the save answered %#v", got)
	}
	pod.freshCopies(t, task)

	p := pod.shimWith(t, shimwire.RestoreSavedWorkEnv+"=1")
	if got := pod.adopt(t, p, "legion/INFRA-1.d"); !got.OK {
		t.Fatalf("the adoption of legion/INFRA-1.d answered %#v", got)
	}
	for _, file := range []string{filepath.Join(pod.issue, "committed.txt"), filepath.Join(pod.issue, "edit.txt"), filepath.Join(task, "task.txt")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("the restored copy lacks %s: %v", file, err)
		}
	}
	if got := pod.jj(t, pod.issue, "log", "-R", pod.issue, "--ignore-working-copy", "-r", "@-", "--no-graph", "-T", "description"); strings.TrimSpace(got) != "unpushed work" {
		t.Fatalf("the issue's copy's parent is described %q, want the unpushed commit", got)
	}
	if refs := pod.savedRefs(t); refs != "" {
		t.Fatalf("the remote still holds the saved refs %q", refs)
	}
}

// A launch that asks for the restore puts each working copy back on its saved work before its
// agent starts, with no adoption: a role that resumes still holding its phase task is sent no
// adoption, and must not work on a copy without its work. A task's copy is made again on its
// task's branch, then put back.
func TestARestoringLaunchPutsEachCopyBackBeforeAnyAdoption(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	saving := pod.shimWith(t)
	task := pod.unsavedWork(t, saving)
	if got := pod.save(t, saving); !got.OK {
		t.Fatalf("the save answered %#v", got)
	}
	pod.freshCopies(t, task)

	pod.shimWith(t, shimwire.RestoreSavedWorkEnv+"=1")
	for _, file := range []string{filepath.Join(pod.issue, "committed.txt"), filepath.Join(pod.issue, "edit.txt"), filepath.Join(task, "task.txt")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("the working copies at launch lack %s: %v", file, err)
		}
	}
	if refs := pod.savedRefs(t); refs != "" {
		t.Fatalf("the remote's saved refs after the launch are %q, want none", refs)
	}
}

// A launch that does not ask for the restore leaves the saved work on origin and the copies as the
// adoption provisions them.
func TestAnAdoptionOfALaunchThatAsksNoRestoreLeavesTheSavedWork(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	saving := pod.shimWith(t)
	task := pod.unsavedWork(t, saving)
	if got := pod.save(t, saving); !got.OK {
		t.Fatalf("the save answered %#v", got)
	}
	pod.freshCopies(t, task)

	p := pod.shimWith(t)
	if got := pod.adopt(t, p, "legion/INFRA-1.d"); !got.OK {
		t.Fatalf("the adoption of legion/INFRA-1.d answered %#v", got)
	}
	if _, err := os.Stat(filepath.Join(task, "task.txt")); err == nil {
		t.Fatal("the task's copy holds its saved edit with no restore asked for")
	}
	if refs := pod.savedRefs(t); !strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1.d ") {
		t.Fatalf("the remote's saved refs are %q, want the task's kept", refs)
	}
}
