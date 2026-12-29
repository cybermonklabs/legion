package shim_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const workIssue = "INFRA-945"

func TestWorkspaceWorkReadsTheIssuePodLayout(t *testing.T) {
	useCommandBudget(t)
	for _, fixture := range []struct {
		name    string
		make    func(f *workFixture) []string
		changed bool
	}{
		{name: "1 a freshly added workspace is no work", make: func(f *workFixture) []string { return nil }},
		{name: "2 an empty working copy after jj new is no work", make: func(f *workFixture) []string {
			f.jj(f.ws, "new", "-R", f.ws)
			return nil
		}},
		{name: "3 a described empty working copy is work", make: func(f *workFixture) []string {
			f.jj(f.ws, "describe", "-R", f.ws, "-m", "planned work")
			return []string{"@"}
		}},
		{name: "4 a change in the working copy is work", changed: true, make: func(f *workFixture) []string {
			f.write("change.txt")
			return []string{"@"}
		}},
		{name: "5 an unpushed commit under an empty working copy is work", make: func(f *workFixture) []string {
			f.write("unpushed.txt")
			f.jj(f.ws, "commit", "-R", f.ws, "-m", "unpushed work")
			return []string{"@-"}
		}},
		{name: "6 a pushed commit under an empty working copy is no work", make: func(f *workFixture) []string {
			f.write("pushed.txt")
			f.jj(f.ws, "commit", "-R", f.ws, "-m", "pushed work")
			f.jj(f.ws, "bookmark", "set", "-R", f.ws, "legion/"+workIssue, "-r", "@-")
			f.jj(f.ws, "git", "push", "-R", f.ws, "--bookmark", "legion/"+workIssue)
			return nil
		}},
		{name: "7 a side head with no bookmark beside a new working copy is work", make: func(f *workFixture) []string {
			head := f.sideHead()
			f.requireVisibleHead(head, "the side head jj new left")
			return []string{head}
		}},
		{name: "8 the same side head under a local bookmark is work", make: func(f *workFixture) []string {
			head := f.sideHead()
			f.jj(f.ws, "bookmark", "create", "-R", f.ws, "side", "-r", head)
			return []string{head}
		}},
		{name: "9 a commit a fetch made unreachable is no work", make: func(f *workFixture) []string {
			other := filepath.Join(f.root, "other")
			f.git(f.root, "clone", "--quiet", f.remote, other)
			f.git(other, "checkout", "--quiet", "-b", "feature")
			f.writeIn(other, "foreign.txt")
			f.git(other, "add", "-A")
			f.git(other, "commit", "--quiet", "-m", "another issue's work")
			foreign := f.git(other, "rev-parse", "HEAD")
			f.git(other, "push", "--quiet", "origin", "feature")
			f.jj(f.clone, "git", "fetch", "-R", f.clone)
			f.git(other, "reset", "--quiet", "--hard", "origin/main")
			f.writeIn(other, "moved.txt")
			f.git(other, "add", "-A")
			f.git(other, "commit", "--quiet", "-m", "the branch moved")
			f.git(other, "push", "--quiet", "--force", "origin", "feature")
			f.jj(f.clone, "git", "fetch", "-R", f.clone)
			f.requireVisibleHead(foreign, "the commit the moved branch left")
			return nil
		}},
		{name: "10 a commit under a local bookmark that only a tag on the remote holds is no work", make: func(f *workFixture) []string {
			f.write("tagged.txt")
			f.jj(f.ws, "commit", "-R", f.ws, "-m", "tagged work")
			f.jj(f.ws, "bookmark", "create", "-R", f.ws, "tagged", "-r", "@-")
			tagged := f.commit("@-")
			f.git(f.clone, "push", "--quiet", "origin", tagged+":refs/tags/t1")
			f.jj(f.clone, "git", "fetch", "-R", f.clone)
			if got := f.jjRead("tags() & " + tagged); got != tagged {
				f.t.Fatalf("the fetch did not bring tag t1 on %s: tags() & it is %q", tagged, got)
			}
			return nil
		}},
		{name: "11 a described empty side head jj new -m left is work", make: func(f *workFixture) []string {
			f.jj(f.ws, "new", "-R", f.ws, "main", "-m", "planned work")
			planned := f.commit("@")
			f.jj(f.ws, "new", "-R", f.ws, "main")
			f.requireVisibleHead(planned, "the described empty commit jj new left")
			return []string{planned}
		}},
		{name: "12 a side head over the role's own unpushed commit lists both", make: func(f *workFixture) []string {
			f.write("first.txt")
			f.jj(f.ws, "commit", "-R", f.ws, "-m", "first unpushed work")
			first := f.commit("@-")
			head := f.sideHead()
			f.requireVisibleHead(head, "the side head jj new left")
			return []string{head, first}
		}},
		{name: "13 a side head held only by a local tag is work", make: func(f *workFixture) []string {
			head := f.sideHead()
			f.git(f.clone, "tag", "local-only", head)
			f.jj(f.clone, "git", "import", "-R", f.clone)
			if got := f.jjRead("tags() & " + head); got != head {
				f.t.Fatalf("the local tag does not reach %s: tags() & it is %q", head, got)
			}
			if got := f.jjRead(`remote_tags(remote=exact:"origin") & ` + head); got != "" {
				f.t.Fatalf("origin already reaches the local-only tag %s: %q", head, got)
			}
			return []string{head}
		}},
		{name: "14 a side head held by a tag jj fetched from origin is no work", make: func(f *workFixture) []string {
			head := f.sideHead()
			f.git(f.clone, "push", "--quiet", "origin", head+":refs/tags/remote-only")
			f.jj(f.clone, "git", "fetch", "-R", f.clone)
			if got := f.jjRead(`remote_tags(remote=exact:"origin") & ` + head); got != head {
				f.t.Fatalf("the origin tag does not reach %s: %q", head, got)
			}
			return nil
		}},
		{name: "15 an imported local tag later deleted leaves its side head as work", make: func(f *workFixture) []string {
			tree := f.git(f.clone, "rev-parse", "main^{tree}")
			head := f.git(f.clone, "commit-tree", tree, "-p", "main", "-m", "local imported work")
			f.git(f.clone, "tag", "local-temporary", head)
			f.jj(f.clone, "git", "import", "-R", f.clone)
			f.git(f.clone, "tag", "-d", "local-temporary")
			f.jj(f.clone, "git", "import", "-R", f.clone)
			f.requireVisibleHead(head, "the commit the local tag left")
			if got := f.jjRead(`remote_tags(remote=exact:"origin") & ` + head); got != "" {
				f.t.Fatalf("origin already reaches the local-only commit %s: %q", head, got)
			}
			return []string{head}
		}},
		{name: "16 a Git tag fetched under the pod's no-tag policy is still work to the shim", make: func(f *workFixture) []string {
			f.jj(f.clone, "config", "set", "-R", f.clone, "--repo", "remotes.origin.fetch-tags", "~*")
			f.git(f.clone, "config", "remote.origin.tagOpt", "--no-tags")
			tree := f.git(f.remote, "rev-parse", "main^{tree}")
			head := f.git(f.remote, "commit-tree", tree, "-p", "main", "-m", "archived work")
			const tag = "refs/tags/archive/fetched-with-git"
			f.git(f.remote, "update-ref", tag, head)
			f.git(f.clone, "fetch", "--quiet", "origin", tag+":"+tag)
			f.jj(f.clone, "git", "import", "-R", f.clone)
			if got := f.jjRead("tags() & " + head); got != head {
				f.t.Fatalf("the fetched tag does not reach %s: %q", head, got)
			}
			if got := f.jjRead(`remote_tags(remote=exact:"origin") & ` + head); got != "" {
				f.t.Fatalf("jj unexpectedly recorded the Git-fetched tag as origin's: %q", got)
			}
			return []string{head}
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			f := newWorkFixture(t)
			listed := fixture.make(f)

			got := f.read()
			if !got.OK {
				t.Fatalf("the shim refused the read: %s", got.Error)
			}
			if err := got.Validate(); err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, revset := range listed {
				want = append(want, f.commit(revset))
			}
			if head := f.commit("@"); got.Head != head {
				t.Errorf("the read names the working copy %s, want %s", got.Head, head)
			}
			if got.Changed != fixture.changed {
				t.Errorf("the read says the working copy changed is %v, want %v", got.Changed, fixture.changed)
			}
			if !slices.Equal(got.Commits, want) || got.Count != len(want) {
				t.Errorf("the read lists %v and counts %d, want %v", got.Commits, got.Count, want)
			}
		})
	}
}

