package taskbranch

import (
	"cmp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const issue = "LEGION-208"

// launches keeps what the daemon records of each task launch of the issue, as task_agent_launches does.
type launches struct{ all []Launch }

func (l *launches) start(t *testing.T, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, placement report.Placement) Choice {
	t.Helper()
	chosen := Choose(snapshot, attempt, placement, l.all)
	l.all = append(l.all, Launch{TaskKey: attempt.TaskKey, Attempt: attempt.ID, Branch: &chosen.Branch})
	return chosen
}

func planOf(generation int64, ids ...string) dispatch.WorkflowSnapshot {
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Plan: &dispatch.WorkflowPlan{ID: "plan", Generation: generation}}
	for _, id := range ids {
		snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, dispatch.WorkflowTask{ID: id, Role: "implementer"})
	}
	return snapshot
}

func attemptOf(id, task string) dispatch.WorkflowAttempt {
	return dispatch.WorkflowAttempt{ID: id, Task: task, TaskKey: "default/" + task, PlanID: "plan",
		Definition: dispatch.WorkflowTask{ID: task, Role: "implementer"}}
}

var issuePlacement = report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/widgets"}

func TestTwoTasksGetTheSameBranchesInEitherStartOrder(t *testing.T) {
	want := map[string]string{"a": "legion/LEGION-208.a", "b": "legion/LEGION-208.b"}
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		recorded, snapshot := &launches{}, planOf(1, "a", "b")
		for _, task := range order {
			chosen := recorded.start(t, snapshot, attemptOf("attempt-"+task, task), issuePlacement)
			if chosen.Branch != want[task] || chosen.Pull != nil || chosen.Earlier {
				t.Errorf("start order %v: task %s got %+v, want branch %s, which its id gives", order, task, chosen, want[task])
			}
		}
	}
}

func TestATaskAddedLaterDoesNotMoveTheBranchOrPullRequestOfAnother(t *testing.T) {
	recorded := &launches{}
	a := attemptOf("attempt-a", "a")
	if got := recorded.start(t, planOf(1, "a", "b"), a, issuePlacement); got.Branch != "legion/LEGION-208.a" {
		t.Fatalf("task a got %+v, want legion/LEGION-208.a", got)
	}
	later := planOf(1, "a", "b", "c")
	if got := recorded.start(t, later, attemptOf("attempt-c", "c"), issuePlacement); got.Branch != "legion/LEGION-208.c" {
		t.Errorf("the added task c got %+v, want the branch of its own id, legion/LEGION-208.c", got)
	}
	if got := recorded.start(t, later, a, issuePlacement); got.Branch != "legion/LEGION-208.a" || got.Pull != nil {
		t.Errorf("task a after c was added got %+v, want its branch legion/LEGION-208.a", got)
	}
	assigned := issuePlacement
	assigned.PullRequest = 17
	got := recorded.start(t, later, a, assigned)
	if got.Pull == nil || *got.Pull != (report.ResultPullRequest{Repository: "acme/widgets", Number: 17}) {
		t.Fatalf("task a with its pull request assigned got %+v, want the head branch of acme/widgets#17", got)
	}
	if brief := got.Brief(assigned); brief != "Your task's branch is the head branch of acme/widgets#17." {
		t.Errorf("the brief of a task with an assigned pull request = %q", brief)
	}
}

