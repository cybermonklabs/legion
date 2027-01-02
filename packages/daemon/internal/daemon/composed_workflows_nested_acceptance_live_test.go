//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// nestedChild is a parent issue whose task f is bound to its existing child issue and whose task h
// needs f, with the child's own plan selected before the daemon boots.
type nestedChild struct {
	f             *composedOutside
	parent, child scratchIssue
	listener      *statesListener
	starts        []composedWorkerStart
	receipts      []report.Receipt
	commits       map[string]string
}

func newNestedChild(f *composedOutside, label string, listener *statesListener) *nestedChild {
	n := &nestedChild{f: f, listener: listener}
	n.parent = f.issue(f.home, "Parent of the "+label, "backlog", "")
	n.child = f.issue(f.home, "Child of the "+label, "backlog", n.parent.Key)
	delegated := map[string]any{"id": "f", "role": "implementer", "child_issue": n.child.Key, "merges": false}
	f.selectAs(label+"-parent-plan", composedTeam{rig: f.home}, n.parent.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, delegated, composedOutsideTask("h", "f")), http.StatusOK)
	return n
}

// joined makes the child's inputs f1 and f2 on branches of their own and its join of both on a pull
// request, and selects the child's plan of those tasks, their independent reviews, the join's check
// and the extra tasks.
func (n *nestedChild) joined(label string, extra ...map[string]any) composedPull {
	f, t := n.f, n.f.t
	n.commits = map[string]string{
		"f1": f.gitHome.Commit(t, label+"-f1", map[string]string{label + "-f1.txt": "input of f1\n"}, "Produce f1"),
		"f2": f.gitHome.Commit(t, label+"-f2", map[string]string{label + "-f2.txt": "input of f2\n"}, "Produce f2"),
	}
	first := n.commits["f1"]
	f.sourceGitHub("branch the join of "+label, http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/" + label + "-join", "sha": first}, http.StatusCreated)
	var merged struct {
		SHA string `json:"sha"`
	}
	if answer := f.sourceGitHub("join f2 into f1 for "+label, http.MethodPost, "/merges", map[string]string{"head": label + "-f2", "base": label + "-join"}, http.StatusCreated); json.Unmarshal(answer, &merged) != nil || merged.SHA == "" {
		t.Fatalf("the join of %s has no commit: %s", label, answer)
	}
	pull := f.openDeliveryPullAt(n.listener, n.child.Key, label+"-join", "main", merged.SHA)
	join := composedTaskAs("j", "joiner", "f1", "f2")
	join["merges"], join["repository"], join["pull_request"] = true, composedSourceRepo, pull.number
	tasks := append([]map[string]any{composedOutsideTask("f1"), composedOutsideTask("f2"),
		nestedCheck("f1-review", "reviewer", "f1"), nestedCheck("f2-review", "reviewer", "f2"), join, nestedCheck("j-check", "tester", "j")}, extra...)
	f.ownerPlan(label+"-child-plan", n.child.Key, f.document(n.child.Key, nestedIDs(tasks)...), 1, tasks...)
	return pull
}

// admit boots nothing; it admits the parent and the child, each under its own architect.
func (n *nestedChild) admit() {
	f := n.f
	f.admitWithApprovedSpec(f.home, n.parent)
	f.admitPlannedChild(f.home, n.child)
	f.home.admitted(n.child.Key)
	f.home.ready(n.child.Key)
	if parent, child := f.home.architects[n.parent.Key], f.home.architects[n.child.Key]; parent.session == "" || child.session == "" || parent.session == child.session {
		f.t.Fatalf("the parent and the child run under architects %q and %q, want one of each issue's own", parent.session, child.session)
	}
}

// runInputs runs f1 and f2 at once, each reporting its own commit, then their reviews.
func (n *nestedChild) runInputs() {
	f, t := n.f, n.f.t
	one := f.worker(f.home, n.child.Key, claim.RoleImplementer)
	two := f.worker(f.home, n.child.Key, claim.RoleImplementer, one.start.Claim)
	n.starts = append(n.starts, one.start, two.start)
	started := f.workflow("inputs-at-once", n.child.Key)
	commits := map[string]string{}
	for _, id := range []string{"f1", "f2"} {
		commits[started.slot(t, id).Attempt] = n.commits[id]
	}
	for _, w := range []composedWorker{one, two} {
		commit, found := commits[w.start.Attempt]
		if !found {
			t.Fatalf("the input worker %s holds neither f1 nor f2 of %s", w.start.Attempt, n.child.Key)
		}
		n.receipts = append(n.receipts, f.report(w, report.Facts{Summary: "An input is ready", Commit: commit, Body: `{}`}))
	}
	first := f.worker(f.home, n.child.Key, claim.RoleReviewer)
	second := f.worker(f.home, n.child.Key, claim.RoleReviewer, first.start.Claim)
	reviews := f.workflow("input-reviews", n.child.Key)
	for _, w := range []composedWorker{first, second} {
		commit := n.commits["f1"]
		if w.start.Attempt == reviews.slot(t, "f2-review").Attempt {
			commit = n.commits["f2"]
		}
		n.starts = append(n.starts, w.start)
		n.receipts = append(n.receipts, f.report(w, report.Facts{Summary: "The input passes", Verdict: "pass", Commit: commit, Body: `{}`}))
	}
}

// requireWaiting fails if the parent's task h has left its wait, or the task f bound to the child
// counts as done, while the child is still open.
func (n *nestedChild) requireWaiting(label string) {
	n.f.assertChildWaiting(label, n.parent.Key, "h", n.child.Key)
}

// merge runs the generated merge task of task id of the child and lands pull through it. The merge
// task reports once Dispatch has credited each joined input to the landed merge, as a merge task
// reports only after Dispatch's post-merge read of the joined content.
func (n *nestedChild) merge(label, id string, pull composedPull, joined ...string) composedFinalization {
	f := n.f
	merger := f.workerFor(f.home, n.child.Key, claim.RoleMerger, nestedServedBy(f, n.child.Key, id, "merger").Key)
	n.starts = append(n.starts, merger.start)
	landed := f.landDeliveryPull(n.listener, label, pull, true)
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		view := f.workflow(label+"-joined-credit", n.child.Key)
		return !slices.ContainsFunc(joined, func(input string) bool { return !nestedAttemptOf(f.t, view, input).Delivered })
	}) {
		attempts, _ := json.Marshal(f.workflow(label+"-joined-uncredited", n.child.Key).Attempts)
		f.t.Fatalf("UNKNOWN: Dispatch did not credit the joined inputs %v to the landed merge of %s within 20s: %s", joined, id, attempts)
	}
	n.receipts = append(n.receipts, f.report(merger, report.Facts{Summary: "Merged " + id, Commit: pull.head,
		PullRequest: &report.ResultPullRequest{Repository: composedSourceRepo, Number: pull.number, MergeCommit: landed.Merge}}))
	return landed
}