func TestWorkspaceWorkLeavesOutTheMergedHeadsTheDaemonNames(t *testing.T) {
	useCommandBudget(t)
	f := newWorkFixture(t)
	f.write("feature.txt")
	f.jj(f.ws, "commit", "-R", f.ws, "-m", "the pull request's change")
	merged := f.commit("@-")
	f.jj(f.ws, "bookmark", "set", "-R", f.ws, "legion/"+workIssue, "-r", "@-")
	f.jj(f.ws, "git", "push", "-R", f.ws, "--bookmark", "legion/"+workIssue)
	origin := "--git-dir=" + f.remote
	squash := f.git(f.root, origin, "commit-tree", merged+"^{tree}", "-p", "main", "-m", "the pull request's change (#1)")
	f.git(f.root, origin, "update-ref", "refs/heads/main", squash)
	f.git(f.root, origin, "update-ref", "-d", "refs/heads/legion/"+workIssue)
	f.jj(f.clone, "git", "fetch", "-R", f.clone)

	for _, tc := range []struct {
		name        string
		mergedHeads []string
		want        []string
	}{
		{"no merged head", nil, []string{merged}},
		{"the merged head", []string{merged}, nil},
	} {
		got := f.read(tc.mergedHeads...)
		if !got.OK || got.Changed || !slices.Equal(got.Commits, tc.want) || got.Count != len(tc.want) {
			t.Errorf("the shim's read given %s = %+v, want no change and %v", tc.name, got, tc.want)
		}
	}
}

