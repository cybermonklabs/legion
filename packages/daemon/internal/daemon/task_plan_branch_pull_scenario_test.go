package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestABranchCheckHoldsOnlyCloseAndABoundReviewKeepsItsPullRequest follows two issues through the
// real daemon, the scratch Dispatch and a controlled runtime. In the first, a check scoped to A's
// branch gives B, which attests and carries A and alone merges, no check: B's merge is ready and
// delivers B, and once every task has finished the architect receives one notice naming the check,
// which still holds verified close. In the second, a review bound to a person's pull request starts
// at that pull request's head, a second binding of that pull request is refused naming the bound
// task, and a review with a prerequisite and no merge task starts once after its input and starts no
// merger.
func TestABranchCheckHoldsOnlyCloseAndABoundReviewKeepsItsPullRequest(t *testing.T) {
	t.Parallel()
	t.Run("a check scoped to A's branch", func(t *testing.T) {
		t.Parallel()
		branchOnlyCheck(t)
	})
	t.Run("reviews bound to a person's pull requests", func(t *testing.T) {
		t.Parallel()
		personsPullReviews(t)
	})
}

func branchOnlyCheck(t *testing.T) {
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="joiner" needs=%[1]q attests=%[1]q merges="true" workspace="worktree"}
Check A and carry it in B.
:::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review B.
:::
`, block+"a", block+"b"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan with a merge task for B alone: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)
	provider := deliveryDefaultBranch(r, base)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	branchOf := func(work attestationTask) string {
		t.Helper()
		name := briefBranch.FindStringSubmatch(work.message)
		if len(name) != 2 {
			t.Fatalf("the launch names no branch: %q", work.message)
		}
		return name[1]
	}

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	branchA := branchOf(a)
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#input-check surface="cli" run="go test ./..." branches=%q}
A passes its branch check.
:::
`, branchA))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "the change of A\n"}, "Implement A")
	resultA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()

	b := takeAttestationTask(r, client, "b", "joiner", "", 0)
	branchB := branchOf(b)
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branchB, headA)
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "the change of B\n"}, "Carry A in B")
	_, pullB := attestationPull(r, branchB, headB, base)
	resultB := b.submit(t, client, report.Facts{Summary: "A passes, and B carries it.", Commit: headB, Verdict: "pass", Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pullB}})
	b.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, headB, pullB)
	passB := review.submit(t, client, report.Facts{Summary: "B passes review.", Commit: headB, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()

	current := view()
	keyA, keyB := typedPlanSlot(t, current, "a").Key, typedPlanSlot(t, current, "b").Key
	mergerB := fmt.Sprintf("generated/merger/%d/%s", current.Plan.Generation, keyB)
	t.Run("B's merge is ready while A's branch check has no pass", func(t *testing.T) {
		var slots []dispatch.WorkflowTaskSlot
		if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
			slots = view().Tasks
			return slices.ContainsFunc(slots, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == mergerB && slot.LaunchReady })
		}) {
			t.Fatalf("the check scoped to A's branch holds B's merge: B's merger %s is not ready in %+v", mergerB, slots)
		}
		ready := view()
		if pass := attestationAttempt(t, ready, resultB.Run); !pass.PassStands || !slices.Equal(pass.Independent, []string{keyA}) {
			t.Errorf("B does not stand as A's independent pass: %+v", pass)
		}
		if pass := attestationAttempt(t, ready, passB.Run); !pass.PassStands || !slices.Equal(pass.Independent, []string{keyB}) {
			t.Errorf("B lacks its own independent pass: %+v", pass)
		}
		if slices.ContainsFunc(ready.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Serves != nil && *slot.Serves == keyA && slot.Role == "merger"
		}) {
			t.Errorf("A, which does not merge, gained a merger: %+v", ready.Tasks)
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	merger := takeAttestationTask(r, client, mergerB, claim.RoleMerger, headB, pullB)
	merged := deliveryProtectedMerge(r, client, provider, branchB, pullB, headB)
	merger.submit(t, client, report.Facts{Summary: "Merged B.", Commit: headB,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pullB, MergeCommit: merged}})
	merger.worker.endTurn()

	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	refusals := func() []record.Notice {
		var notices []record.Notice
		for _, published := range r.notices.acceptedOn(topic) {
			var notice record.Notice
			if json.Unmarshal([]byte(published.Payload), &notice) == nil && notice.Kind == "close-refused" {
				notices = append(notices, notice)
			}
		}
		return notices
	}
	t.Run("the architect receives one notice naming the missing check, which still holds close", func(t *testing.T) {
		if !testwait.Holds(20*time.Second, testwait.Poll, func() bool { return len(refusals()) != 0 }) {
			t.Fatalf("the architect received no close-refused notice after every task finished: %+v", r.notices.acceptedOn(topic))
		}
		if testwait.Holds(3*time.Second, testwait.Poll, func() bool { return len(refusals()) > 1 }) {
			t.Errorf("the architect received %d close-refused notices, want one", len(refusals()))
		}
		if notices := refusals(); !strings.Contains(notices[0].Reason, "CLOSE_CHECK_PENDING") || !strings.Contains(notices[0].Reason, "input-check") {
			t.Errorf("the close-refused notice does not name the missing check input-check: %+v", notices[0])
		}
		delivered := view()
		if !attestationAttempt(t, delivered, resultB.Run).Delivered || r.repo.Head(t, "main") != merged {
			t.Errorf("B's protected merge %s did not deliver B: %+v", merged, attestationAttempt(t, delivered, resultB.Run))
		}
		state, err := client.ReadCloseState(t.Context(), r.key)
		if err != nil || state.State != "open" || len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_CHECK_PENDING" ||
			!strings.Contains(fmt.Sprintf("%+v", state.Blockers[0]), "input-check") {
			t.Errorf("the close of the delivered issue is %+v (%v), want it held open by the missing input-check alone", state, err)
		}
	})
}