// composedNestedAcceptance runs a child whose join of its two inputs needs the acceptance of the
// child's own architect before its merge. The child's architect records the acceptance; the
// parent's architect runs none for f; the join merges only after the acceptance, and h starts
// after the child's verified close.
func composedNestedAcceptance(t *testing.T) {
	f := newComposedOutside(t, "nested-acceptance")
	n := newNestedChild(f, "accepted", f.deliveryListener())
	owner := composedTaskAs(composedReviewOwner, "acceptance", "j-check")
	owner["agent"], owner["attests"] = "owner", []string{"j-check"}
	pull := n.joined("accepted", owner)
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(n.child.Key), composedSourceRepo)
	f.home.boot()
	n.admit()
	prompts := f.watchOwnerPrompts(n.child.Key)
	n.runInputs()

	joiner := f.workerFor(f.home, n.child.Key, claim.RoleImplementer, f.workflow("accepted-join-ready", n.child.Key).slot(t, "j").Key)
	n.starts = append(n.starts, joiner.start)
	joined := f.report(joiner, report.Facts{Summary: "Joined f1 and f2", Commit: pull.head, PullRequest: pull.result(), Body: `{}`})
	checkStart, checked := nestedPassCheck(f, n.child.Key, pull, "j-check")
	n.starts, n.receipts = append(n.starts, checkStart), append(n.receipts, joined, checked)
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool {
		merger, found := nestedGenerated(f, n.child.Key, "j", "merger")
		return found && (merger.Ready || merger.Attempt != "")
	}) {
		t.Fatal("the merge task of the child's join was ready or started before the child's architect accepted the join")
	}
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		return nestedSnapshotSlot(f, n.child.Key, composedReviewOwner).Attempt != ""
	}) {
		tasks, _ := json.Marshal(nestedSnapshot(f, "acceptance-unstarted", n.child.Key).Tasks)
		t.Fatalf("the acceptance of the child's architect did not start after the join's check passed: %s", tasks)
	}
	frame := f.observeOwnerAcceptance("child-acceptance", pull, checked, prompts)
	accepted := f.reportOwnerAcceptance(pull, frame)
	childArchitect, parentArchitect := f.home.architects[n.child.Key].session, f.home.architects[n.parent.Key].session
	view := f.workflow("accepted-by-child-architect", n.child.Key)
	acceptance := nestedAttempt(t, view, accepted.Run)
	if accepted.Session != childArchitect || accepted.Session == parentArchitect || acceptance.Report == nil || acceptance.Report.ID != accepted.ID ||
		acceptance.Report.Session != childArchitect || !acceptance.PassStands {
		t.Fatalf("Dispatch holds the child's acceptance %+v by %s, want the pass of the child's architect %s, not the parent's %s",
			acceptance.Report, accepted.Session, childArchitect, parentArchitect)
	}
	joinAttempt := nestedAttempt(t, view, joined.Run)
	if joinAttempt.Report == nil || joinAttempt.Report.PullRequest == nil || joinAttempt.Report.PullRequest.Repository != composedSourceRepo ||
		joinAttempt.Report.PullRequest.Number != pull.number || joinAttempt.Report.Commit != pull.head ||
		!slices.ContainsFunc(view.PullRequests, func(observed composedOutsidePull) bool {
			return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
		}) {
		t.Fatalf("Dispatch does not hold the child's pull request %s#%d at %s as the join's evidence: %+v, %+v",
			composedSourceRepo, pull.number, pull.head, joinAttempt.Report, view.PullRequests)
	}
	var parentView dispatch.WorkflowSnapshot
	body := f.callWith(f.clients[f.home], "parent-runs-no-acceptance", http.MethodGet, "/api/v2/issues/"+n.parent.Key+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(body, &parentView); err != nil {
		t.Fatal(err)
	}
	for _, slot := range parentView.Tasks {
		if slot.Role == "acceptance" {
			t.Fatalf("the parent %s runs an acceptance %s of its own: %s", n.parent.Key, slot.Key, body)
		}
	}
	for _, launch := range f.workerRuntimes[f.home].launchesFor(n.parent.Key) {
		if launch.spec.Role == "acceptance" {
			t.Fatalf("the daemon launched an acceptance on the parent %s: %+v", n.parent.Key, launch.spec)
		}
	}

	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the merge task of the child's join to be ready after the child architect's acceptance", func() bool {
		merger, found := nestedGenerated(f, n.child.Key, "j", "merger")
		return found && (merger.Ready || merger.Attempt != "")
	})
	n.requireWaiting("h-before-accepted-merge")
	n.merge("accepted-protected", "j", pull, "f1", "f2")
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		return len(f.readClose("accepted-close-blockers", n.child.Key).Blockers) == 0
	}) {
		t.Fatalf("UNKNOWN: Dispatch did not count the accepted join as the child's delivery: %+v", f.readClose("accepted-close-blockers", n.child.Key))
	}
	evidence := f.verifyClose(composedTeam{rig: f.home, issue: n.child.Key})
	consumer := f.workerFor(f.home, n.parent.Key, claim.RoleImplementer, f.workflow("accepted-h", n.parent.Key).slot(t, "h").Key)
	resumed := f.workflow("accepted-h-started", n.parent.Key)
	f.assertStart(consumer, n.parent.Key, resumed.slot(t, "h"))
	assertComposedChildInput(t, resumed, consumer, n.child.Key, evidence)
	n.starts = append(n.starts, consumer.start)
	f.finish(n.starts, n.receipts)
}

