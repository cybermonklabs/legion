package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const noChangeInstruction = "Report a task with no changes without opening a pull request."

// TestJoinsDeliverThroughTheirOwnMergeTask runs the merge scenario's plan on to its joins: d joins a
// and the implementer that started on b's protected merge, and e joins d with another input and has
// its own merge task. Only the two merge tasks open pull requests, and e's agent opens its pull
// request on the commit that joins its reported inputs.
func TestJoinsDeliverThroughTheirOwnMergeTask(t *testing.T) {
	t.Parallel()
	s := newMergeScenario(t)
	s.selectPlan(
		scenarioTask{id: "a", role: "implementer", reviewed: true},
		scenarioTask{id: "b", role: "implementer", reviewed: true},
		scenarioTask{id: "m", role: "joiner", needs: []string{"b"}, merges: true, reviewed: true, body: "Deliver the work of b."},
		scenarioTask{id: "c", role: "implementer", needs: []string{"m"}, reviewed: true},
		scenarioTask{id: "f", role: "implementer", needs: []string{"b"}, reviewed: true},
		scenarioTask{id: "d", role: "joiner", needs: []string{"a", "c"}, reviewed: true, body: "Join the work of a and c."},
		scenarioTask{id: "e", role: "joiner", needs: []string{"d", "f"}, merges: true, reviewed: true, body: "Join the work of d and f."},
	)
	a := s.take("a", claim.RoleImplementer, "")
	b := s.take("b", claim.RoleImplementer, "")
	reportedA := s.finish(a, s.produce("a", a, "a.txt"), 0)
	s.review("a", reportedA, 0)
	bHead := s.produce("b", b, "b.txt")
	reportedB := s.finish(b, bHead, 0)
	s.review("b", reportedB, 0)
	f := s.take("f", claim.RoleImplementer, "")
	s.requireInputs("f", f, reportedB)
	reportedF := s.finish(f, s.stack("f", f, bHead, "f.txt"), 0)
	s.review("f", reportedF, 0)

	m := s.take("m", claim.Role("joiner"), "")
	mBranch := s.branchOf(m)
	s.r.git.Run(s.r.repo.Dir(), "git", "update-ref", "refs/heads/"+mBranch, bHead)
	mPull := s.openPull(mBranch, bHead)
	reportedM := s.finish(m, bHead, mPull)
	s.review("m", reportedM, mPull)
	mMerge, _ := s.protectedMerge(s.mergerOf(m, bHead, mPull), bHead, mPull)
	c := s.take("c", claim.RoleImplementer, mMerge)
	reportedC := s.finish(c, s.stack("c", c, mMerge, "c.txt"), 0)
	s.review("c", reportedC, 0)

	d := s.take("d", claim.Role("joiner"), "")
	s.requireInputs("d", d, reportedA, reportedC)
	dHead := s.join("d", d, reportedA.Commit, reportedC.Commit)
	reportedD := s.finish(d, dHead, 0)
	s.review("d", reportedD, 0)
	e := s.take("e", claim.Role("joiner"), "")
	s.requireInputs("e", e, reportedD, reportedF)
	if pulls := s.view().PullRequests; len(pulls) != 1 || pulls[0].Number != mPull {
		t.Fatalf("before e joins its inputs the issue has pull requests %+v, want only m's #%d", pulls, mPull)
	}
	eHead := s.join("e", e, dHead, reportedF.Commit)
	ePull := s.openPull(s.branchOf(e), eHead)
	reportedE := s.finish(e, eHead, ePull)
	s.review("e", reportedE, ePull)
	eMerge, _ := s.protectedMerge(s.mergerOf(e, eHead, ePull), eHead, ePull)

	for head, parents := range map[string][]string{dHead: {reportedA.Commit, reportedC.Commit}, eHead: {dHead, reportedF.Commit}} {
		if got := strings.Fields(s.r.git.Run(s.r.repo.Dir(), "git", "rev-list", "--parents", "-n", "1", head))[1:]; !slices.Equal(got, parents) {
			t.Fatalf("join commit %s has parents %v, want the reported inputs %v", head, got, parents)
		}
	}
	for _, path := range []string{"a.txt", "b.txt", "c.txt", "f.txt"} {
		if !s.holds(eHead, path) || !s.holds(eMerge, path) {
			t.Fatalf("e's pull request head %s or its merge %s lacks %s", eHead, eMerge, path)
		}
	}
	view := s.view()
	want := map[int][2]string{mPull: {bHead, mMerge}, ePull: {eHead, eMerge}}
	if len(view.PullRequests) != len(want) {
		t.Fatalf("the issue has pull requests %+v, want only the merge tasks' #%d and #%d", view.PullRequests, mPull, ePull)
	}
	for _, pull := range view.PullRequests {
		if at, found := want[pull.Number]; !found || pull.Head != at[0] || pull.Merge != at[1] || !pull.Protected || pull.Base != "main" {
			t.Fatalf("pull request %+v is not a merge task's protected delivery of %v", pull, at)
		}
	}
	if writes := s.github.written(); len(writes) != 2 || writes[0].number != mPull || writes[1].number != ePull {
		t.Fatalf("protected writes %+v, want m's and then e's", writes)
	}
}