func TestARenamedTaskKeepsItsBranchAndItsOpenPullRequest(t *testing.T) {
	recorded := &launches{}
	first := attemptOf("attempt-1", "a")
	if got := recorded.start(t, planOf(1, "a"), first, issuePlacement); got.Branch != "legion/LEGION-208.a" {
		t.Fatalf("task a got %+v, want legion/LEGION-208.a", got)
	}
	edited := planOf(1, "alpha")
	renamed := attemptOf("attempt-2", "a")
	renamed.Task, renamed.Definition.ID = "alpha", "alpha"
	edited.Attempts = []dispatch.WorkflowAttempt{first, renamed}
	if got := recorded.start(t, edited, renamed, issuePlacement); got.Branch != "legion/LEGION-208.a" {
		t.Errorf("task a renamed to alpha got %+v, want the branch it had, legion/LEGION-208.a", got)
	}
	reused := attemptOf("attempt-new-a", "a")
	reused.TaskKey = "default/a-added"
	if got := recorded.start(t, edited, reused, issuePlacement); got.Branch == "legion/LEGION-208.a" || got.Branch != Of(issue, reused.TaskKey, 1) {
		t.Errorf("a new task a added after the rename got %+v, want a branch of its own, %s", got, Of(issue, reused.TaskKey, 1))
	}
	imported := attemptOf("attempt-imported", "b")
	imported.Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{Workspace: "worktree", PlaceKey: "legion/LEGION-208.b"}}}
	native := attemptOf("attempt-native-b", "b")
	native.TaskKey = "default/b-added"
	edited.Attempts = append(edited.Attempts, imported)
	if got := recorded.start(t, edited, native, issuePlacement); got.Branch != Of(issue, native.TaskKey, 1) {
		t.Errorf("a native task b beside an imported task on legion/LEGION-208.b got %+v, want %s", got, Of(issue, native.TaskKey, 1))
	}
	edited.Attempts = edited.Attempts[:2]

	pull := &report.ResultPullRequest{Repository: "acme/widgets", Number: 9}
	first.Report = &report.Receipt{Facts: report.Facts{PullRequest: pull}}
	edited.Attempts[0] = first
	if got := recorded.start(t, edited, renamed, issuePlacement); got.Pull == nil || *got.Pull != *pull {
		t.Errorf("the renamed task whose earlier attempt opened acme/widgets#9 got %+v, want that pull request's branch", got)
	}
	edited.PullRequests = []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 9, State: "closed"}}
	if got := recorded.start(t, edited, renamed, issuePlacement); got.Branch != "legion/LEGION-208.a" || got.Pull != nil {
		t.Errorf("the renamed task whose earlier pull request is closed got %+v, want its branch legion/LEGION-208.a", got)
	}
	edited.PullRequests = nil
	merged := *pull
	merged.MergeCommit = strings.Repeat("c", 40)
	first.Report.PullRequest = &merged
	if got := recorded.start(t, edited, renamed, issuePlacement); got.Branch != "legion/LEGION-208.a" || got.Pull != nil {
		t.Errorf("the renamed task whose earlier pull request merged got %+v, want its branch legion/LEGION-208.a", got)
	}
}

func TestALaunchFromBeforeTheUpgradeStaysOnItsBranch(t *testing.T) {
	a := attemptOf("attempt-a", "a")
	before := []Launch{{TaskKey: a.TaskKey, Attempt: a.ID, RanBefore: true}}
	got := Choose(planOf(1, "a"), a, issuePlacement, before)
	if got.Branch != "legion/LEGION-208.a" || !got.Earlier || got.OwnCopy(issuePlacement) {
		t.Fatalf("a task that ran before the upgrade got %+v, want legion/LEGION-208.a in the working copy it used", got)
	}
	brief := got.Brief(issuePlacement)
	if !strings.Contains(brief, "stay on that branch instead") || strings.Contains(brief, "working-copy") {
		t.Errorf("the brief of a task that ran before the upgrade = %q, want it to keep the agent on its pushed branch and in its copy", brief)
	}

	branch := "legion/LEGION-208.a"
	since := Choose(planOf(1, "a"), a, issuePlacement, []Launch{{TaskKey: a.TaskKey, Attempt: a.ID, Branch: &branch}})
	at := issuePlacement
	at.Revision = strings.Repeat("a", 40)
	if since.Earlier || !since.OwnCopy(at) || since.Brief(at) != "Your task's branch is `legion/LEGION-208.a`. Before your first edit, run "+
		"`\"$(which legion)\" working-copy --branch legion/LEGION-208.a --from "+at.Revision+"` and work in the directory that it prints." {
		t.Errorf("a task that started after the upgrade got %+v and the brief %q", since, since.Brief(at))
	}

	imported := Choose(planOf(1, "a"), a, report.Placement{Workspace: "issue", PlaceKey: "legion/" + issue}, before)
	if imported.Branch != "legion/"+issue || imported.Earlier {
		t.Errorf("a task imported on the issue's branch got %+v, want legion/%s", imported, issue)
	}
	a.Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{Workspace: "worktree", PlaceKey: "legion/LEGION-208.b"}}}
	if got := Choose(planOf(1, "a"), a, issuePlacement, nil); got.Branch != "legion/LEGION-208.b" {
		t.Errorf("a task whose imported launch holds legion/LEGION-208.b got %+v, want that branch", got)
	}
	assigned := issuePlacement
	assigned.PullRequest = 17
	if got := Choose(planOf(1, "a"), a, assigned, nil); got.Pull == nil || got.Pull.Number != 17 || got.OwnCopy(assigned) {
		t.Errorf("an imported task assigned acme/widgets#17 got %+v, want that pull request's branch", got)
	}

	outside := attemptOf("attempt-outside", "a")
	outside.TeamIssue = "LEGION-300"
	got = Choose(planOf(1, "a"), outside, issuePlacement, nil)
	if got.Branch != "legion/LEGION-208.a" || got.OwnCopy(issuePlacement) || strings.Contains(got.Brief(issuePlacement), "working-copy") {
		t.Errorf("a task that another issue's team runs got %+v and the brief %q, want its branch without the issue's working-copy command",
			got, got.Brief(issuePlacement))
	}
}