// composedNestedFreshCopies runs two fresh parents with delegated children. The first child
// delivers through two protected merges while its agreed check is open, so f and h stay pending;
// the second child is cancelled by the parent's architect, which completes no task of the parent.
func composedNestedFreshCopies(t *testing.T) {
	f := newComposedOutside(t, "nested-fresh-copies")
	listener := f.deliveryListener()
	twice := newNestedChild(f, "two-merge", listener)
	left := f.openDeliveryPullAt(listener, twice.child.Key, "two-merge-left", "main",
		f.gitHome.Commit(t, "two-merge-left", map[string]string{"left.txt": "left\n"}, "Produce the left change"))
	right := f.openDeliveryPullAt(listener, twice.child.Key, "two-merge-right", "main",
		f.gitHome.Commit(t, "two-merge-right", map[string]string{"right.txt": "right\n"}, "Produce the right change"))
	tasks := []map[string]any{}
	for _, change := range []struct {
		id   string
		pull composedPull
	}{{"left", left}, {"right", right}} {
		work := composedOutsideTask(change.id)
		work["merges"], work["repository"], work["pull_request"] = true, composedSourceRepo, change.pull.number
		tasks = append(tasks, work, nestedCheck(change.id+"-check", "tester", change.id))
	}
	tasks = append(tasks, composedTaskAs("verify", "tester", "left", "right"))
	f.ownerPlan("two-merge-child-plan", twice.child.Key, f.document(twice.child.Key, nestedIDs(tasks)...), 1, tasks...)
	cancelled := newNestedChild(f, "cancelled", listener)
	f.ownerPlan("cancelled-child-plan", cancelled.child.Key, f.document(cancelled.child.Key, "work"), 1, composedOutsideTask("work"))

	f.home.boot()
	twice.admit()
	for _, change := range []struct {
		id   string
		pull composedPull
	}{{"left", left}, {"right", right}} {
		id, pull := change.id, change.pull
		w := f.workerFor(f.home, twice.child.Key, claim.RoleImplementer, f.workflow("two-merge-"+id+"-ready", twice.child.Key).slot(t, id).Key)
		twice.starts = append(twice.starts, w.start)
		twice.receipts = append(twice.receipts, f.report(w, report.Facts{Summary: "The " + id + " change is ready", Commit: pull.head, PullRequest: pull.result(), Body: `{}`}))
		checkStart, checked := nestedPassCheck(f, twice.child.Key, pull, id+"-check")
		twice.starts, twice.receipts = append(twice.starts, checkStart), append(twice.receipts, checked)
		twice.requireWaiting("two-merge-before-" + id)
		twice.merge("two-merge-"+id, id, pull)
		twice.requireWaiting("two-merge-after-" + id)
	}
	verifier := f.workerFor(f.home, twice.child.Key, claim.RoleTester, f.workflow("two-merge-verify", twice.child.Key).slot(t, "verify").Key)
	twice.starts = append(twice.starts, verifier.start)
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool {
		h := f.workflow("two-merge-h-while-verification-open", twice.parent.Key).slot(t, "h")
		return h.Ready || h.Attempt != "" || f.readClose("two-merge-child-while-verification-open", twice.child.Key).State == "closed"
	}) {
		t.Fatal("the child closed or h started after both protected merges while the child's verification was open")
	}
	twice.receipts = append(twice.receipts, f.report(verifier, report.Facts{Summary: "Both merges pass", Verdict: "pass", Commit: f.gitHome.Head(t, "main"), Body: `{}`}))
	evidence := f.verifyClose(composedTeam{rig: f.home, issue: twice.child.Key})
	consumer := f.workerFor(f.home, twice.parent.Key, claim.RoleImplementer, f.workflow("two-merge-h", twice.parent.Key).slot(t, "h").Key)
	resumed := f.workflow("two-merge-h-started", twice.parent.Key)
	f.assertStart(consumer, twice.parent.Key, resumed.slot(t, "h"))
	assertComposedChildInput(t, resumed, consumer, twice.child.Key, evidence)
	if done := nestedDelegated(f, "two-merge-f-done", twice.parent.Key, twice.child.Key); done.ChildClosedSeq == nil || done.State != "done" {
		t.Fatalf("h started while the parent does not count f done on the child's verified close: %+v", done)
	}
	twice.starts = append(twice.starts, consumer.start)

	cancelled.admit()
	work := f.worker(f.home, cancelled.child.Key, claim.RoleImplementer)
	cancelled.starts = append(cancelled.starts, work.start)
	client, session := f.architectClient(composedTeam{rig: f.home, issue: cancelled.parent.Key})
	state := f.readClose("cancel-basis", cancelled.child.Key)
	answer := f.callWith(client, "parent-architect-cancels-child", http.MethodPost, "/api/v2/issues/"+cancelled.child.Key+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": *state.Revision, "reason": "The parent no longer wants the work.",
		"actor": map[string]string{"kind": "session", "id": session},
	}, http.StatusOK)
	if closed := f.readClose("cancelled-child", cancelled.child.Key); closed.State != "closed" || closed.Disposition == nil || *closed.Disposition != "cancelled" {
		t.Fatalf("the parent's architect did not cancel the child: %s, %+v", answer, closed)
	}
	var seen string
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool {
		h := f.workflow("cancelled-child-parent", cancelled.parent.Key).slot(t, "h")
		slot, _ := json.Marshal(h)
		seen = string(slot)
		return h.Ready || h.Attempt != ""
	}) {
		t.Fatalf("h left its wait after the child was cancelled: %s", seen)
	}
	after := nestedDelegated(f, "cancelled-child-delegated", cancelled.parent.Key, cancelled.child.Key)
	f.finish(append(twice.starts, cancelled.starts...), twice.receipts)
	t.Run("cancel-leaves-f-open", func(t *testing.T) {
		if after.State == "done" {
			slot, _ := json.Marshal(after)
			t.Errorf("Dispatch counts the delegated task f done after its child %s was cancelled, not verified: %s", cancelled.child.Key, slot)
		}
	})
}