func TestWorkspaceWorkSnapshotsEveryTasksUnsnapshottedEdit(t *testing.T) {
	useCommandBudget(t)
	for _, part := range []string{"read", "retry.2"} {
		t.Run(part, func(t *testing.T) {
			t.Parallel()
			f := newWorkFixture(t)
			name := strings.ToLower(workIssue) + "." + part
			dir := filepath.Join(filepath.Dir(f.ws), name)
			f.jj(f.clone, "workspace", "add", "-R", f.clone, "--name", name, "-r", "main@origin", dir)

			if clean := f.read(); !clean.OK || clean.Count != 0 || clean.Changed {
				t.Fatalf("the read of a clean task working copy answered %+v, want no work", clean)
			}
			f.writeIn(dir, "task-edit.txt")
			got := f.read()
			if !got.OK {
				t.Fatalf("the shim refused the read: %s", got.Error)
			}
			head := f.jj(dir, "log", "-R", dir, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
			if got.Changed || got.Count != 1 || !slices.Equal(got.Commits, []string{head}) {
				t.Fatalf("the read answered %+v after an edit no jj recorded in the working copy of legion/%s.%s, want that working copy's one commit %s counted and the issue's own unchanged",
					got, workIssue, part, head)
			}
		})
	}
}

func TestAMalformedWorkspaceWorkFrameReachesNoAgent(t *testing.T) {
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	shim := run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)

	p.sendLine(t, `{"type":"workspace-work","id":7,"issue":"INFRA-945","timeoutMs":1000}`)
	shim.log.await(t, "refusing a malformed workspace-work frame", 1)
	p.send(t, shimwire.WorkspaceWork{Issue: workIssue, TimeoutMs: commandBudgetMillis(t)})
	shim.log.await(t, "refusing a workspace-work frame", 1)
	p.send(t, shimwire.GetState{ID: "after"})
	if answer, ok := p.next(t).(shimwire.Response); !ok || answer.ID != "after" {
		t.Fatalf("the shim sent %#v, want OMP's answer to the get_state after the two frames", answer)
	}
	if got := frameTypes(child.received(t)); !reflect.DeepEqual(got, []string{shimwire.TypeGetState}) {
		t.Fatalf("OMP read %v; a workspace-work frame is the shim's own", got)
	}
}