func TestALaterGenerationGivesTheTaskANewBranch(t *testing.T) {
	got := Choose(planOf(2, "a"), attemptOf("attempt-a", "a"), issuePlacement, nil)
	if got.Branch != "legion/LEGION-208.a.2" {
		t.Errorf("task a at generation 2 got %+v, want legion/LEGION-208.a.2", got)
	}
}

// The daemon reads each branch that it gives a task (Of, report.TaskBranch) as a branch of the
// task's issue (claim.BranchTask), also for an id that is no slug or names another branch.
func TestTheDaemonReadsTheBranchThatItGivesATaskAsABranchOfTheIssue(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"checks", "fix-2", "a", strings.Repeat("a", 40), strings.Repeat("a", 41), "Checks", "fix_tests",
		"-lead", "lock", "removing", "join", "t-0123456789ab", "t-0123456789abc", "t-0123456789aB", "b-3f2a", "default/a", ""} {
		for generation := int64(0); generation <= 3; generation++ {
			branch := Of(issue, id, generation)
			if key, slug, ok := claim.BranchTask(branch); !ok || key != issue || slug == "" || !issueBranch(issue, branch) {
				t.Errorf("task %q of generation %d: the daemon gives branch %q and reads it as issue %q, part %q, ok %v", id, generation, branch, key, slug, ok)
			}
		}
	}
}

// dispatchReads keeps the launches of the issue's tasks in the order that Dispatch confirmed them,
// with the branch that the daemon named for each, beside what the daemon records of them. lost holds
// the place in starts of each launch whose confirmation's answer was lost, by attempt.
type dispatchReads struct {
	recorded launches
	starts   []report.TaskBranchStart
	lost     map[string]int
}

// start launches attempt at placement as the daemon does (Choose), names the chosen branch to Dispatch
// in the launch's next confirmation, and checks that Dispatch names the same branch for the attempt's
// task from the launches so far (report.TaskBranches). The daemon names no branch for a task that
// pushes no work (taskLaunchBranch), and records its launch alone. Where the answer to an earlier
// confirmation of the launch was lost (lose), Dispatch holds the launch already, and the daemon
// confirms it again.
func (d *dispatchReads) start(t *testing.T, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, placement report.Placement) {
	t.Helper()
	at, again := d.lost[attempt.ID]
	if again {
		delete(d.lost, attempt.ID)
	} else {
		at = len(d.starts)
		d.imported(snapshot, attempt, placement)
	}
	if !ProducesWork(attempt.Definition) {
		d.recorded.all = append(d.recorded.all, Launch{TaskKey: attempt.TaskKey, Attempt: attempt.ID})
		return
	}
	chosen := d.recorded.start(t, snapshot, attempt, placement)
	if chosen.Pull == nil {
		d.starts[at].Branch = chosen.Branch
	}
	owner := report.TaskBranchOwner{TaskKey: attempt.TaskKey, Plan: attempt.PlanID}
	if named := report.TaskBranches(issue, d.starts)[owner]; chosen.Pull != nil || named != chosen.Branch {
		t.Errorf("attempt %s of task %s (id %s): the daemon gives %+v, Dispatch names %q", attempt.ID, attempt.TaskKey, attempt.Definition.ID, chosen, named)
	}
}

