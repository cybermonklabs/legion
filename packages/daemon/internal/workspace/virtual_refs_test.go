package workspace

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func checkoutOf(t *testing.T, r *virtualRig, state string) Workspace {
	t.Helper()
	request := r.request
	request.StateDir = state
	request.Source = r.checkoutSource()
	working, err := Provision(testwait.Context(t), r.run, request)
	if err != nil {
		t.Fatalf("the control's checkout: %v", err)
	}
	return working
}

func TestAVirtualProvisionFollowsARenamedDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	tip := r.history.write(map[string]*string{"file.txt": new("contents\n")}, "main work")
	r.history.git("branch", "legion/WIDGETS-42", "main")
	r.history.push("legion/WIDGETS-42")
	r.history.git("branch", "-m", "main", "trunk")
	r.history.push("trunk")
	r.history.git("--git-dir="+r.run.remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	r.history.git("push", "--quiet", "origin", ":main")
	ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
	if parent := commitOf(t, ordinary.Dir, "parents(@)"); parent != tip {
		t.Fatalf("control: the checkout starts at %s, want trunk's tip %s", parent, tip)
	}
	working, err := r.try()
	if err != nil {
		t.Fatalf("the virtual provision with the recorded default main, which GitHub renamed to trunk: %v", err)
	}
	if got := runSetup(t, working.Clone, "git", "rev-parse", "--abbrev-ref", "refs/remotes/origin/HEAD"); strings.TrimSpace(got) != "origin/trunk" {
		t.Errorf("the virtual clone's origin/HEAD is %q, want origin/trunk, GitHub's HEAD", got)
	}
	if parent := commitOf(t, working.Dir, "parents(@)"); parent != tip {
		t.Errorf("the virtual workspace starts at %s, want trunk's tip %s", parent, tip)
	}
}

func TestAVirtualCloneHoldsTheIssuesTaskBranches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *virtualRig
	}{{"on the git cache", newVirtualRig}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			working := r.provision()
			runSetup(t, working.Dir, "jj", "describe", "-m", "task work already on origin")
			at := commitOf(t, working.Dir, "@")
			const task = "legion/WIDGETS-42.d"
			runSetup(t, working.Dir, "jj", "bookmark", "set", task, "-r", "@")
			runSetup(t, working.Clone, "git", "push", "--quiet", "file://"+r.run.remote, at+":refs/heads/"+task)
			r.history.git("fetch", "--quiet", "origin", task)
			r.history.on(task, "FETCH_HEAD")
			tip := r.history.write(map[string]*string{"next.txt": new("next\n")}, "the task moved on")
			r.history.push(task)
			next, err := r.try()
			if err != nil {
				t.Fatal(err)
			}
			ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
			ref := "refs/remotes/origin/" + task
			for _, clone := range []string{ordinary.Clone, next.Clone} {
				if got := strings.TrimSpace(runSetup(t, clone, "git", "rev-parse", ref)); got != tip {
					t.Errorf("%s's %s points to %s, want the advanced task tip %s", clone, ref, got, tip)
				}
				if ancestor := strings.TrimSpace(runSetup(t, clone, "git", "merge-base", at, ref)); ancestor != at {
					t.Errorf("%s's %s does not reach task commit %s: merge base %s", clone, ref, at, ancestor)
				}
			}
			if head := commitOf(t, next.Dir, "@"); head != at {
				t.Errorf("the reused virtual working copy points to %s, want its original commit %s", head, at)
			}
		})
	}
}

func TestAVirtualProvisionDropsADeletedIssueBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *virtualRig
	}{{"on the git cache", newVirtualRig}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			base := r.history.git("rev-parse", "HEAD")
			r.history.on("legion/WIDGETS-42", base)
			issue := r.history.write(map[string]*string{"issue.txt": new("pushed once\n")}, "issue commit")
			r.history.push("legion/WIDGETS-42")
			working := r.provision()
			r.history.git("push", "--quiet", "origin", ":legion/WIDGETS-42")
			if _, err := r.try(); err != nil {
				t.Fatal(err)
			}
			if listed := runSetup(t, working.Clone, "git", "for-each-ref", "refs/remotes/origin/legion/WIDGETS-42"); strings.TrimSpace(listed) != "" {
				t.Errorf("the virtual clone still holds %q, a ref of the branch GitHub deleted (commit %s)", listed, issue)
			}
		})
	}
}
