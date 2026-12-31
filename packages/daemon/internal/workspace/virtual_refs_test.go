package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/vwsclient/vwstest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/vwsclient/vwsv1"
)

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
	r.history.write(map[string]*string{"file.txt": new("contents\n")}, "main work")
	r.history.git("branch", "legion/WIDGETS-42", "main")
	r.history.push("legion/WIDGETS-42")
	r.history.git("branch", "-m", "main", "trunk")
	r.history.push("trunk")
	r.history.git("--git-dir="+r.run.remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	r.history.git("push", "--quiet", "origin", ":main")
	ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
	if _, _, work, err := ReadWork(readsIn(ordinary.Dir), "jj", ordinary.Dir, t.TempDir(), nil); err != nil || len(work) != 0 {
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
	if _, _, work, err := ReadWork(readsIn(working.Dir), "jj", working.Dir, t.TempDir(), nil); err != nil || len(work) != 0 {
		t.Errorf("the virtual workspace's read found work %v (%v), want none, as the checkout's", work, err)
	}
}

func TestVirtualProvisionRestoresAgentMaintenanceOnItsExistingClone(t *testing.T) {
	t.Parallel()
	rig := newVirtualRig(t)
	working := rig.provision()
	checkLocalMaintenance(t, working.Clone, "gc.auto", "")
	checkLocalMaintenance(t, working.Clone, "maintenance.auto", "")
	runSetup(t, working.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
	runSetup(t, working.Clone, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, working.Clone, "git", "config", "--local", "maintenance.auto", "false")

	if again := rig.provision(); again.Clone != working.Clone {
		t.Fatalf("second provision used %s, want the existing clone %s", again.Clone, working.Clone)
	}
	checkLocalMaintenance(t, working.Clone, "gc.auto", "")
	checkLocalMaintenance(t, working.Clone, "maintenance.auto", "")
}

func TestVirtualFallbackRestoresAgentMaintenanceOnItsExistingClone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		partial        bool
		defaultOnly    bool
		unreadable     bool
		needsRecord    bool
		decisionExists bool
		wantGC         string
		wantAuto       string
	}{
		{name: "complete refspec"},
		{name: "partial refspec", partial: true},
		{name: "default-only refspec with retained issue clone", defaultOnly: true},
		{name: "unreadable record during partial fallback", partial: true, unreadable: true, needsRecord: true},
		{name: "unreadable record with complete refspec", unreadable: true},
		{name: "unreadable record after decision", partial: true, unreadable: true, decisionExists: true, wantGC: "0\n", wantAuto: "false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newVirtualRig(t)
			virtual := rig.provision()
			if !tc.decisionExists {
				runSetup(t, virtual.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
			}
			runSetup(t, virtual.Clone, "git", "config", "--local", "gc.auto", "0")
			runSetup(t, virtual.Clone, "git", "config", "--local", "maintenance.auto", "false")
			if tc.partial {
				runSetup(t, virtual.Clone, "git", "config", "--local", "--replace-all", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
				runSetup(t, virtual.Clone, "git", "config", "--local", "--add", "remote.origin.fetch", "+refs/heads/legion/WIDGETS-42*:refs/remotes/origin/legion/WIDGETS-42*")
			}
			if tc.defaultOnly {
				stop := stopBeforeIssueFetchRule{Runner: rig.run}
				err := configureIssueOrigin(t.Context(), stop, virtual.Clone, "https://github.com/acme/widgets", issuePodRefspecs("main", virtual.Bookmark))
				if !errors.Is(err, errStopBeforeIssueFetchRule) {
					t.Fatalf("the virtual clone did not stop after writing the default refspec: %v", err)
				}
			}
			rig.mu.Lock()
			rig.status = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "fixture lost its mount service")
			rig.mu.Unlock()
			if tc.unreadable {
				allowRead := makeCreationRecordUnreadable(t, virtual.Dir)
				if tc.needsRecord {
					_, err := rig.try()
					if !errors.Is(err, ErrAgentMaintenanceMigration) || !errors.Is(err, os.ErrPermission) {
						t.Errorf("fallback with an unreadable creation record = %v, want volume-preserving refusal", err)
					}
					allowRead()
				}
			}

			checkout := rig.provision()
			if checkout.Dir == virtual.Dir || checkout.Clone != virtual.Clone {
				t.Fatalf("fallback returned %+v, want a physical workspace using the retained clone %s", checkout, virtual.Clone)
			}
			if target, err := os.Readlink(virtual.Dir); err != nil || target != checkout.Dir {
				t.Fatalf("virtual fallback link = %q, %v, want %s", target, err, checkout.Dir)
			}
			checkLocalMaintenance(t, checkout.Clone, "gc.auto", tc.wantGC)
			checkLocalMaintenance(t, checkout.Clone, "maintenance.auto", tc.wantAuto)
		})
	}
}