// lose has Dispatch confirm the launch of attempt at placement, but the daemon gets no answer. So the
// daemon records the launch with no branch, and names none to Dispatch until it confirms the launch
// again (start).
func (d *dispatchReads) lose(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, placement report.Placement) {
	if d.lost == nil {
		d.lost = map[string]int{}
	}
	d.lost[attempt.ID] = len(d.starts)
	d.imported(snapshot, attempt, placement)
	d.recorded.all = append(d.recorded.all, Launch{TaskKey: attempt.TaskKey, Attempt: attempt.ID})
}

// imported adds a launch that the daemon did not start, as of a task imported on placement.
func (d *dispatchReads) imported(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, placement report.Placement) {
	d.starts = append(d.starts, report.TaskBranchStart{TaskKey: attempt.TaskKey, Plan: attempt.PlanID, ID: cmp.Or(attempt.Definition.ID, attempt.Task),
		Generation: snapshot.Plan.Generation, Place: placement.PlaceKey, PullRequest: placement.PullRequest > 0,
		Produces: ProducesWork(attempt.Definition)})
}

// Dispatch binds the pull request of a task's branch to a report that names none, so it names the
// branch that the daemon gives the task at each launch: by the task's id in either start order; the
// branch of the first launch after a rename; the branch of its key for a new task that takes a
// renamed task's id, once it starts; the branch of its id for a new task that launches before an
// attempt that was taken with that id before a rename, which then gets the branch of its key; the
// branch of its id after a tester with that id, which holds none; the branch of its key beside a
// task imported on the branch of its id; and a later generation's branch.
func TestDispatchNamesTheBranchThatTheDaemonGivesATask(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		reads, snapshot := &dispatchReads{}, planOf(1, "a", "b")
		for _, task := range order {
			reads.start(t, snapshot, attemptOf("attempt-"+task, task), issuePlacement)
		}
	}

	reads := &dispatchReads{}
	first := attemptOf("attempt-1", "a")
	reads.start(t, planOf(1, "a"), first, issuePlacement)
	edited := planOf(1, "alpha", "a")
	renamed := attemptOf("attempt-2", "a")
	renamed.Task, renamed.Definition.ID = "alpha", "alpha"
	reused := attemptOf("attempt-new-a", "a")
	reused.TaskKey = "default/a-added"
	edited.Attempts = []dispatch.WorkflowAttempt{first, renamed, reused}
	reads.start(t, edited, renamed, issuePlacement)
	reads.start(t, edited, reused, issuePlacement)
	reads.start(t, edited, renamed, issuePlacement)
	reads.start(t, edited, first, issuePlacement)

	reads = &dispatchReads{}
	waiting := attemptOf("attempt-waiting", "a")
	took := attemptOf("attempt-took-a", "a")
	took.TaskKey = "default/a-added"
	renamedLater := planOf(1, "build", "a")
	renamedLater.Attempts = []dispatch.WorkflowAttempt{waiting, took}
	reads.start(t, renamedLater, took, issuePlacement)
	reads.start(t, renamedLater, waiting, issuePlacement)
	if got := report.TaskBranches(issue, reads.starts)[report.TaskBranchOwner{TaskKey: took.TaskKey, Plan: took.PlanID}]; got != "legion/LEGION-208.a" {
		t.Errorf("the new task a that launched first is on %q, want legion/LEGION-208.a", got)
	}

	reads = &dispatchReads{}
	tester := attemptOf("attempt-check", "a")
	tester.TaskKey, tester.Definition.Role = "default/check", "tester"
	checked := planOf(1, "a")
	checked.Attempts = []dispatch.WorkflowAttempt{tester}
	reads.start(t, checked, tester, issuePlacement)
	reads.start(t, checked, attemptOf("attempt-a", "a"), issuePlacement)

	reads = &dispatchReads{}
	imported := attemptOf("attempt-imported", "b")
	onBranch := report.Placement{Workspace: "worktree", PlaceKey: "legion/LEGION-208.b"}
	imported.Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &onBranch}}
	native := attemptOf("attempt-native-b", "b")
	native.TaskKey = "default/b-added"
	beside := planOf(1, "b")
	beside.Attempts = []dispatch.WorkflowAttempt{imported, native}
	reads.imported(beside, imported, onBranch)
	reads.start(t, beside, native, issuePlacement)
	reads.start(t, beside, imported, issuePlacement)

	reads = &dispatchReads{}
	reads.start(t, planOf(2, "a"), attemptOf("attempt-later", "a"), issuePlacement)
}

