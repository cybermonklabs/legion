package report

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// A prepared pull request stands on a branch of its task (IsTaskBranch): the issue's own branch, or
// the branch of the task's slug in any generation, the slug of an id that is no slug being its hash.
func TestABranchOfATaskIsTheIssuesBranchOrTheBranchOfTheTasksSlug(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("default/a"))
	hashed := "legion/ACME-1.t-" + hex.EncodeToString(sum[:6])
	for _, tc := range []struct {
		task, branch string
		want         bool
	}{
		{"work", "legion/ACME-1", true},
		{"work", "legion/ACME-1.work", true},
		{"work", "legion/ACME-1.work.2", true},
		{"work", "legion/ACME-1.work.10", true},
		{"work", "legion/ACME-1.work.1", false},
		{"work", "legion/ACME-1.work.02", false},
		{"work", "legion/ACME-1.other", false},
		{"work", "legion/ACME-10.work", false},
		{"work", "legion/OTHER-1.work", false},
		{"default/a", hashed, true},
		{"default/a", hashed + ".3", true},
		{"lock", "legion/ACME-1.lock", false},
		{"work", "legion/ACME-1.", false},
	} {
		if got := IsTaskBranch("ACME-1", tc.task, tc.branch); got != tc.want {
			t.Errorf("IsTaskBranch(ACME-1, %q, %q) = %v, want %v", tc.task, tc.branch, got, tc.want)
		}
	}
}

// Each task of a plan keeps the branch that its first launch got (TaskBranches): a rename does not
// move it, and a new task that takes the old id gets the branch of its key, whichever launches next.
// A launch on an assigned pull request names no branch, a task that pushes no work holds none, and a
// task imported on a branch of the issue keeps that branch against a native task whose id gives it.
func TestATaskKeepsTheBranchThatItsFirstLaunchGot(t *testing.T) {
	t.Parallel()
	start := func(key, id string) TaskBranchStart {
		return TaskBranchStart{TaskKey: key, Plan: "plan", ID: id, Generation: 1, Place: "ACME-1", Produces: true}
	}
	old, added := TaskBranchOwner{"default/a", "plan"}, TaskBranchOwner{"default/a-added", "plan"}
	branches := TaskBranches("ACME-1", []TaskBranchStart{start("default/a", "a"), start("default/a-added", "a"), start("default/a", "alpha")})
	if branches[old] != "legion/ACME-1.a" || branches[added] != TaskBranch("ACME-1", "default/a-added", 1) {
		t.Errorf("after a rename and a new task a, the branches are %v, want legion/ACME-1.a for the old task and the branch of its key for the new one", branches)
	}
	onPull := start("default/b", "b")
	onPull.PullRequest = true
	if branches := TaskBranches("ACME-1", []TaskBranchStart{onPull}); len(branches) != 0 {
		t.Errorf("a launch on an assigned pull request names the branches %v, want none", branches)
	}
	tester := start("default/check", "a")
	tester.Produces = false
	branches = TaskBranches("ACME-1", []TaskBranchStart{tester, start("default/a", "a")})
	if _, named := branches[TaskBranchOwner{"default/check", "plan"}]; named || branches[old] != "legion/ACME-1.a" {
		t.Errorf("after a tester with the id a, the branches are %v, want legion/ACME-1.a for task a and none for the tester", branches)
	}
	imported := start("default/b", "b")
	imported.Place = "legion/ACME-1.b"
	branches = TaskBranches("ACME-1", []TaskBranchStart{start("default/b-added", "b"), imported})
	if branches[TaskBranchOwner{"default/b", "plan"}] != "legion/ACME-1.b" ||
		branches[TaskBranchOwner{"default/b-added", "plan"}] != TaskBranch("ACME-1", "default/b-added", 1) {
		t.Errorf("beside a task imported on legion/ACME-1.b, the branches are %v", branches)
	}
}

// The branch that the daemon named for a launch (TaskBranchStart.Branch) stands over the order of the
// launches. Dispatch confirmed the launch of attempt a, which was taken with the id a before a rename,
// but its answer was lost. So the daemon launched the new task a next and named legion/ACME-1.a for it,
// as it held no branch for the first launch. Dispatch counts the first launch first, but the new task
// keeps the branch that the daemon named, and the first launch gets the branch of its key, as the
// daemon names it when it confirms that launch again. The control is the same launches with no branch
// named, where the order decides.
func TestABranchThatTheDaemonNamedForALaunchStandsOverTheOrderOfTheLaunches(t *testing.T) {
	t.Parallel()
	start := func(key, branch string) TaskBranchStart {
		return TaskBranchStart{TaskKey: key, Plan: "plan", ID: "a", Generation: 1, Place: "ACME-1", Produces: true, Branch: branch}
	}
	old, added := TaskBranchOwner{"default/a", "plan"}, TaskBranchOwner{"default/a-added", "plan"}
	keyed := TaskBranch("ACME-1", "default/a", 1)
	for _, tc := range []struct {
		name               string
		starts             []TaskBranchStart
		wantOld, wantAdded string
	}{
		{"control: no launch names a branch", []TaskBranchStart{start("default/a", ""), start("default/a-added", "")},
			"legion/ACME-1.a", TaskBranch("ACME-1", "default/a-added", 1)},
		{"the new task a named legion/ACME-1.a after the answer to the first launch was lost",
			[]TaskBranchStart{start("default/a", ""), start("default/a-added", "legion/ACME-1.a")}, keyed, "legion/ACME-1.a"},
		{"the first launch named the branch of its key when it was confirmed again",
			[]TaskBranchStart{start("default/a", keyed), start("default/a-added", "legion/ACME-1.a")}, keyed, "legion/ACME-1.a"},
	} {
		branches := TaskBranches("ACME-1", tc.starts)
		if branches[old] != tc.wantOld || branches[added] != tc.wantAdded {
			t.Errorf("%s: the branches are %v, want %s for the first task and %s for the new task a", tc.name, branches, tc.wantOld, tc.wantAdded)
		}
	}
}
