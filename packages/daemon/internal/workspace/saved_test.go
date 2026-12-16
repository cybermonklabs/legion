package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// savedIssue is the issue of every save and restore test, and savedTask the branch of its one task.
const (
	savedIssue = "WIDGETS-42"
	savedTask  = "legion/WIDGETS-42.b"
)

// savedFixture is a remote holding main, the issue's branch and its task's branch, and the pods
// laid out on it (pod): the save reads one pod's disk, and the restore provisions another.
type savedFixture struct {
	t                        *testing.T
	jj, git                  string
	run                      fixturegit.Runner
	root, home, remote, seed string
}

// savedPod is one issue pod's disk as provisioning lays it out: the colocated shared clone, the
// issue's own working copy on its branch and the task's working copy on the task's branch, each a
// workspace of the clone in the directory Location and TaskDir name.
type savedPod struct {
	f               *savedFixture
	clone, ws, task string
}

func newSavedFixture(t *testing.T) *savedFixture {
	t.Helper()
	root := t.TempDir()
	f := &savedFixture{t: t, jj: fixturegit.CompiledJJ(t), git: fixturegit.CompiledGit(t), root: root,
		home: filepath.Join(root, "home"), remote: filepath.Join(root, "remote.git"), seed: filepath.Join(root, "seed")}
	if err := os.MkdirAll(f.home, 0o755); err != nil {
		t.Fatal(err)
	}
	f.run = fixturegit.Isolated(t, f.home)
	f.run.Run(root, fixturegit.InitBare(f.remote, "main")...)
	f.run.Run(root, fixturegit.InitWorkTree(f.seed, "main")...)
	writeFileIn(t, f.seed, "base.txt")
	f.run.Run(f.seed, "git", "add", "-A")
	f.run.Run(f.seed, "git", "commit", "--quiet", "-m", "base")
	f.run.Run(f.seed, "git", "remote", "add", "origin", f.remote)
	f.run.Run(f.seed, "git", "push", "--quiet", "origin", "main", "main:refs/heads/legion/"+savedIssue, "main:refs/heads/"+savedTask)
	return f
}

// pod lays out a fresh pod's disk under its own state directory, named name.
func (f *savedFixture) pod(name string) savedPod {
	f.t.Helper()
	located, err := Location(filepath.Join(f.root, name), ghrepo.MustParse("acme/widgets"), savedIssue)
	if err != nil {
		f.t.Fatal(err)
	}
	task, err := CopyDir(located.Dir, savedTask, testAgent)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
	p := savedPod{f: f, clone: located.Clone, ws: located.Dir, task: task}
	f.run.Run(f.root, "git", "clone", "--quiet", "--no-local", f.remote, p.clone)
	f.run.Run(p.clone, append([]string{f.jj}, fixturegit.JJInit(p.clone, true)[1:]...)...)
	f.run.Run(p.clone, f.jj, "config", "set", "-R", p.clone, "--repo", "git.abandon-unreachable-commits", "false")
	f.run.Run(p.clone, f.jj, "bookmark", "track", "-R", p.clone, "main@origin", "legion/"+savedIssue+"@origin", savedTask+"@origin")
	f.run.Run(p.clone, f.jj, "workspace", "add", "-R", p.clone, "--name", filepath.Base(p.ws), "-r", "legion/"+savedIssue, p.ws)
	f.run.Run(p.clone, f.jj, "workspace", "add", "-R", p.clone, "--name", filepath.Base(p.task), "-r", savedTask, p.task)
	return p
}

// runner runs one command in the directory it is given as the shim runs it: RunCommand under the
// fixture's own environment.
func (f *savedFixture) runner() func(dir string, args ...string) (string, error) {
	env := fixtureenv.Isolated(f.home)
	return func(dir string, args ...string) (string, error) {
		return RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), env, dir, nil, args)
	}
}