func personsPullReviews(t *testing.T) {
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	headN := r.repo.Commit(t, "person-change", map[string]string{"person.txt": "a person's change\n"}, "A person's change")
	_, pullN := attestationPull(r, "person-change", headN, base)
	headM := r.repo.Commit(t, "person-other-change", map[string]string{"other.txt": "a person's other change\n"}, "A person's other change")
	_, pullM := attestationPull(r, "person-other-change", headM, base)
	pullURL := func(number int) string { return fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number) }
	plan := fmt.Sprintf(`:::plan_task{#person-review role="reviewer" pull_request=%q}
Review the person's pull request.
:::

:::plan_task{#prep role="reviewer" merges="false"}
Prepare the second review.
:::

:::plan_task{#pull-review role="reviewer" needs=%q pull_request=%q merges="false"}
Review the person's other pull request after the preparation.
:::
`, pullURL(pullN), "dispatch://"+r.key+"/artifact/plan-md#b-prep", pullURL(pullM))
	artifact := r.document("plan.md", plan)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan of reviews bound to pull requests: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	starts := func(worker *stepClaimant) int {
		count := 0
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == worker.token {
				count++
			}
		}
		return count
	}

	bound := takeAttestationTask(r, client, "person-review", claim.RoleReviewer, headN, pullN)
	t.Run("the bound review starts at the person's pull request and its exact head", func(t *testing.T) {
		started := view()
		attempt := attestationAttempt(t, started, bound.start.Run)
		if !strings.EqualFold(bound.placement.Repository, liveRepo) || bound.placement.PullRequest != pullN || bound.placement.Revision != headN ||
			bound.placement.RepositoryID <= 0 || bound.placement.PullID <= 0 || len(attempt.Launches) != 1 || starts(bound.worker) != 1 {
			t.Errorf("the bound review started at %+v with launches %+v and %d process starts, want one start at %s#%d head %s",
				bound.placement, attempt.Launches, starts(bound.worker), liveRepo, pullN, headN)
		}
		if !slices.ContainsFunc(started.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == pullN && p.Head == headN && p.RepositoryID == bound.placement.RepositoryID && p.PullID == bound.placement.PullID
		}) {
			t.Errorf("Dispatch does not record the bound pull request #%d at %s: %+v", pullN, headN, started.PullRequests)
		}
	})

	before := view()
	second := strings.Replace(plan, "#person-review role=\"reviewer\"", "#another-review role=\"reviewer\"", 1)
	if edited := r.upload("plan.md", second, r.live(artifact).Token).id; edited != artifact {
		t.Fatalf("the second binding went to document %s, want %s", edited, artifact)
	}
	status, body := r.registerPlan(artifact, 2)
	t.Run("a second binding of the bound pull request is refused naming the bound task", func(t *testing.T) {
		if status != http.StatusBadRequest || !strings.Contains(body, "PLAN_INPUT") || !strings.Contains(body, fmt.Sprintf("%s#%d", liveRepo, pullN)) ||
			!strings.Contains(body, "person-review") {
			t.Errorf("the second binding of %s#%d answered HTTP %d %s, want 400 PLAN_INPUT naming the bound task person-review", liveRepo, pullN, status, body)
		}
		after := view()
		if !reflect.DeepEqual(after.Plan, before.Plan) || typedPlanSlot(t, after, "person-review").Attempt != bound.start.Run ||
			!reflect.DeepEqual(after.PullRequests, before.PullRequests) {
			t.Errorf("the refused binding changed the selected plan or its bindings: before %+v %+v, after %+v %+v",
				before.Plan, before.PullRequests, after.Plan, after.PullRequests)
		}
	})

	requireTaskNotStarted(r, view(), "pull-review")
	prep := takeAttestationTask(r, client, "prep", claim.RoleReviewer, "", 0)
	t.Run("the review with a prerequisite does not start before its input", func(t *testing.T) {
		if testwait.Holds(2*time.Second, testwait.Poll, func() bool {
			slot := typedPlanSlot(t, view(), "pull-review")
			return slot.Ready || slot.LaunchReady || slot.Attempt != ""
		}) {
			t.Errorf("the review of pull request #%d started before its prerequisite passed: %+v", pullM, typedPlanSlot(t, view(), "pull-review"))
		}
	})
	prepared := prep.submit(t, client, report.Facts{Summary: "The preparation passes.", Commit: prep.placement.Revision, Verdict: "pass", Body: "{}"})
	prep.worker.endTurn()
	pullReview := takeAttestationTask(r, client, "pull-review", claim.RoleReviewer, headM, pullM)
	reviewed := pullReview.submit(t, client, report.Facts{Summary: "The person's other change passes review.", Commit: headM, Verdict: "pass", Body: "{}"})
	pullReview.worker.endTurn()
	t.Run("the review with a prerequisite starts once after its input and starts no merger", func(t *testing.T) {
		requireAttestationInputs(t, view(), pullReview.start.Run, []dispatch.WorkflowInput{{Attempt: prepared.Run}})
		key := typedPlanSlot(t, view(), "pull-review").Key
		if testwait.Holds(5*time.Second, testwait.Poll, func() bool {
			return slices.ContainsFunc(view().Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Serves != nil && *slot.Serves == key })
		}) {
			t.Errorf("the review with no merge task gained a task that serves it: %+v", view().Tasks)
		}
		checked := view()
		if attempt := attestationAttempt(t, checked, pullReview.start.Run); len(attempt.Launches) != 1 || starts(pullReview.worker) != 1 ||
			!attestationAttempt(t, checked, reviewed.Run).PassStands || pullReview.placement.PullRequest != pullM ||
			pullReview.placement.Revision != headM || taskRoleRuntimeStarts(r, claim.RoleMerger) != 0 {
			t.Errorf("the review of pull request #%d started %d times with launches %+v and the runtime started %d mergers, want one start and no merger",
				pullM, starts(pullReview.worker), attempt.Launches, taskRoleRuntimeStarts(r, claim.RoleMerger))
		}
	})
}