// Dispatch can commit the confirmation of a launch and its answer can be lost. Here the attempt taken
// with the id a before a rename of a to build loses it. The daemon recorded no branch for that launch,
// so it launches the new task a next and gives it legion/LEGION-208.a, and it gives the first launch
// the branch of its key when it confirms that launch again. Dispatch counts the first launch first,
// so only the branch that the daemon names in each launch's confirmation lets Dispatch name the same
// branches, before the first launch is confirmed again and after.
func TestDispatchNamesTheBranchThatTheDaemonGaveAfterTheAnswerToALaunchWasLost(t *testing.T) {
	t.Parallel()
	reads := &dispatchReads{}
	waiting := attemptOf("attempt-waiting", "a")
	took := attemptOf("attempt-took-a", "a")
	took.TaskKey = "default/a-added"
	renamed := planOf(1, "build", "a")
	renamed.Attempts = []dispatch.WorkflowAttempt{waiting, took}
	reads.lose(renamed, waiting, issuePlacement)
	reads.start(t, renamed, took, issuePlacement)
	reads.start(t, renamed, waiting, issuePlacement)
	branches := report.TaskBranches(issue, reads.starts)
	if got := branches[report.TaskBranchOwner{TaskKey: took.TaskKey, Plan: took.PlanID}]; got != "legion/LEGION-208.a" {
		t.Errorf("the new task a that launched after the lost answer is on %q, want legion/LEGION-208.a", got)
	}
	if got, want := branches[report.TaskBranchOwner{TaskKey: waiting.TaskKey, Plan: waiting.PlanID}], Of(issue, waiting.TaskKey, 1); got != want {
		t.Errorf("the task whose answer was lost is on %q, want %s, the branch of its key", got, want)
	}
}

// Dispatch takes a launch's place as the task's branch where it is a branch of the issue
// (report.IsIssueBranch), as the daemon does (issueBranch).
func TestDispatchReadsABranchOfTheIssueAsTheDaemonDoes(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legion/" + issue, "legion/" + issue + ".checks", "legion/" + issue + ".checks.2",
		"legion/" + issue + ".checks.10", "legion/" + issue + ".checks.1", "legion/" + issue + ".checks.02", "legion/" + issue + ".join",
		"legion/" + issue + ".lock", "legion/" + issue + ".", "legion/" + issue + "0", "legion/" + issue + ".Checks",
		"legion/" + issue + ".checks.x", "legion/" + issue + ".t-0123456789ab", "legion/OTHER-1.checks", issue, ""} {
		if read, named := issueBranch(issue, name), report.IsIssueBranch(issue, name); read != named {
			t.Errorf("%q: the daemon reads it as a branch of %s: %v, Dispatch: %v", name, issue, read, named)
		}
	}
}
