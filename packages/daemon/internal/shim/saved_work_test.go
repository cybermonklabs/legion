package shim_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// shimWith runs a shim as taskPod.shim does, with env added to its environment.
func (pod *taskPod) shimWith(t *testing.T, env ...string) *peer {
	t.Helper()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(append(fixtureenv.Isolated(pod.home), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+pod.issue, "LEGION_ISSUE=INFRA-1"), env...)
	run(t, cfg, newClock())
	p := daemon.accept(t)
	p.open(t)
	return p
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

// A launch that asks for the restore puts the issue's own working copy back on its saved work
// before its agent starts, with no adoption: a role that resumes still holding its phase task is
// sent no adoption, and must not work on a copy without its work. The task's copy, which only an
// adoption makes, keeps its saved ref for that adoption.
func TestARestoringLaunchPutsTheIssuesCopyBackBeforeAnyAdoption(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	saving := pod.shimWith(t)
	task := pod.unsavedWork(t, saving)
	if got := pod.save(t, saving); !got.OK {
		t.Fatalf("the save answered %#v", got)
	}
	pod.freshCopies(t, task)

	pod.shimWith(t, shimwire.RestoreSavedWorkEnv+"=1")
	for _, file := range []string{"committed.txt", "edit.txt"} {
		if _, err := os.Stat(filepath.Join(pod.issue, file)); err != nil {
			t.Fatalf("the issue's copy at launch lacks %s: %v", file, err)
		}
	}
	if refs := pod.savedRefs(t); strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1 ") ||
		!strings.Contains(refs, "refs/heads/legion-saved/INFRA-1/infra-1.d ") {
		t.Fatalf("the remote's saved refs after the launch are %q, want the issue's copy's gone and the task's kept", refs)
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
