package workspace

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The virtual clone takes its refs as an issue pod's checkout takes them (fetchIssuePod), so the
// release's reads answer the same of the same work: the default branch GitHub's HEAD names when
// the recorded one is gone, every branch of the issue's family with its tasks' branches, and no
// ref of a family branch GitHub deleted. Each case holds a virtual provision of the issue to the
// answer an ordinary checkout of the same refs gives, which is its control.

// readsIn is the release's read run in dir, as the shim runs it.
func readsIn(dir string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		command := exec.Command(args[0], args[1:]...)
		command.Dir = dir
		command.Env = setupEnvironment()
		var stderr bytes.Buffer
		command.Stderr = &stderr
		out, err := command.Output()
		if err != nil {
			return "", fmt.Errorf("%v: %w: %s", args, err, stderr.String())
		}
		return strings.TrimSpace(string(out)), nil
	}
}

// readableVirtual makes the virtual workspace's clone readable where the layout derives it from
// the rig's temporary workspace root (TestUnpushedWorkCheckOnVirtualWorkspace says why).
func readableVirtual(t *testing.T, working Workspace) {
	t.Helper()
	derived, err := layoutWorkspace(working.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(derived.Clone), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(working.Clone, derived.Clone); err != nil {
		t.Fatal(err)
	}
}

// checkoutOf is an ordinary checkout of the rig's issue from the remote as it stands, on the
// issue volume at state.
func checkoutOf(t *testing.T, r *virtualRig, state string) Workspace {
	t.Helper()
	request := r.request
	request.StateDir = state
	request.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), r.cache.serve(t), testCacheToken, testCacheCA(), newTestClock(), 0, nil, r.log)
	working, err := Provision(testwait.Context(t), r.run, request)
	if err != nil {
		t.Fatalf("the control's checkout: %v", err)
	}
	return working
}

// A default branch renamed since the issue was admitted, its recorded name deleted from GitHub
// and GitHub's HEAD on the new name, is followed: the issue's branch, which GitHub still has, is
// provisioned against it, and the read finds no work.
func TestAVirtualProvisionFollowsARenamedDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	r.history.write(map[string]*string{"file.txt": new("contents\n")}, "main work")
	r.history.git("branch", "legion/WIDGETS-42", "main")
	r.history.push("legion/WIDGETS-42")
	r.history.git("branch", "-m", "main", "trunk")
	r.history.push("trunk")
	r.history.git("--git-dir="+r.run.remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	r.history.git("push", "--quiet", "origin", ":main")
	ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
	if _, _, work, err := ReadWork(readsIn(ordinary.Dir), "jj", ordinary.Dir, nil); err != nil || len(work) != 0 {
		t.Fatalf("control: the checkout's read found work %v (%v), want none", work, err)
	}
	working, err := r.try()
	if err != nil {
		t.Fatalf("the virtual provision with the recorded default main, which GitHub renamed to trunk: %v", err)
	}
	readableVirtual(t, working)
	if got := runSetup(t, working.Clone, "git", "rev-parse", "--abbrev-ref", "refs/remotes/origin/HEAD"); strings.TrimSpace(got) != "origin/trunk" {
		t.Errorf("the virtual clone's origin/HEAD is %q, want origin/trunk, GitHub's HEAD", got)
	}
	if _, _, work, err := ReadWork(readsIn(working.Dir), "jj", working.Dir, nil); err != nil || len(work) != 0 {
		t.Errorf("the virtual workspace's read found work %v (%v), want none, as the checkout's", work, err)
	}
}

// A task's commit pushed to the task's branch, which another clone then moved on, is work GitHub
// holds: the virtual clone takes the issue's task branches, and both reads, of the workspace and
// of all its heads, leave it out, as the checkout's do.
func TestAVirtualCloneHoldsTheIssuesTaskBranches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *virtualRig
	}{{"on a repository cache", newVirtualRig}, {"on a git cache", newVirtualRigOnGitCache}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			working := r.provision()
			readableVirtual(t, working)
			runSetup(t, working.Dir, "jj", "describe", "-m", "task work already on origin")
			at := commitOf(t, working.Dir, "@")
			const task = "legion/WIDGETS-42.d"
			runSetup(t, working.Dir, "jj", "bookmark", "set", task, "-r", "@")
			runSetup(t, working.Clone, "git", "push", "--quiet", "file://"+r.run.remote, at+":refs/heads/"+task)
			r.history.git("fetch", "--quiet", "origin", task)
			r.history.on(task, "FETCH_HEAD")
			r.history.write(map[string]*string{"next.txt": new("next\n")}, "the task moved on")
			r.history.push(task)
			if _, err := r.try(); err != nil {
				t.Fatal(err)
			}
			ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
			runSetup(t, ordinary.Dir, "jj", "new", "-r", at)
			for _, read := range []struct {
				name string
				read func(func(...string) (string, error), string, string, []string, ...string) (string, bool, []string, error)
			}{{"read", ReadWork}, {"read of all heads", ReadAllWork}} {
				if _, _, work, err := read.read(readsIn(ordinary.Dir), "jj", ordinary.Dir, nil); err != nil || slices.Contains(work, at) {
					t.Fatalf("control: the checkout's %s found work %v (%v), want no %s", read.name, work, err, at)
				}
				_, _, work, err := read.read(readsIn(working.Dir), "jj", working.Dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(work, at) {
					t.Errorf("the virtual workspace's %s found work %v, which holds %s, a commit GitHub's task branch reaches", read.name, work, at)
				}
			}
		})
	}
}

// An issue branch GitHub deleted is no ref of the virtual clone's after the next provision: the
// read of all the workspace's heads finds the branch's commit as work, as the checkout's does.
func TestAVirtualProvisionDropsADeletedIssueBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *virtualRig
	}{{"on a repository cache", newVirtualRig}, {"on a git cache", newVirtualRigOnGitCache}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			base := r.history.git("rev-parse", "HEAD")
			r.history.on("legion/WIDGETS-42", base)
			issue := r.history.write(map[string]*string{"issue.txt": new("pushed once\n")}, "issue commit")
			r.history.push("legion/WIDGETS-42")
			working := r.provision()
			readableVirtual(t, working)
			state := filepath.Join(t.TempDir(), "ordinary")
			checkoutOf(t, r, state)
			r.history.git("push", "--quiet", "origin", ":legion/WIDGETS-42")
			if _, err := r.try(); err != nil {
				t.Fatal(err)
			}
			ordinary := checkoutOf(t, r, state)
			if _, _, work, err := ReadAllWork(readsIn(ordinary.Dir), "jj", ordinary.Dir, nil); err != nil || !slices.Contains(work, issue) {
				t.Fatalf("control: the checkout's read of all heads found work %v (%v), want %s", work, err, issue)
			}
			if listed := runSetup(t, working.Clone, "git", "for-each-ref", "refs/remotes/origin/legion/WIDGETS-42"); strings.TrimSpace(listed) != "" {
				t.Errorf("the virtual clone still holds %q, a ref of the branch GitHub deleted", listed)
			}
			_, _, work, err := ReadAllWork(readsIn(working.Dir), "jj", working.Dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(work, issue) {
				t.Errorf("the virtual workspace's read of all heads found work %v, want %s, the commit of the branch GitHub deleted", work, issue)
			}
		})
	}
}