// TestWorkWithoutAMergeTaskDeliversNothingSeparately runs the merge scenario's producers where no
// merge task names them: a consumer and a checker use b's report, and nothing merges.
func TestWorkWithoutAMergeTaskDeliversNothingSeparately(t *testing.T) {
	t.Parallel()
	runWithoutAMergeTask(t)
}

// TestAMergeTaskOfUnchangedWorkHoldsNeitherConsumerInTheDaemon names a merge task for work that
// reported no change: the worker that names the work and the worker that names the merge task each
// start on the result they name, with no pull request and no protected write.
func TestAMergeTaskOfUnchangedWorkHoldsNeitherConsumerInTheDaemon(t *testing.T) {
	t.Parallel()
	runUnchangedWorkWithAMergeTask(t)
}

func runWithoutAMergeTask(t *testing.T) {
	s := newMergeScenario(t)
	s.selectPlan(
		scenarioTask{id: "a", role: "implementer", reviewed: true},
		scenarioTask{id: "b", role: "implementer", reviewed: true},
		scenarioTask{id: "c", role: "implementer", needs: []string{"b"}, reviewed: true},
	)
	a := s.take("a", claim.RoleImplementer, "")
	b := s.take("b", claim.RoleImplementer, "")
	reportedA := s.finish(a, s.produce("a", a, "a.txt"), 0)
	bHead := s.produce("b", b, "b.txt")
	reportedB := s.finish(b, bHead, 0)
	checker := s.take("review-b", claim.RoleReviewer, bHead, 0)
	requireAttestationInputs(t, s.view(), checker.start.Run, []dispatch.WorkflowInput{{Attempt: reportedB.Run, Attests: true}})
	c := s.take("c", claim.RoleImplementer, "")
	s.requireInputs("c", c, reportedB)
	if attestationAttempt(t, s.view(), reportedB.Run).Delivered {
		t.Fatal("b counts as delivered, though no task delivers it")
	}
	passed := checker.submit(t, s.client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: bHead, Body: "{}"})
	checker.worker.endTurn()
	requireAttestationResult(t, s.view(), "review-b", passed)
	s.review("a", reportedA, 0)
	reportedC := s.finish(c, s.stack("c", c, bHead, "c.txt"), 0)
	s.review("c", reportedC, 0)

	view := s.view()
	for _, slot := range view.Tasks {
		if slot.Role == string(claim.RoleMerger) || strings.HasPrefix(slot.ID, "generated/") {
			t.Fatalf("a plan without a merge task has generated task %+v", slot)
		}
	}
	for _, reported := range []report.Receipt{reportedA, reportedB, reportedC} {
		if attestationAttempt(t, view, reported.Run).Delivered {
			t.Fatalf("attempt %s counts as delivered, though no task delivers it", reported.Run)
		}
	}
	if len(view.PullRequests) != 0 || len(s.github.written()) != 0 {
		t.Fatalf("a plan without a merge task has pull requests %+v and protected writes %+v, want none", view.PullRequests, s.github.written())
	}
	if n := taskRoleRuntimeStarts(s.r, claim.RoleMerger); n != 0 {
		t.Fatalf("the launcher started %d mergers for a plan without a merge task", n)
	}
}