func TestAWorkspaceWorkFailureWithAnErrorOverOneLineReachesTheDaemon(t *testing.T) {
	useCommandBudget(t)
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\necho 'Error: the working copy is stale' >&2\nhead -c %d /dev/zero | tr '\\0' x >&2\nexit 3\n",
		2*shimwire.MaxFrameBytes)
	if err := execfile.Write(filepath.Join(bin, "jj"), []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake jj: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	got := readWork(t, t.TempDir(), shimwire.WorkspaceWork{ID: "read-2", Issue: workIssue, TimeoutMs: commandBudgetMillis(t)}, "LEGION_WORKSPACE="+t.TempDir())
	if got.OK {
		t.Fatalf("the shim answered %#v, want the refusal of read-2", got)
	}
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Command failed (exit 3)", "jj workspace list", "the working copy is stale", "cut"} {
		if !strings.Contains(got.Error, want) {
			t.Fatalf("the refusal reads %.300q, want it to say %q", got.Error, want)
		}
	}
}

func TestWorkspaceWorkLeavesTheRepositoryTheShimRunsInUntouched(t *testing.T) {
	useCommandBudget(t)
	f := newWorkFixture(t)
	decoy := t.TempDir()
	f.jj(decoy, fixturegit.JJInit(decoy, true)[1:]...)
	if err := os.Remove(filepath.Join(decoy, ".jj", "repo", "config-id")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decoy, ".jj", "repo", "config.toml"), []byte("[ui]\ncolor = \"never\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := treeOf(t, decoy)
	t.Chdir(decoy)

	if got := f.read(); !got.OK {
		t.Fatalf("the shim refused the read: %s", got.Error)
	}
	if changed := treeChanges(before, treeOf(t, decoy)); len(changed) > 0 {
		t.Fatalf("the read wrote the repository the shim runs in: %s", strings.Join(changed, ", "))
	}
	f.jj(decoy, "workspace", "list", "-R", f.ws, "--ignore-working-copy", "-T", `name ++ "\n"`)
	if changed := treeChanges(before, treeOf(t, decoy)); len(changed) == 0 {
		t.Fatal("the read's first command run from the decoy left it as it was: this jj migrates no legacy configuration, so the check above could not fail")
	}
}

func TestWorkspaceWorkNamesTheStaleGitLockItFailedOn(t *testing.T) {
	useCommandBudget(t)
	for _, tc := range []struct {
		name string
		jj   func(t *testing.T, lock string)
	}{
		{"jj's own index write", func(*testing.T, string) {}},
		{"a git jj ran", func(t *testing.T, lock string) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "report"), []byte("fatal: Unable to create '"+lock+"': File exists.\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := execfile.Write(filepath.Join(bin, "jj"), []byte("#!/bin/sh\ncat \"${0%/*}/report\" >&2\nexit 1\n"), 0o700); err != nil {
				t.Fatalf("write the fake jj: %v", err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkFixture(t)
			f.write("README.md")
			lock := filepath.Join(f.git(f.ws, "rev-parse", "--absolute-git-dir"), "index.lock")
			if err := os.WriteFile(lock, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			written := time.Now().Add(-31 * time.Minute)
			if err := os.Chtimes(lock, written, written); err != nil {
				t.Fatal(err)
			}
			tc.jj(t, lock)

			requested := time.Now()
			got := f.read()
			answered := time.Now()
			if got.OK || !strings.Contains(got.Error, "Command failed (exit 1)") {
				t.Fatalf("the shim answered %+v, want the read refused on jj's exit 1", got)
			}
			kept, err := os.Lstat(lock)
			if err != nil {
				t.Fatalf("the lock after the refused read: %v, want it left in place", err)
			}
			if mtime := kept.ModTime(); mtime.Sub(written).Abs() > time.Second {
				t.Errorf("the lock's mtime after the refused read is %v, want the planted time %v within a second", mtime, written)
			}
			wantStaleGitLockNote(t, got.Error, kept, requested, answered)
		})
	}
}

func TestAWorkspaceWorkFailureOverOneLineKeepsItsStartAndItsLockNote(t *testing.T) {
	useCommandBudget(t)
	ws := t.TempDir()
	lock := filepath.Join(ws, ".git", "index.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	written := time.Now().Add(-31 * time.Minute)
	if err := os.Chtimes(lock, written, written); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "report"), []byte("fatal: Unable to create '"+lock+"': File exists.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\necho 'Error: the working copy is stale' >&2\nhead -c %d /dev/zero | tr '\\0' x >&2\necho >&2\ncat \"${0%%/*}/report\" >&2\nexit 1\n",
		2*shimwire.MaxFrameBytes)
	if err := execfile.Write(filepath.Join(bin, "jj"), []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake jj: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	requested := time.Now()
	got := readWork(t, t.TempDir(), shimwire.WorkspaceWork{ID: "read-6", Issue: workIssue, TimeoutMs: commandBudgetMillis(t)}, "LEGION_WORKSPACE="+ws)
	answered := time.Now()
	if got.OK {
		t.Fatalf("the shim answered %+v, want a refused read", got)
	}
	if len(got.Error) > shimwire.MaxAnswerErrorBytes {
		t.Fatalf("the refused read's reason has %d bytes, want it cut to at most %d", len(got.Error), shimwire.MaxAnswerErrorBytes)
	}
	for _, want := range []string{"Command failed (exit 1)", "jj workspace list", "the working copy is stale", " bytes cut] "} {
		if !strings.Contains(got.Error, want) {
			t.Errorf("the refused read's reason %.300q ... %.300q does not say %q", got.Error, got.Error[max(len(got.Error)-300, 0):], want)
		}
	}
	kept, err := os.Lstat(lock)
	if err != nil {
		t.Fatalf("the lock after the refused read: %v, want it left in place", err)
	}
	if mtime := kept.ModTime(); mtime.Sub(written).Abs() > time.Second {
		t.Errorf("the lock's mtime after the refused read is %v, want the planted time %v within a second", mtime, written)
	}
	wantStaleGitLockNote(t, got.Error, kept, requested, answered)
}

func TestWorkspaceWorkEndsAJJThatOutlivesTheRequestsBudget(t *testing.T) {
	useCommandBudget(t)
	request := shimwire.WorkspaceWork{ID: "read-5", Issue: workIssue, TimeoutMs: 200}
	_, p, _, clock := shimRunningACommand(t, t.TempDir(), request)

	clock.spendBudget(t, time.Duration(request.TimeoutMs)*time.Millisecond)
	got, ok := p.next(t).(shimwire.WorkspaceWorkResult)
	if !ok || got.ID != request.ID || got.OK {
		t.Fatalf("the shim answered %#v, want the refusal of %s", got, request.ID)
	}
	for _, want := range []string{"Command timed out after 0.2 s", "jj workspace list"} {
		if !strings.Contains(got.Error, want) {
			t.Errorf("the refusal reads %q, want it to say %q", got.Error, want)
		}
	}
}

func TestWorkspaceWorkRefusesWithNoWorkspaceOrNoJJOnPATH(t *testing.T) {
	useCommandBudget(t)
	for _, tc := range []struct {
		name      string
		workspace bool
		jj        bool
		refusal   func(path string) string
	}{
		{name: "a shim with no LEGION_WORKSPACE", jj: true, refusal: func(string) string { return "LEGION_WORKSPACE is not set" }},
		{name: "a PATH without jj", workspace: true, refusal: func(path string) string { return "jj is not on PATH (" + path + ")" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			ran := filepath.Join(bin, "ran")
			if tc.jj {
				if err := execfile.Write(filepath.Join(bin, "jj"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"${0%/*}/ran\"\n"), 0o700); err != nil {
					t.Fatalf("write the fake jj: %v", err)
				}
			}
			t.Setenv("PATH", bin)
			var env []string
			if tc.workspace {
				env = append(env, "LEGION_WORKSPACE="+t.TempDir())
			}

			got := readWork(t, t.TempDir(), shimwire.WorkspaceWork{ID: "read-6", Issue: workIssue, TimeoutMs: commandBudgetMillis(t)}, env...)
			if want := tc.refusal(bin); got.OK || !strings.Contains(got.Error, want) || strings.Contains(got.Error, "LEGION_JJ_PATH") {
				t.Fatalf("the shim answered %+v, want the read refused naming %q and never LEGION_JJ_PATH", got, want)
			}
			if invocations, err := os.ReadFile(ran); !os.IsNotExist(err) {
				t.Fatalf("jj ran for a read the shim refuses: %q (%v)", invocations, err)
			}
		})
	}
}

type workFixture struct {
	t                             *testing.T
	root, home, remote, clone, ws string
}

func requireRepositoryTool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatalf("Bazel must provide %s: %v", name, err)
		}
		t.Skipf("%s is required: %v", name, err)
	}
	return path
}