// remoteRefs is each saved branch on the remote, as "<ref> <commit>" lines.
func (f *savedFixture) remoteRefs() string {
	f.t.Helper()
	return f.run.Run(f.root, "git", "--git-dir="+f.remote, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/legion-saved")
}

func (p savedPod) save() ([]SavedCopy, error) {
	p.f.t.Helper()
	return SaveWork(p.f.runner(), p.f.jj, p.f.git, p.ws, savedIssue, nil)
}

func (p savedPod) restore(dir string) (bool, error) {
	p.f.t.Helper()
	return RestoreSaved(p.f.runner(), p.f.jj, p.f.git, dir, savedIssue)
}

// jj runs one jj command in the working copy dir.
func (p savedPod) jj(dir string, args ...string) string {
	p.f.t.Helper()
	return p.f.run.Run(dir, append(append([]string{p.f.jj}, args...), "-R", dir)...)
}

// read is the commit ids revset names in dir, read without a snapshot.
func (p savedPod) read(dir, revset string) string {
	p.f.t.Helper()
	return p.jj(dir, "log", "--ignore-working-copy", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`)
}

// unsavedWork leaves the issue's own working copy holding a commit origin does not hold and an edit
// on top of it, and the task's working copy holding an edit.
func (p savedPod) unsavedWork() {
	p.f.t.Helper()
	writeFileIn(p.f.t, p.ws, "committed.txt")
	p.jj(p.ws, "commit", "-m", "unpushed work")
	writeFileIn(p.f.t, p.ws, "edit.txt")
	writeFileIn(p.f.t, p.task, "task.txt")
}

func writeFileIn(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The save pushes each working copy that holds work origin does not hold to origin, under the ref
// Legion names for the issue and the copy, at the copy's working-copy commit as the save's own
// snapshot leaves it: the issue's own copy with its unpushed commit and its edit, and the task's
// copy with its edit. Both refs land on the remote, holding every file.
func TestSaveWorkPushesEachWorkingCopysUnsavedWorkUnderTheIssuesSavedRefs(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	p := f.pod("pod-a")
	p.unsavedWork()

	saved, err := p.save()
	if err != nil {
		t.Fatalf("SaveWork: %v", err)
	}
	own, task := strings.TrimSpace(p.read(p.ws, "@")), strings.TrimSpace(p.read(p.task, "@"))
	want := []SavedCopy{{Ref: "refs/heads/legion-saved/WIDGETS-42/widgets-42", Commit: own}, {Ref: "refs/heads/legion-saved/WIDGETS-42/widgets-42.b.agent.implementer", Commit: task}}
	if len(saved) != len(want) || saved[0] != want[0] || saved[1] != want[1] {
		t.Fatalf("SaveWork saved %+v, want %+v", saved, want)
	}
	if got, wantRefs := f.remoteRefs(), want[0].Ref+" "+own+"\n"+want[1].Ref+" "+task; got != wantRefs {
		t.Fatalf("the remote's saved refs are\n%s\nwant\n%s", got, wantRefs)
	}
	for _, file := range []string{own + ":committed.txt", own + ":edit.txt", task + ":task.txt"} {
		f.run.Run(f.root, "git", "--git-dir="+f.remote, "cat-file", "-e", file)
	}
}

// The last read leaves out the saved heads but must still see an edit made after the save.
func TestReadWorkAfterSaveDetectsLaterEdits(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	p := f.pod("pod-a")
	p.unsavedWork()
	saved, err := p.save()
	if err != nil || len(saved) != 2 {
		t.Fatalf("save = %+v, %v; want both copies saved", saved, err)
	}
	if saved[0].Ref != "refs/heads/legion-saved/WIDGETS-42/widgets-42" || saved[1].Ref != "refs/heads/legion-saved/WIDGETS-42/widgets-42.b.agent.implementer" {
		t.Fatalf("save = %+v; want the issue and task copies", saved)
	}
	heads := []string{saved[0].Commit, saved[1].Commit}
	read := func(excluded []string) (bool, []string) {
		t.Helper()
		run := f.runner()
		if err := SnapshotTaskWorkingCopies(run, f.jj, p.ws, savedIssue, nil); err != nil {
			t.Fatal(err)
		}
		_, changed, work, err := ReadWork(func(args ...string) (string, error) {
			return run(p.ws, args...)
		}, f.jj, p.ws, excluded)
		if err != nil {
			t.Fatal(err)
		}
		return changed, work
	}
	if changed, work := read(heads); changed || len(work) != 0 {
		t.Fatalf("after save: changed %t, work %v; want the saved work excluded", changed, work)
	}
	writeFileIn(t, p.task, "after-save.txt")
	changed, work := read(heads)
	if changed || len(work) == 0 {
		t.Fatalf("after the task edit: changed %t, work %v; want task work only", changed, work)
	}
	taskHead := strings.TrimSpace(p.read(p.task, "@"))
	if taskHead == heads[1] || !slices.Contains(work, taskHead) {
		t.Fatalf("after the task edit: task head %s, saved head %s, work %v; want the new task head counted", taskHead, heads[1], work)
	}
}

// A copy with nothing unsaved saves nothing: a fresh pod's copies push no ref.
func TestSaveWorkSavesNothingForACopyThatHoldsNothingUnsaved(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	p := f.pod("pod-a")

	saved, err := p.save()
	if err != nil || len(saved) != 0 {
		t.Fatalf("SaveWork of fresh copies = %+v, %v; want nothing saved", saved, err)
	}
	if got := f.remoteRefs(); got != "" {
		t.Fatalf("the remote holds saved refs %q, want none", got)
	}
}

// Work that no working copy reaches, a commit under a local bookmark alone, is no copy's to save:
// the save refuses, naming the commit, so the pod and its work stay.
func TestSaveWorkRefusesWorkThatNoWorkingCopyReaches(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	p := f.pod("pod-a")
	writeFileIn(t, p.ws, "side.txt")
	side := strings.TrimSpace(p.jj(p.ws, "log", "-r", "@", "--no-graph", "-T", "commit_id"))
	p.jj(p.ws, "new", "main")
	p.jj(p.ws, "bookmark", "create", "side", "-r", side)

	_, err := p.save()
	if err == nil || !strings.Contains(err.Error(), side) {
		t.Fatalf("SaveWork with work under a bookmark alone = %v, want a refusal naming %s", err, side)
	}
}

// A fresh pod's working copies are put back on the work the save pushed: the issue's own copy holds
// the unpushed commit and the edit, the task's copy its edit, and the saved refs and the fetch's
// own tracking refs are gone once each copy is back.
func TestRestoreSavedPutsAFreshWorkingCopyBackOnItsSavedWork(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	a := f.pod("pod-a")
	a.unsavedWork()
	saved, err := a.save()
	if err != nil {
		t.Fatalf("SaveWork: %v", err)
	}

	b := f.pod("pod-b")
	for _, dir := range []string{b.ws, b.task} {
		if restored, err := b.restore(dir); err != nil || !restored {
			t.Fatalf("RestoreSaved of %s = %v, %v; want it restored", dir, restored, err)
		}
	}
	if got := strings.TrimSpace(b.read(b.ws, "@")); got != saved[0].Commit {
		t.Fatalf("the issue's copy stands on %s, want its saved commit %s", got, saved[0].Commit)
	}
	if got := strings.TrimSpace(b.read(b.task, "@")); got != saved[1].Commit {
		t.Fatalf("the task's copy stands on %s, want its saved commit %s", got, saved[1].Commit)
	}
	for _, file := range []string{filepath.Join(b.ws, "committed.txt"), filepath.Join(b.ws, "edit.txt"), filepath.Join(b.task, "task.txt")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("the restored copy lacks %s: %v", file, err)
		}
	}
	if got := b.jj(b.ws, "log", "--ignore-working-copy", "-r", "@-", "--no-graph", "-T", "description"); got != "unpushed work" {
		t.Fatalf("the issue's copy's parent is described %q, want the unpushed commit", got)
	}
	if got := f.remoteRefs(); got != "" {
		t.Fatalf("the remote still holds saved refs %q after the restore", got)
	}
	if got := f.run.Run(f.root, "git", "--git-dir="+filepath.Join(b.clone, ".git"), "for-each-ref", "refs/heads/legion-saved"); got != "" {
		t.Fatalf("the restore left the fetched refs %q in the clone", got)
	}
	if got := b.read(b.ws, `bookmarks(glob:"legion-saved/*")`); got != "" {
		t.Fatalf("the restore left jj the bookmarks of %q", got)
	}
}

// A copy with no saved ref is left as it is.
func TestRestoreSavedLeavesACopyWithNoSavedRef(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	p := f.pod("pod-a")
	before := p.read(p.ws, "@")

	if restored, err := p.restore(p.ws); err != nil || restored {
		t.Fatalf("RestoreSaved with no saved ref = %v, %v; want nothing restored", restored, err)
	}
	if got := p.read(p.ws, "@"); got != before {
		t.Fatalf("the copy moved from %s to %s", before, got)
	}
}

// A save the release before made named the shared copies of the issue's own branch, <key>, and of a
// task's, <key>.<part>, which no session's copy is named now. Each is restored into the first
// session copy of its branch that is restored, and its branch is deleted, so a later session's copy
// of the same branch takes nothing.
func TestRestoreSavedPutsASaveOfTheReleaseBeforeIntoTheFirstSessionCopyOfItsBranch(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	a := f.pod("pod-a")
	shared := filepath.Join(filepath.Dir(a.ws), "widgets-42.b")
	f.run.Run(a.clone, f.jj, "workspace", "add", "-R", a.clone, "--name", filepath.Base(shared), "-r", savedTask, shared)
	writeFileIn(t, a.ws, "issue.txt")
	writeFileIn(t, shared, "task.txt")
	saved, err := a.save()
	if err != nil {
		t.Fatalf("SaveWork: %v", err)
	}
	commits := map[string]string{}
	for _, copy := range saved {
		commits[strings.TrimPrefix(copy.Ref, SavedRef(savedIssue, ""))] = copy.Commit
	}
	if commits["widgets-42"] == "" || commits["widgets-42.b"] == "" {
		t.Fatalf("the release-before save pushed %+v, want the shared copies widgets-42 and widgets-42.b: the fixture's premise", saved)
	}

	b := f.pod("pod-b")
	own, err := CopyDir(b.ws, "", "implementer")
	if err != nil {
		t.Fatal(err)
	}
	f.run.Run(b.clone, f.jj, "workspace", "add", "-R", b.clone, "--name", filepath.Base(own), "-r", "legion/"+savedIssue, own)
	for _, c := range []struct{ dir, legacy string }{{own, "widgets-42"}, {b.task, "widgets-42.b"}} {
		if restored, err := b.restore(c.dir); err != nil || !restored {
			t.Fatalf("RestoreSaved of the session copy %s = %v, %v; want the save of %s put back", c.dir, restored, err, c.legacy)
		}
		if got := strings.TrimSpace(b.read(c.dir, "@")); got != commits[c.legacy] {
			t.Fatalf("the session copy %s stands on %s, want the saved commit %s of %s", c.dir, got, commits[c.legacy], c.legacy)
		}
	}
	if got := f.remoteRefs(); got != "" {
		t.Fatalf("the remote still holds saved refs %q after the restore", got)
	}
	later, err := CopyDir(b.ws, "", "tester")
	if err != nil {
		t.Fatal(err)
	}
	f.run.Run(b.clone, f.jj, "workspace", "add", "-R", b.clone, "--name", filepath.Base(later), "-r", "legion/"+savedIssue, later)
	if restored, err := b.restore(later); err != nil || restored {
		t.Fatalf("RestoreSaved of a later session's copy %s = %v, %v; want nothing left to restore", later, restored, err)
	}
}

// Two sessions of one branch that restore at once, as a joined tester and reviewer whose `legion
// working-copy` runs together after a backlog pause, take a save the release before made of that
// branch's shared copy once between them: the restore of such a save holds a lock keyed on its old
// name and reads the save again under it, so the second finds it gone.
func TestTwoSessionsRestoringOneSaveOfTheReleaseBeforeTakeItOnce(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	a := f.pod("pod-a")
	writeFileIn(t, a.ws, "issue.txt")
	if saved, err := a.save(); err != nil || len(saved) != 1 {
		t.Fatalf("SaveWork = %+v, %v; want the release before's save of the shared copy widgets-42: the fixture's premise", saved, err)
	}
	b := f.pod("pod-b")
	var copies []string
	for _, agent := range []claim.Agent{"tester", "reviewer"} {
		own, err := CopyDir(b.ws, "", agent)
		if err != nil {
			t.Fatal(err)
		}
		f.run.Run(b.clone, f.jj, "workspace", "add", "-R", b.clone, "--name", filepath.Base(own), "-r", "legion/"+savedIssue, own)
		copies = append(copies, own)
	}
	type outcome struct {
		restored bool
		err      error
	}
	results := make(chan outcome, len(copies))
	for _, dir := range copies {
		go func() {
			restored, err := b.restore(dir)
			results <- outcome{restored, err}
		}()
	}
	took := 0
	for range copies {
		got := <-results
		if got.err != nil {
			t.Fatalf("a restore of the save of widgets-42 failed: %v", got.err)
		}
		if got.restored {
			took++
		}
	}
	if took != 1 {
		t.Fatalf("%d of the two sessions' copies took the release before's save of widgets-42, want exactly one", took)
	}
}

// A copy that already holds work of its own is not moved onto the saved work: the restore refuses,
// naming the ref, and the ref stays on origin for a person to take.
func TestRestoreSavedRefusesACopyThatHoldsWorkOfItsOwn(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	a := f.pod("pod-a")
	a.unsavedWork()
	if _, err := a.save(); err != nil {
		t.Fatalf("SaveWork: %v", err)
	}
	b := f.pod("pod-b")
	writeFileIn(t, b.ws, "other.txt")

	_, err := b.restore(b.ws)
	if err == nil || !strings.Contains(err.Error(), "legion-saved/WIDGETS-42/widgets-42") {
		t.Fatalf("RestoreSaved over a copy holding its own work = %v, want a refusal naming the saved ref", err)
	}
	if got := f.remoteRefs(); !strings.Contains(got, "refs/heads/legion-saved/WIDGETS-42/widgets-42 ") {
		t.Fatalf("the remote's saved refs are %q, want the issue's copy's kept", got)
	}
}

// A save never pushes over saved work that no restore put back: a pod whose copy holds other work
// than the branch's is refused naming the branch, which keeps its commit. A pod that stands on
// that saved work and adds to it moves the branch on.
func TestSaveWorkRefusesToOverwriteSavedWorkNotPutBack(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	a := f.pod("pod-a")
	a.unsavedWork()
	first, err := a.save()
	if err != nil {
		t.Fatalf("SaveWork: %v", err)
	}
	b := f.pod("pod-b")
	writeFileIn(t, b.ws, "other.txt")

	if _, err := b.save(); err == nil || !strings.Contains(err.Error(), "legion-saved/WIDGETS-42/widgets-42") {
		t.Fatalf("SaveWork over saved work not put back = %v, want a refusal naming the saved ref", err)
	}
	if got := f.remoteRefs(); !strings.Contains(got, first[0].Ref+" "+first[0].Commit) {
		t.Fatalf("the remote's saved refs are %q, want %s still at %s", got, first[0].Ref, first[0].Commit)
	}

	writeFileIn(t, a.ws, "later.txt")
	if _, err := a.save(); err != nil {
		t.Fatalf("SaveWork of later work on the saved copy = %v, want the branch moved on", err)
	}
}

// A copy that stands on its saved work and was edited after the save (the pod kept it, as it keeps
// a pod whose agents worked past the save) is back: the restore deletes the branch and leaves the
// later edit in place.
func TestRestoreSavedOfACopyEditedAfterItsSaveDeletesTheRef(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	a := f.pod("pod-a")
	a.unsavedWork()
	saved, err := a.save()
	if err != nil {
		t.Fatalf("SaveWork: %v", err)
	}
	writeFileIn(t, a.ws, "after-save.txt")

	if restored, err := a.restore(a.ws); err != nil || !restored {
		t.Fatalf("RestoreSaved of a copy edited after its save = %v, %v; want it answered restored", restored, err)
	}
	if _, err := os.Stat(filepath.Join(a.ws, "after-save.txt")); err != nil {
		t.Fatalf("the edit made after the save is gone: %v", err)
	}
	if got := f.remoteRefs(); strings.Contains(got, saved[0].Ref+" ") {
		t.Fatalf("the remote still holds %s", saved[0].Ref)
	}
}

// A copy a restore already put back on its saved work, whose ref is still on origin (a restore that
// stopped before its delete), keeps its working copy, and the ref goes.
func TestRestoreSavedOfACopyAlreadyBackDeletesTheRef(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	a := f.pod("pod-a")
	a.unsavedWork()
	saved, err := a.save()
	if err != nil {
		t.Fatalf("SaveWork: %v", err)
	}
	b := f.pod("pod-b")
	if _, err := b.restore(b.ws); err != nil {
		t.Fatalf("RestoreSaved: %v", err)
	}
	f.run.Run(a.clone, "git", "push", "--quiet", "origin", saved[0].Commit+":"+saved[0].Ref)

	if restored, err := b.restore(b.ws); err != nil || !restored {
		t.Fatalf("RestoreSaved of a copy already back = %v, %v; want it answered restored", restored, err)
	}
	if got := strings.TrimSpace(b.read(b.ws, saved[0].Commit+" & ::@")); got != saved[0].Commit {
		t.Fatalf("the copy's working copy no longer reaches its saved commit %s", saved[0].Commit)
	}
	if got := f.remoteRefs(); strings.Contains(got, saved[0].Ref+" ") {
		t.Fatalf("the remote still holds %s", saved[0].Ref)
	}
}