func runUnchangedWorkWithAMergeTask(t *testing.T) {
	s := newMergeScenario(t)
	s.selectPlan(
		scenarioTask{id: "u", role: "implementer", reviewed: true, body: "Check whether the notes need a change."},
		scenarioTask{id: "mu", role: "joiner", needs: []string{"u"}, merges: true, body: "Deliver the work of u."},
		scenarioTask{id: "w1", role: "implementer", needs: []string{"u"}},
		scenarioTask{id: "w2", role: "implementer", needs: []string{"mu"}},
	)
	u := s.take("u", claim.RoleImplementer, "")
	prompt, err := runtime.ComposePrompt(lastLaunch(t, s.r.rt, u.worker.token).Prompt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, noChangeInstruction) {
		s.openPull(s.branchOf(u), s.base)
	}
	unchanged := u.submit(t, s.client, report.Facts{Summary: "The notes need no change.", Commit: s.base, Body: "{}"})
	u.worker.endTurn()
	if got := attestationAttempt(t, s.view(), unchanged.Run); got.Report == nil || got.Report.Commit != s.base {
		t.Fatalf("u's report names %+v, want the unchanged base %s it verified", got.Report, s.base)
	}
	s.review("u", unchanged, 0)
	w1 := s.take("w1", claim.RoleImplementer, "")
	s.requireInputs("w1", w1, unchanged)
	mu := s.take("mu", claim.Role("joiner"), "")
	s.requireInputs("mu", mu, unchanged)
	nothing := mu.submit(t, s.client, report.Facts{Summary: "The work of u has no change, so nothing needs merging.", Commit: s.base, Body: "{}"})
	mu.worker.endTurn()

	muKey := typedPlanSlot(t, s.view(), "mu").Key
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		slot := typedPlanSlot(t, s.view(), "w2")
		return slot.Ready || slot.LaunchReady || slot.Attempt != ""
	}) {
		t.Fatalf("w2, which names mu, did not become ready on mu's result without a change: %+v", typedPlanSlot(t, s.view(), "w2"))
	}
	w2 := s.take("w2", claim.RoleImplementer, "")
	s.requireInputs("w2", w2, nothing)
	view := s.view()
	for _, slot := range view.Tasks {
		if strings.HasPrefix(slot.ID, "generated/") && strings.HasSuffix(slot.ID, "/"+muKey) && (slot.Ready || slot.Attempt != "") {
			t.Fatalf("%s is offered, though mu recorded that nothing needs merging: %+v", slot.ID, slot)
		}
	}
	if len(view.PullRequests) != 0 || len(s.github.written()) != 0 {
		t.Fatalf("work without a change has pull requests %+v and protected writes %+v, want none", view.PullRequests, s.github.written())
	}
}

func (s *mergeScenario) requireInputs(id string, task attestationTask, inputs ...report.Receipt) {
	t := s.t
	t.Helper()
	var got, want []string
	for _, input := range attestationAttempt(t, s.view(), task.start.Run).Inputs {
		got = append(got, input.Attempt)
	}
	for _, input := range inputs {
		want = append(want, input.Run)
		if input.Commit != "" && !strings.Contains(task.message, input.Commit) {
			t.Fatalf("%s's first assignment does not name its input's reported %s: %q", id, input.Commit, task.message)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || task.start.Launch != 1 {
		t.Fatalf("%s started (launch %d) on inputs %v, want exactly %v", id, task.start.Launch, got, want)
	}
}

func (s *mergeScenario) stack(id string, task attestationTask, parent, path string) string {
	s.t.Helper()
	branch := s.branchOf(task)
	s.r.git.Run(s.r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, parent)
	head := s.r.repo.Commit(s.t, branch, map[string]string{path: "the work of " + id + "\n"}, "Make the change of "+id)
	s.heads[id] = head
	return head
}

func (s *mergeScenario) join(id string, task attestationTask, first, second string) string {
	t := s.t
	t.Helper()
	dir := s.r.repo.Dir()
	tree := strings.Fields(s.r.git.Run(dir, "git", "merge-tree", "--write-tree", first, second))[0]
	head := strings.TrimSpace(s.r.git.Run(dir, "git", "commit-tree", tree, "-p", first, "-p", second, "-m", "Join the inputs of "+id))
	s.r.git.Run(dir, "git", "update-ref", "refs/heads/"+s.branchOf(task), head)
	s.heads[id] = head
	return head
}