func TestVirtualFallbackUsesItsReadablePriorCreationRecord(t *testing.T) {
	t.Parallel()
	rig := newVirtualRig(t)
	virtual := rig.provision()
	physical, err := Location(rig.request.StateDir, rig.request.Repo, rig.request.Issue)
	if err != nil {
		t.Fatal(err)
	}
	jj := filepath.Join(physical.Dir, ".jj")
	if err := os.MkdirAll(jj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jj, "repo"), []byte(filepath.Join(virtual.Clone, ".jj", "repo")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := guardWorkspace(physical.Dir, virtual.Clone, true); err != nil {
		t.Fatalf("control: provide a guarded physical checkout: %v", err)
	}
	created, ok, err := Created(virtual.Dir)
	if err != nil || !ok {
		t.Fatalf("control: prior virtual checkout creation record = %v, %v, %v", created, ok, err)
	}
	if err := RecordCreated(physical.Dir, created); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(makeCreationRecordUnreadable(t, physical.Dir))
	runSetup(t, virtual.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
	runSetup(t, virtual.Clone, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, virtual.Clone, "git", "config", "--local", "maintenance.auto", "false")
	runSetup(t, virtual.Clone, "git", "config", "--local", "--replace-all", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
	runSetup(t, virtual.Clone, "git", "config", "--local", "--add", "remote.origin.fetch", "+refs/heads/legion/WIDGETS-42*:refs/remotes/origin/legion/WIDGETS-42*")
	if err := clearVirtualPath(t.Context(), rig.run, virtual.Dir, virtual.Clone, physical, true); err != nil {
		t.Fatalf("virtual fallback with a readable alternate ownership record: %v", err)
	}
	checkLocalMaintenance(t, virtual.Clone, "gc.auto", "")
	checkLocalMaintenance(t, virtual.Clone, "maintenance.auto", "")
	if _, err := os.Lstat(virtual.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("guarded prior virtual checkout still present: %v", err)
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
			if _, _, work, err := ReadWork(readsIn(ordinary.Dir), "jj", ordinary.Dir, t.TempDir(), nil); err != nil || slices.Contains(work, at) {
				t.Fatalf("control: the checkout's read found work %v (%v), want no %s", work, err, at)
			}
			_, _, work, err := ReadWork(readsIn(working.Dir), "jj", working.Dir, t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(work, at) {
				t.Errorf("the virtual workspace's read found work %v, which holds %s, a commit GitHub's task branch reaches", work, at)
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
			readableVirtual(t, working)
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

func pushIssueAndKeptBranches(r *virtualRig, kept string) (issue, tip string) {
	r.t.Helper()
	base := r.history.git("rev-parse", "HEAD")
	r.history.on("legion/WIDGETS-42", base)
	issue = r.history.write(map[string]*string{"issue.txt": new("issue\n")}, "issue commit")
	r.history.push("legion/WIDGETS-42")
	r.history.on(kept, base)
	tip = r.history.write(map[string]*string{"kept.txt": new("kept\n")}, "kept commit")
	r.history.push(kept)
	return issue, tip
}

func originLegionRefs(t *testing.T, working Workspace) string {
	t.Helper()
	return strings.TrimSpace(runSetup(t, working.Clone, "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/remotes/origin/legion/"))
}

func TestAVirtualCloneHoldsNoKeptCopyOfTheIssuesBranch(t *testing.T) {
	t.Parallel()
	const kept = "legion/WIDGETS-42-kept-20261229"
	r := newVirtualRig(t)
	issue, tip := pushIssueAndKeptBranches(r, kept)
	want := "refs/remotes/origin/legion/WIDGETS-42 " + issue
	working := r.provision()
	if got := originLegionRefs(t, working); got != want || holdsCommit(working.Clone, tip) {
		t.Errorf("the first provision left the virtual clone holding %q (the kept commit %s held: %t), want the issue branch alone", got, tip, holdsCommit(working.Clone, tip))
	}
	if got, want := originFetchConfig(t, working.Clone), issueRefspecsWritten("legion/WIDGETS-42", true); !slices.Equal(got, want) {
		t.Errorf("the virtual clone's remote.origin.fetch is %q, want %q, which leaves the kept branches out", got, want)
	}
	moved := r.history.write(map[string]*string{"kept.txt": new("kept again\n")}, "kept commit moved")
	r.history.push(kept)
	if _, err := r.try(); err != nil {
		t.Fatal(err)
	}
	if got := originLegionRefs(t, working); got != want || holdsCommit(working.Clone, moved) {
		t.Errorf("a later provision left the virtual clone holding %q (the kept branch's new tip %s held: %t), want the issue branch alone", got, moved, holdsCommit(working.Clone, moved))
	}
}

func TestAVirtualCloneThatHoldsAKeptBranchFollowsGitHubForIt(t *testing.T) {
	t.Parallel()
	const kept = "legion/WIDGETS-42-kept-20261229"
	r := newVirtualRig(t)
	issue, _ := pushIssueAndKeptBranches(r, kept)
	working := r.provision()
	readableVirtual(t, working)
	runSetup(t, working.Clone, "git", "fetch", "--quiet", "file://"+r.run.remote, "+refs/heads/"+kept+":refs/remotes/origin/"+kept)
	moved := r.history.write(map[string]*string{"kept.txt": new("kept again\n")}, "kept commit moved")
	r.history.push(kept)
	if _, err := r.try(); err != nil {
		t.Fatal(err)
	}
	if got, want := originLegionRefs(t, working), "refs/remotes/origin/legion/WIDGETS-42 "+issue+"\nrefs/remotes/origin/"+kept+" "+moved; got != want {
		t.Errorf("after GitHub moved %s a provision left the virtual clone that held it holding %q, want %q, as before kept branches were left out", kept, got, want)
	}
	if got, want := originFetchConfig(t, working.Clone), issueRefspecsWritten("legion/WIDGETS-42", false); !slices.Equal(got, want) {
		t.Errorf("the remote.origin.fetch of a virtual clone that holds a kept branch is %q, want %q, the list from before kept branches were left out", got, want)
	}

	runSetup(t, working.Dir, "jj", "new", `"`+kept+`"@origin`)
	parent := commitOf(t, working.Dir, "@-")
	r.history.git("push", "--quiet", "origin", ":"+kept)
	if _, err := r.try(); err != nil {
		t.Fatal(err)
	}
	if got, want := originLegionRefs(t, working), "refs/remotes/origin/legion/WIDGETS-42 "+issue; got != want {
		t.Errorf("after GitHub deleted %s a provision left the virtual clone that held it holding %q, want %q", kept, got, want)
	}
	_, _, work, err := ReadWork(readsIn(working.Dir), "jj", working.Dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(work, parent) {
		t.Errorf("the read of the workspace's work found %v, want %s, the working copy's parent, which no branch on GitHub holds any more", work, parent)
	}
}