func newWorkFixture(t *testing.T) *workFixture {
	t.Helper()
	requireRepositoryTool(t, "git")
	requireRepositoryTool(t, "jj")
	root := t.TempDir()
	located, err := workspace.Location(filepath.Join(root, "state"), ghrepo.MustParse("acme/widgets"), workIssue)
	if err != nil {
		t.Fatal(err)
	}
	f := &workFixture{
		t: t, root: root, home: filepath.Join(root, "home"), remote: filepath.Join(root, "remote"),
		clone: located.Clone, ws: located.Dir,
	}
	seed := filepath.Join(root, "seed")
	for _, dir := range []string{f.home, f.remote, seed, filepath.Dir(f.clone), filepath.Dir(f.ws)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.git(f.remote, fixturegit.InitBare(f.remote, "")[1:]...)
	f.git(f.remote, "--git-dir="+f.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	f.git(seed, fixturegit.InitWorkTree(seed, "main")[1:]...)
	f.writeIn(seed, "f.txt")
	f.git(seed, "add", "-A")
	f.git(seed, "commit", "--quiet", "-m", "one")
	f.git(seed, "remote", "add", "origin", f.remote)
	f.git(seed, "push", "--quiet", "-u", "origin", "main")
	f.git(seed, "push", "--quiet", "origin", "main:refs/heads/legion/"+workIssue)
	f.git(root, "clone", "--quiet", "--no-local", f.remote, f.clone)
	f.jj(f.clone, fixturegit.JJInit(f.clone, true)[1:]...)
	f.jj(f.clone, "config", "set", "-R", f.clone, "--repo", "git.abandon-unreachable-commits", "false")
	f.jj(f.clone, "bookmark", "track", "-R", f.clone, "main@origin", "legion/"+workIssue+"@origin")
	f.jj(f.clone, "workspace", "add", "-R", f.clone, "--name", filepath.Base(f.ws), f.ws)
	return f
}

func (f *workFixture) read(mergedHeads ...string) shimwire.WorkspaceWorkResult {
	f.t.Helper()
	return readWork(f.t, f.home, shimwire.WorkspaceWork{ID: "read-1", Issue: workIssue, TimeoutMs: commandBudgetMillis(f.t), MergedHeads: mergedHeads},
		"LEGION_WORKSPACE="+f.ws, "JJ_USER=tester", "JJ_EMAIL=tester@example.test")
}

func (f *workFixture) sideHead() string {
	f.t.Helper()
	f.write("side.txt")
	head := f.jj(f.ws, "log", "-R", f.ws, "-r", "@", "--no-graph", "-T", "commit_id")
	f.jj(f.ws, "new", "-R", f.ws, "main")
	return head
}

func (f *workFixture) requireVisibleHead(commit, what string) {
	f.t.Helper()
	if got := f.jjRead("visible_heads() & " + commit); got != commit {
		f.t.Fatalf("%s, %s, is not a visible head: visible_heads() & it is %q", what, commit, got)
	}
}

func (f *workFixture) commit(revset string) string {
	f.t.Helper()
	id := f.jjRead(revset)
	if id == "" {
		f.t.Fatalf("%s names no commit in the workspace", revset)
	}
	return id
}

func (f *workFixture) jjRead(revset string) string {
	f.t.Helper()
	return f.jj(f.ws, "log", "-R", f.ws, "--ignore-working-copy", "-r", revset, "--no-graph", "-T", "commit_id")
}

func (f *workFixture) write(name string) {
	f.t.Helper()
	f.writeIn(f.ws, name)
}

func (f *workFixture) writeIn(dir, name string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *workFixture) jj(dir string, args ...string) string {
	f.t.Helper()
	return jjRun(f.t, f.home, dir, args...)
}

func (f *workFixture) git(dir string, args ...string) string {
	f.t.Helper()
	return jjGit(f.t, f.home, dir, args...)
}

func readWork(t *testing.T, home string, request shimwire.WorkspaceWork, env ...string) shimwire.WorkspaceWorkResult {
	t.Helper()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(append(fixtureenv.Isolated(home), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log), env...)
	run(t, cfg, newClock())
	p := daemon.accept(t)
	p.open(t)

	p.send(t, request)
	got, ok := p.next(t).(shimwire.WorkspaceWorkResult)
	if !ok || got.ID != request.ID {
		t.Fatalf("the shim answered %#v, want the result of %s", got, request.ID)
	}
	p.send(t, shimwire.GetState{ID: "after"})
	if answer, ok := p.next(t).(shimwire.Response); !ok || answer.ID != "after" {
		t.Fatalf("the shim sent %#v, want OMP's answer to the get_state after the read on the same connection", answer)
	}
	if types := frameTypes(child.received(t)); !reflect.DeepEqual(types, []string{shimwire.TypeGetState}) {
		t.Fatalf("OMP read %v; workspace-work is the shim's own", types)
	}
	return got
}

func (c *fakeClock) spendBudget(t *testing.T, d time.Duration) {
	t.Helper()
	if armed := c.AwaitArmed(t, "the command's budget", 1); len(armed) != 1 || !armed[0].Equal(c.Now().Add(d)) {
		t.Fatalf("the shim armed %v, want the one command budget of %v from %v", armed, d, c.Now())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Advance(d)
}

func wantStaleGitLockNote(t *testing.T, report string, kept os.FileInfo, requested, answered time.Time) {
	t.Helper()
	written := kept.ModTime()
	youngest, oldest := requested.Sub(written).Round(time.Second), answered.Sub(written).Round(time.Second)
	for age := youngest; age <= oldest; age += time.Second {
		note := workspace.StaleGitLockNote(report, written.Add(age))
		if note == "" || !strings.Contains(report, note) {
			continue
		}
		_, named, _ := strings.Cut(note, "git lock ")
		named, _, _ = strings.Cut(named, " was last written ")
		if info, err := os.Lstat(named); err == nil && os.SameFile(info, kept) {
			return
		}
	}
	t.Errorf("the refused read's reason %q does not carry workspace.StaleGitLockNote's note on the planted lock at an age from %s to %s, the lock's age when the read was asked and answered",
		report, youngest, oldest)
}

func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			tree[rel] = "-> " + target
			return err
		case info.IsDir():
			tree[rel] = "dir"
			return nil
		}
		body, err := os.ReadFile(path)
		tree[rel] = string(body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func treeChanges(before, after map[string]string) []string {
	var changed []string
	for rel, was := range before {
		if now, ok := after[rel]; !ok {
			changed = append(changed, "removed "+rel)
		} else if now != was {
			changed = append(changed, "changed "+rel)
		}
	}
	for rel := range after {
		if _, ok := before[rel]; !ok {
			changed = append(changed, "added "+rel)
		}
	}
	slices.Sort(changed)
	return changed
}
