package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const prodCTVerification = `:::check{#protected when="after_merge" surface="cli" run="go test ./internal/widgets/" negative_control="Revert the delivered change and the check fails."}
The delivered change works on the protected branch.
:::

:::check{#other when="after_merge" surface="cli" run="go test -run Other ./internal/widgets/" negative_control="Revert the delivered change and this check fails too."}
The delivered change also works when it is checked on its own.
:::
`

type prodCTIssue struct {
	s        *productionStory
	key      string
	branch   string
	base     string
	head     string
	number   int
	artifact string
	version  int
	began    time.Time
}

// TestAnAddedCheckTaskSettlesOnlyOnItsAssignedResultAtTheProtectedMerge adds two check tasks to a
// reviewed delivery through the daemon's relay, one with no role and one with the implementation
// role, and follows each from its one launch on the named merge to one settlement and one close.
func TestAnAddedCheckTaskSettlesOnlyOnItsAssignedResultAtTheProtectedMerge(t *testing.T) {
	t.Parallel()
	s := newProductionStory(t, 1)
	r := s.r
	i := prodCTOpen(s, r.issues[0].key)

	i.relayed(i.reviewed())
	approveTypedPlan(r)
	added := i.reviewed() + i.checker("verify", "", "protected", "", i.ref("deliver")) +
		i.checker("explicit", "implementer", "other", "", i.ref("deliver"))
	selected := i.relayed(added)
	i.requireCheckTask(selected, "verify", "reviewer", "protected")
	i.requireCheckTask(selected, "explicit", "implementer", "other")
	i.stage("selected the added check tasks through the relay")

	work := i.throughReview("verify", "explicit")
	merged := i.deliverReviewed(work, "verify", "explicit")
	verify := i.launched("verify", claim.RoleReviewer, merged, work)
	explicit := i.launched("explicit", claim.RoleImplementer, merged, work)
	i.stage("launched both check tasks on the protected merge")

	reverse := i.reviewed() + i.checker("verify", "", "protected", fmt.Sprintf(" attests=%q", i.ref("work")), i.ref("deliver")) +
		i.checker("explicit", "implementer", "other", "", i.ref("deliver"))
	status, body := i.relay(reverse)
	i.refused("the relay of a check task that attests its merged work", status, body, "verify",
		"cannot attest its implementation input work", selected)

	quiet := i.report(explicit, merged, "")
	i.pending(explicit, quiet, string(report.TaskWaiting), "after its report with no verdict")
	receipt := i.report(verify, merged, "pass")
	original := i.pending(verify, receipt, string(report.TaskWaiting), "after its pass report")
	i.stage("both reports wait on the protected revision")

	retargeted := i.relayed(i.reviewed() + i.checker("verify", "", "other", "", i.ref("deliver")) +
		i.checker("explicit", "implementer", "other", "", i.ref("deliver")))
	i.requireCheckTask(retargeted, "verify", "reviewer", "other")
	i.requireOriginal(verify, receipt, original, string(report.TaskWaiting), "after the edit that selects check other")

	i.result(verify.saved.Session, "other", merged, "pass")
	i.pending(verify, receipt, string(report.TaskWaiting), "after its agent's pass of the other check on the protected revision")
	i.result(verify.saved.Session, "protected", i.head, "pass")
	i.pending(verify, receipt, string(report.TaskWaiting), "after its agent's pass of its check on the pull head")
	_, exact := i.result(verify.saved.Session, "protected", merged, "pass")
	i.settles(verify, receipt, exact)
	i.requireOriginal(verify, receipt, original, string(report.TaskPass), "after its settlement")
	_, other := i.result(explicit.saved.Session, "other", merged, "pass")
	i.settles(explicit, quiet, other)
	i.stage("each check task settled once")

	s.verifiedOnce(i.key)
	i.closedAfter("verify", exact)
	i.closedAfter("explicit", other)
	latest := *readTypedPlan(t, s.client, i.key).Plan
	s.noAddedTester(i.key, latest, 0)
	i.onceEach(verify, explicit)
	s.replay(i.key)
	s.verifiedOnce(i.key)
	i.closedAfter("verify", exact)
	i.closedAfter("explicit", other)
	s.noAddedTester(i.key, latest, 0)
	i.onceEach(verify, explicit)
	i.stage("replayed the issue's reports")
}

// TestACheckTaskInTheInitialPlanSettlesOnItsEarlierResultThroughDispatchsWriter selects the same
// check tasks in the first plan through Dispatch's plan writer, with the daemon's proven identity and
// an explicit task list. The task with no role has its agent's result before its report; the
// implementation task reports first.
func TestACheckTaskInTheInitialPlanSettlesOnItsEarlierResultThroughDispatchsWriter(t *testing.T) {
	t.Parallel()
	s := newProductionStory(t, 1)
	r := s.r
	i := prodCTOpen(s, r.issues[0].key)

	document := func(check string) string {
		return i.reviewed() + i.checker("verify", "", check, "", i.ref("deliver")) +
			i.checker("explicit", "implementer", "other", "", i.ref("deliver"))
	}
	tasks := i.reviewedTasks(prodCTPlanTask("verify", "", "", []string{"deliver"}),
		prodCTPlanTask("explicit", "implementer", "", []string{"deliver"}))
	i.upload(document("protected"))
	if status, body := i.written(dispatch.ExplicitMerges, tasks); status != http.StatusOK {
		t.Fatalf("Dispatch's writer answered the selection of the initial plan with %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	selected := i.selected(i.version)
	i.requireCheckTask(selected, "verify", "reviewer", "protected")
	i.requireCheckTask(selected, "explicit", "implementer", "other")
	i.stage("selected the initial plan through Dispatch's writer")

	work := i.throughReview("verify", "explicit")
	merged := i.deliverReviewed(work, "verify", "explicit")
	verify := i.launched("verify", claim.RoleReviewer, merged, work)
	explicit := i.launched("explicit", claim.RoleImplementer, merged, work)
	i.stage("launched both check tasks on the protected merge")

	_, early := i.result(verify.saved.Session, "protected", merged, "pass")
	if attempt := attestationAttempt(t, readTypedPlan(t, s.client, i.key), verify.start.Run); attempt.Report != nil ||
		attempt.Decision != "" || attempt.PassStands {
		t.Fatalf("task verify settled before its agent reported: %+v", attempt)
	}
	receipt := i.report(verify, merged, "pass")
	i.settles(verify, receipt, early)
	settled := attestationAttempt(t, readTypedPlan(t, s.client, i.key), verify.start.Run)
	quiet := i.report(explicit, merged, "pass")
	i.pending(explicit, quiet, string(report.TaskWaiting), "after its pass report")
	i.stage("the earlier result settled verify at its report; explicit waits")

	i.upload(document("other"))
	if status, body := i.written(dispatch.ExplicitMerges, tasks); status != http.StatusOK {
		t.Fatalf("Dispatch's writer answered the edit that selects check other with %d %s, want 200", status, body)
	}
	i.requireCheckTask(i.selected(i.version), "verify", "reviewer", "other")
	i.requireOriginal(verify, receipt, settled, string(report.TaskPass), "after Dispatch's writer selects check other")
	i.result(explicit.saved.Session, "protected", merged, "pass")
	i.pending(explicit, quiet, string(report.TaskWaiting), "after its agent's pass of the other check on the protected revision")
	_, other := i.result(explicit.saved.Session, "other", merged, "pass")
	i.settles(explicit, quiet, other)

	s.verifiedOnce(i.key)
	i.closedAfter("verify", early)
	i.closedAfter("explicit", other)
	latest := *readTypedPlan(t, s.client, i.key).Plan
	s.noAddedTester(i.key, latest, 0)
	i.onceEach(verify, explicit)
	s.replay(i.key)
	s.verifiedOnce(i.key)
	i.closedAfter("verify", early)
	i.closedAfter("explicit", other)
	s.noAddedTester(i.key, latest, 0)
	i.onceEach(verify, explicit)
	i.stage("replayed the issue's reports")
}

// TestBothPlanWritersRefuseACheckTaskWithoutOneNamedMerge refuses, through the daemon's relay and
// Dispatch's plan writer, each check task that has no direct merge, two direct merges in either
// order, an edge that attests the merged work, or a merge that waits on the check, and a check in a
// document with no task roles. The corrected plan starts its check and its join of both merges.
func TestBothPlanWritersRefuseACheckTaskWithoutOneNamedMerge(t *testing.T) {
	t.Parallel()
	s := newProductionStory(t, 1)
	r := s.r
	i := prodCTOpen(s, r.issues[0].key)
	sideBranch := i.branch + ".side"
	sideHead := r.repo.Commit(t, sideBranch, map[string]string{"side.txt": "the side change\n"}, "Implement the side change")
	sideNumber := s.pull(sideBranch, sideHead, i.base)

	merges := prodCTTask("work", ` role="implementer" workspace="worktree"`, "Implement the change.") +
		prodCTTask("review", fmt.Sprintf(` role="reviewer" needs=%q attests=%q`, i.ref("work"), i.ref("work")), "Review the change.") +
		prodCTTask("deliver", fmt.Sprintf(` role="merger" merge_of="work" needs=%q`, i.ref("review")), "Merge the change.") +
		prodCTTask("side-work", ` role="implementer" workspace="worktree"`, "Implement the side change.") +
		prodCTTask("side-review", fmt.Sprintf(` role="reviewer" needs=%q attests=%q`, i.ref("side-work"), i.ref("side-work")), "Review the side change.") +
		prodCTTask("side-delivery", fmt.Sprintf(` role="merger" merge_of="side-work" needs=%q`, i.ref("side-review")), "Merge the side change.")
	mergeTasks := []dispatch.WorkflowTask{
		prodCTPlanTask("work", "implementer", "", nil),
		prodCTPlanTask("review", "reviewer", "", []string{"work"}, "work"),
		prodCTPlanTask("deliver", "merger", "work", []string{"review"}),
		prodCTPlanTask("side-work", "implementer", "", nil),
		prodCTPlanTask("side-review", "reviewer", "", []string{"side-work"}, "side-work"),
		prodCTPlanTask("side-delivery", "merger", "side-work", []string{"side-review"}),
	}
	held := i.relayed(merges)
	approveTypedPlan(r)
	prep := prodCTTask("prep", ` role="implementer" workspace="worktree"`, "Prepare the check's fixture.")
	prepTask := prodCTPlanTask("prep", "implementer", "", nil)
	for _, arm := range []struct {
		name, markdown, cause string
		tasks                 []dispatch.WorkflowTask
		absent                []string
	}{
		{"no direct merge", merges + prep + i.checker("verify", "", "protected", "", i.ref("prep")),
			"needs a named merger for its check",
			append(slices.Clone(mergeTasks), prepTask, prodCTPlanTask("verify", "", "", []string{"prep"})), []string{"verify", "prep"}},
		{"two direct merges, deliver first", merges + i.checker("verify", "", "protected", "", i.ref("deliver")+" "+i.ref("side-delivery")),
			"needs exactly one named merger for its check",
			append(slices.Clone(mergeTasks), prodCTPlanTask("verify", "", "", []string{"deliver", "side-delivery"})), []string{"verify"}},
		{"two direct merges, side-delivery first", merges + i.checker("verify", "", "protected", "", i.ref("side-delivery")+" "+i.ref("deliver")),
			"needs exactly one named merger for its check",
			append(slices.Clone(mergeTasks), prodCTPlanTask("verify", "", "", []string{"side-delivery", "deliver"})), []string{"verify"}},
		{"an attestation of the merged work", merges + i.checker("verify", "", "protected", fmt.Sprintf(" attests=%q", i.ref("work")), i.ref("deliver")),
			"cannot attest its implementation input work",
			append(slices.Clone(mergeTasks), prodCTPlanTask("verify", "", "", []string{"deliver"}, "work")), []string{"verify"}},
		{"a merge that waits on its check", merges +
			prodCTTask("late-review", fmt.Sprintf(` role="reviewer" needs=%q attests=%q`, i.ref("verify"), i.ref("work")), "Review the change after its check.") +
			i.checker("verify", "", "protected", "", i.ref("deliver")),
			"cycle of task dependencies through merge delivery",
			append(slices.Clone(mergeTasks), prodCTPlanTask("late-review", "reviewer", "", []string{"verify"}, "work"),
				prodCTPlanTask("verify", "", "", []string{"deliver"})), []string{"verify", "late-review"}},
	} {
		version := i.upload(arm.markdown)
		status, body := i.s.r.registerPlan(i.artifact, version)
		i.refused("the relay of "+arm.name, status, body, "verify", arm.cause, held, arm.absent...)
		status, body = i.written(dispatch.ExplicitMerges, arm.tasks)
		i.refused("Dispatch's writer of "+arm.name, status, body, "verify", arm.cause, held, arm.absent...)
	}
	i.stage("both writers refused each ambiguous check task")

	// A separate document keeps the block identities of the selected plan's document.
	roleless := r.document("roleless.md", prodCTTask("work", "", "Implement the change.")+i.checker("verify", "", "protected", "", "dispatch://"+i.key+"/artifact/roleless-md#b-work"))
	status, body := r.registerPlan(roleless, 1)
	i.refused("the relay of a document with no task role", status, body, "verify", "names a check without a task role", held, "verify")
	artifact, version := i.artifact, i.version
	i.artifact, i.version = roleless, 1
	status, body = i.written("", []dispatch.WorkflowTask{prodCTPlanTask("work", "", "", nil), prodCTPlanTask("verify", "", "", []string{"work"})})
	i.artifact, i.version = artifact, version
	i.refused("Dispatch's writer of a document with no task role", status, body, "", "", held, "verify")
	if assigned, unassigned := s.starts(i.key, claim.RoleReviewer); assigned+unassigned != 0 {
		t.Fatalf("a refused check task started %d assigned and %d unassigned reviewers", assigned, unassigned)
	}

	corrected := func(text string) string {
		return merges + prep + i.checker("verify", "", "protected", "", i.ref("deliver")+" "+i.ref("prep")) +
			prodCTTask("join", fmt.Sprintf(` role="implementer" workspace="worktree" needs=%q`, i.ref("deliver")+" "+i.ref("side-delivery")), text)
	}
	i.relayed(corrected("Join both delivered changes."))
	i.upload(corrected("Join both delivered changes on the protected branch."))
	if status, body := i.written(dispatch.ExplicitMerges, append(slices.Clone(mergeTasks), prepTask,
		prodCTPlanTask("verify", "", "", []string{"deliver", "prep"}),
		prodCTPlanTask("join", "implementer", "", []string{"deliver", "side-delivery"}))); status != http.StatusOK {
		t.Fatalf("Dispatch's writer refused the corrected plan: %d %s", status, body)
	}
	fixed := i.selected(i.version)
	i.requireCheckTask(fixed, "verify", "reviewer", "protected")
	i.stage("both writers selected the corrected plan")

	work := takeAttestationTask(r, s.client, "work", claim.RoleImplementer, i.base, 0)
	work.submit(t, s.client, report.Facts{Summary: "Implemented the change.", Commit: i.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: i.number}})
	work.worker.endTurn()
	prodCTReview(r, s.client, "review", i.head, i.number)
	side := takeAttestationTask(r, s.client, "side-work", claim.RoleImplementer, i.base, 0)
	side.submit(t, s.client, report.Facts{Summary: "Implemented the side change.", Commit: sideHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: sideNumber}})
	side.worker.endTurn()
	prodCTReview(r, s.client, "side-review", sideHead, sideNumber)
	prepared := takeAttestationTask(r, s.client, "prep", claim.RoleImplementer, i.base, 0)
	built := s.checkout(prepared, i.base)
	prepared.submit(t, s.client, report.Facts{Summary: "Prepared the fixture.", Commit: built, Body: "{}"})
	prepared.worker.endTurn()
	first := s.takeMerger("deliver", i.head, i.number)
	merged := s.deliver(first, i.number, i.head, i.branch, work.start.Run)
	verify := i.launched("verify", claim.RoleReviewer, merged, work)
	requireTaskNotStarted(r, readTypedPlan(t, s.client, i.key), "join")
	second := s.takeMerger("side-delivery", sideHead, sideNumber)
	both := s.deliver(second, sideNumber, sideHead, sideBranch, side.start.Run)
	join := prodCTTake(r, s.client, "join", claim.RoleImplementer)
	if join.placement.PullRequest != 0 || !r.ancestor(merged, join.placement.Revision) || !r.ancestor(both, join.placement.Revision) {
		t.Fatalf("the join of both merges started at %+v, want a protected revision that holds %s and %s", join.placement, merged, both)
	}
	i.onceEach(verify, join, prepared)
	i.stage("the corrected plan started its check and its join")
}

func prodCTReview(r *tasksRig, client *dispatch.HTTPClient, id, head string, pull int) {
	review := takeAttestationTask(r, client, id, claim.RoleReviewer, head, pull)
	review.submit(r.t, client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: head, Body: "{}"})
	review.worker.endTurn()
}

func prodCTOpen(s *productionStory, key string) *prodCTIssue {
	r := s.r
	t := r.t
	t.Helper()
	r.on(key)
	i := &prodCTIssue{s: s, key: key, branch: claim.IssueBranch(key), base: r.repo.Head(t, "main"), began: time.Now()}
	i.head = r.repo.Commit(t, i.branch, map[string]string{"checked.txt": "the checked change\n"}, "Implement the checked change")
	i.number = s.pull(i.branch, i.head, i.base)
	verification := r.document("verification.md", prodCTVerification)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	i.stage("opened the issue with its approved checks")
	return i
}

func (i *prodCTIssue) stage(what string) {
	i.s.r.t.Logf("STAGE +%.1fs: %s", time.Since(i.began).Seconds(), what)
}

func prodCTTask(id, attributes, text string) string {
	return fmt.Sprintf(":::plan_task{#%s%s}\n%s\n:::\n\n", id, attributes, text)
}

func (i *prodCTIssue) ref(id string) string {
	return "dispatch://" + i.key + "/artifact/plan-md#b-" + id
}

func (i *prodCTIssue) reviewed() string {
	return prodCTTask("work", ` role="implementer" workspace="worktree"`, "Implement the change.") +
		prodCTTask("review", fmt.Sprintf(` role="reviewer" needs=%q attests=%q`, i.ref("work"), i.ref("work")), "Review the change independently.") +
		prodCTTask("deliver", fmt.Sprintf(` role="merger" merge_of="work" needs=%q`, i.ref("review")), "Merge the reviewed change.")
}

func (i *prodCTIssue) reviewedTasks(checks ...dispatch.WorkflowTask) []dispatch.WorkflowTask {
	return append([]dispatch.WorkflowTask{
		prodCTPlanTask("work", "implementer", "", nil),
		prodCTPlanTask("review", "reviewer", "", []string{"work"}, "work"),
		prodCTPlanTask("deliver", "merger", "work", []string{"review"}),
	}, checks...)
}

func (i *prodCTIssue) checker(id, role, check, extra, needs string) string {
	attributes := ""
	if role != "" {
		attributes = fmt.Sprintf(" role=%q", role)
	}
	attributes += fmt.Sprintf(" needs=%q check=%q", needs, "dispatch://"+i.key+"/artifact/verification-md#b-"+check) + extra
	return prodCTTask(id, attributes, "Run the approved check on the delivered change.")
}

func (i *prodCTIssue) upload(markdown string) int {
	r := i.s.r
	r.t.Helper()
	r.on(i.key)
	if i.artifact == "" {
		i.artifact, i.version = r.document("plan.md", markdown), 1
		return i.version
	}
	kept := r.upload("plan.md", markdown, r.live(i.artifact).Token)
	if kept.id != i.artifact || kept.version != i.version+1 {
		r.t.Fatalf("the plan of %s uploaded as %+v, want version %d of %s", i.key, kept, i.version+1, i.artifact)
	}
	i.version = kept.version
	return i.version
}

func (i *prodCTIssue) relay(markdown string) (int, string) {
	i.s.r.t.Helper()
	version := i.upload(markdown)
	return i.s.r.registerPlan(i.artifact, version)
}

func (i *prodCTIssue) relayed(markdown string) dispatch.WorkflowPlan {
	t := i.s.r.t
	t.Helper()
	if status, body := i.relay(markdown); status != http.StatusOK {
		t.Fatalf("select plan version %d through the daemon's relay = %d %s, want 200", i.version, status, body)
	}
	return i.selected(i.version)
}

func (i *prodCTIssue) selected(version int) dispatch.WorkflowPlan {
	t := i.s.r.t
	t.Helper()
	view := readTypedPlan(t, i.s.client, i.key)
	if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != i.artifact || view.Plan.Version == nil ||
		*view.Plan.Version != version || view.Plan.MergeMode != dispatch.ExplicitMerges {
		t.Fatalf("the selected plan of %s is %+v, want version %d of %s with explicit merges", i.key, view.Plan, version, i.artifact)
	}
	return *view.Plan
}

func (i *prodCTIssue) written(mode string, tasks []dispatch.WorkflowTask) (int, string) {
	t := i.s.r.t
	t.Helper()
	view := readTypedPlan(t, i.s.client, i.key)
	write := dispatch.TaskPlanWrite{Generation: 1, Source: "owner", Group: "owner", MergeMode: mode, Tasks: tasks,
		PlanDocument: &dispatch.PlanDocument{ArtifactID: i.artifact, Version: i.version}}
	id := uuid.NewString()
	if held := view.Plan; held != nil {
		id, write.Group, write.Generation = held.ID, held.Group, uint64(held.Generation)
	}
	if held := view.PlanTask; held != nil {
		for _, owner := range view.Attempts {
			if owner.ID == held.Attempt && owner.Current && (owner.TeamIssue == "" || owner.TeamIssue == i.key) {
				write.PlanAttempt, write.ArchitectSession = owner.ID, i.s.r.workerOf(i.key, claim.RoleArchitect).session
			}
		}
	}
	selected, err := i.s.client.PutTaskPlan(t.Context(), i.key, id, write)
	var refused *dispatch.Error
	switch {
	case err == nil && selected.Version != nil && *selected.Version == i.version:
		return http.StatusOK, ""
	case err == nil:
		return http.StatusConflict, fmt.Sprintf("Dispatch selected %+v", selected)
	case errors.As(err, &refused):
		return refused.Status, refused.Code + " " + refused.Message
	}
	t.Fatalf("Dispatch's plan writer failed on version %d of %s: %v", i.version, i.key, err)
	return 0, ""
}

func (i *prodCTIssue) as(session, method, path string, body any) (int, []byte) {
	t := i.s.r.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, i.s.r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return dispatchAnswerWithClient(t, client, i.s.r.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
}

func prodCTPlanTask(id, role, mergeOf string, needs []string, attests ...string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Role: role, MergeOf: mergeOf, Needs: needs, Attests: attests}
}

func (i *prodCTIssue) requireCheckTask(selected dispatch.WorkflowPlan, id, role, check string) {
	t := i.s.r.t
	t.Helper()
	for _, task := range selected.Tasks {
		if task.ID != id {
			continue
		}
		if task.Role != role || task.Check == nil || task.Check.Block != check || task.Check.Merger != "deliver" ||
			task.Check.Reference != "dispatch://"+i.key+"/artifact/verification-md#b-"+check || task.Check.ApprovedVersion != 1 ||
			len(task.Attests) != 0 || task.PullRequest != 0 || task.MergeOf != "" {
			t.Fatalf("the selected plan names task %s with role %q and check %+v, want role %s on check %s after deliver", id, task.Role, task.Check, role, check)
		}
		return
	}
	t.Fatalf("the selected plan has no task %s: %+v", id, selected.Tasks)
}

func (i *prodCTIssue) refused(what string, status int, body, task, cause string, held dispatch.WorkflowPlan, absent ...string) {
	t := i.s.r.t
	t.Helper()
	if status == http.StatusOK || status/100 == 5 || !strings.Contains(body, task) || !strings.Contains(body, cause) {
		t.Fatalf("%s answered %d %s, want a refusal of task %s that says %q", what, status, body, task, cause)
	}
	view := readTypedPlan(t, i.s.client, i.key)
	if view.Plan == nil || view.Plan.ID != held.ID || *view.Plan.Version != *held.Version || len(view.Plan.Tasks) != len(held.Tasks) {
		t.Fatalf("%s moved the selected plan from version %d to %+v", what, *held.Version, view.Plan)
	}
	for _, id := range absent {
		if slices.ContainsFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == id }) || len(taskAttempts(view, id)) != 0 {
			t.Fatalf("%s left task %s in the workflow: %+v", what, id, view.Tasks)
		}
	}
	t.Logf("%s: %d %s", what, status, body)
}

func (i *prodCTIssue) throughReview(checks ...string) attestationTask {
	r, client := i.s.r, i.s.client
	t := r.t
	t.Helper()
	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, i.base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: i.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: i.number}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, i.head, i.number)
	held := readTypedPlan(t, client, i.key)
	for _, id := range append([]string{"deliver"}, checks...) {
		requireTaskNotStarted(r, held, id)
	}
	i.earlyTake(checks[0])
	i.stage("the merge and its checks wait for the withheld review")
	reviewed := review.submit(t, client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: i.head, Body: "{}"})
	review.worker.endTurn()
	requireAttestationInputs(t, readTypedPlan(t, client, i.key), reviewed.Run, []dispatch.WorkflowInput{{Attempt: work.start.Run, Attests: true}})
	return work
}

func (i *prodCTIssue) earlyTake(id string) {
	r := i.s.r
	t := r.t
	t.Helper()
	view := readTypedPlan(t, i.s.client, i.key)
	slot := typedPlanSlot(t, view, id)
	team := ""
	for _, attempt := range view.Attempts {
		if attempt.TeamRun != "" {
			team = attempt.TeamRun
		}
	}
	grant, err := i.s.client.TakeTask(t.Context(), i.key, slot.Key, dispatch.TaskTake{TeamRun: team, RequestID: uuid.NewString(),
		ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs})
	var refused *dispatch.Error
	if !errors.As(err, &refused) || refused.Status/100 != 4 {
		t.Fatalf("Dispatch answered the take of %s before its named merge with %+v (%v), want a refusal", id, grant, err)
	}
	t.Logf("the take of %s before its named merge: %d %s %s", id, refused.Status, refused.Code, refused.Message)
	requireTaskNotStarted(r, readTypedPlan(t, i.s.client, i.key), id)
}

func (i *prodCTIssue) deliverReviewed(work attestationTask, checks ...string) string {
	s := i.s
	t := s.r.t
	t.Helper()
	merger := s.takeMerger("deliver", i.head, i.number)
	running := readTypedPlan(t, s.client, i.key)
	for _, id := range checks {
		requireTaskNotStarted(s.r, running, id)
	}
	merged := s.deliver(merger, i.number, i.head, i.branch, work.start.Run)
	i.stage("delivered the reviewed change")
	return merged
}

func prodCTTake(r *tasksRig, client *dispatch.HTTPClient, id string, role claim.Role) attestationTask {
	t := r.t
	t.Helper()
	var task attestationTask
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the native "+id+" prompt", func() bool {
		r.attach()
		for _, c := range r.claims {
			if c.issue != r.key || c.role != role {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				var identity reportTaskIdentity
				if err := json.NewDecoder(strings.NewReader(body)).Decode(&identity); err != nil || identity.Run == "" || identity.Launch == 0 {
					t.Fatalf("the %s prompt lacks its launch identity: %+v (%v)", id, p, err)
				}
				view := readTypedPlan(t, client, r.key)
				attempt := attestationAttempt(t, view, identity.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				for _, launch := range attempt.Launches {
					if launch.Number == identity.Launch && launch.Placement != nil && !launch.Retired && launch.Session == c.session {
						task.placement = *launch.Placement
					}
				}
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, typedPlanSlot(t, view, id).Key, identity.Run)
				if task.placement.Repository == "" || err != nil || !found || saved.Launch != identity.Launch || saved.Claim != c.token {
					t.Fatalf("the %s prompt lacks its confirmed launch or saved process: %+v, %+v (%v)", id, attempt, saved, err)
				}
				task.worker, task.start, task.saved, task.message = c, identity, saved, p.Message
				if before, begun := c.begunAt(p); begun {
					c.awaitTurn(p, before)
				} else {
					c.startTurn(p)
				}
				return true
			default:
			}
		}
		return false
	})
	return task
}

func (i *prodCTIssue) launched(id string, role claim.Role, merged string, work attestationTask) attestationTask {
	r, client := i.s.r, i.s.client
	t := r.t
	t.Helper()
	task := takeAttestationTask(r, client, id, role, merged, 0)
	head, only, starts := "", false, 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == task.worker.token {
			head, only, starts = call.Spec.ReviewHead, call.Spec.ReviewCheckoutOnly, starts+1
		}
	}
	if starts != 1 || head != merged || !only || !strings.Contains(task.message, "at revision "+merged) {
		t.Fatalf("task %s started %d times with checkout %q (checkout only %t), want one start in a checkout of the protected revision %s: %q",
			id, starts, head, only, merged, task.message)
	}
	view := readTypedPlan(t, client, i.key)
	attempt := attestationAttempt(t, view, task.start.Run)
	delivery := report.CheckDelivery(attempt.Definition.DependencyInputs)
	if delivery == nil || delivery.Revision != merged || !strings.EqualFold(delivery.Repository, liveRepo) || delivery.PullRequest != i.number ||
		delivery.Attempt != work.start.Run || attempt.Definition.Check == nil || len(attempt.Launches) != 1 || len(taskAttempts(view, id)) != 1 {
		t.Fatalf("task %s started without its one launch on the delivery of %s at %s: %+v", id, work.start.Run, merged, attempt)
	}
	if slices.ContainsFunc(attempt.Inputs, func(input dispatch.WorkflowInput) bool { return input.Attests }) {
		t.Fatalf("task %s attests an input of the delivery it checks: %+v", id, attempt.Inputs)
	}
	t.Logf("task %s launched once as %s in a checkout of %s on the delivery of %s", id, role, merged, work.start.Run)
	return task
}

func (i *prodCTIssue) report(task attestationTask, merged, verdict string) report.Receipt {
	client := i.s.client
	t := i.s.r.t
	t.Helper()
	id := task.start.Run
	facts := report.Facts{Summary: "Ran the approved check on the protected delivery.", Verdict: verdict, Body: "{}"}
	receipt, err := task.send(t, client, facts)
	if err != nil || receipt.Commit != merged || receipt.PullRequest != nil || !receipt.ForLaunch(i.key, id, task.start.Launch, task.saved.Session) {
		t.Fatalf("the report of %s with no commit = %+v (%v), want its acceptance at the protected revision %s with no pull request",
			attestationAttempt(t, readTypedPlan(t, client, i.key), id).Definition.ID, receipt, err, merged)
	}
	kept, err := client.RunReportReceipt(t.Context(), i.key, id, receipt.ID)
	if err != nil || kept.ID != receipt.ID || kept.Commit != merged || kept.PullRequest != nil {
		t.Fatalf("read back the receipt %s = %+v (%v), want the protected revision %s", receipt.ID, kept, err, merged)
	}
	task.worker.endTurn()
	i.settled()
	return receipt
}

func (i *prodCTIssue) pending(task attestationTask, receipt report.Receipt, decision, when string) dispatch.WorkflowAttempt {
	t := i.s.r.t
	t.Helper()
	i.settled()
	view := readTypedPlan(t, i.s.client, i.key)
	attempt := attestationAttempt(t, view, task.start.Run)
	id := attempt.Definition.ID
	slot := typedPlanSlot(t, view, id)
	if attempt.Decision != decision || attempt.PassStands != (decision == string(report.TaskPass)) {
		t.Fatalf("task %s is %q %s, want %s: %+v", id, attempt.Decision, when, decision, attempt)
	}
	if !attempt.Current || slot.Attempt != attempt.ID || attempt.Report == nil || attempt.Report.ID != receipt.ID ||
		attempt.Report.Commit != receipt.Commit || attempt.Report.PullRequest != nil || attempt.Delivered || len(taskAttempts(view, id)) != 1 {
		t.Fatalf("task %s lost its original receipt %s %s: %+v, slot %+v", id, receipt.ID, when, attempt, slot)
	}
	return attempt
}

func (i *prodCTIssue) requireOriginal(task attestationTask, receipt report.Receipt, original dispatch.WorkflowAttempt, decision, when string) {
	t := i.s.r.t
	t.Helper()
	attempt := i.pending(task, receipt, decision, when)
	was, now := report.CheckDelivery(original.Definition.DependencyInputs), report.CheckDelivery(attempt.Definition.DependencyInputs)
	if attempt.Definition.Check == nil || *attempt.Definition.Check != *original.Definition.Check || attempt.PlanVersion != original.PlanVersion ||
		attempt.TaskKey != original.TaskKey || now == nil || *now != *was || attempt.Definition.Role != original.Definition.Role {
		t.Fatalf("the pending attempt of %s lost its original check %+v on %+v %s: %+v", original.Definition.ID, original.Definition.Check, was, when, attempt)
	}
	t.Logf("attempt %s of %s keeps check %s (approved version %d, block version %d) on %s at %s, receipt %s, plan version %d %s",
		attempt.ID, attempt.Definition.ID, attempt.Definition.Check.Block, attempt.Definition.Check.ApprovedVersion,
		attempt.Definition.Check.BlockVersion, now.Repository, now.Revision, receipt.ID, attempt.PlanVersion, when)
}

func (i *prodCTIssue) settled() {
	t := i.s.r.t
	t.Helper()
	var mark int64
	if err := i.s.provider.QueryRow(t.Context(), `select coalesce(max(id), 0) from check_states_owed where issue_key = $1`, i.key).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to settle the check states of "+i.key, func() bool {
		var owed int
		if err := i.s.provider.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = $1 and id <= $2`,
			i.key, mark).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed == 0
	})
}

func (i *prodCTIssue) result(session, check, commit, verdict string) (string, int64) {
	t := i.s.r.t
	t.Helper()
	status, answer := i.as(session, http.MethodPost, "/api/v2/issues/"+i.key+"/results", map[string]any{
		"check": check, "verdict": verdict, "commit": commit,
		"observed":         "The approved procedure ran on the named build.",
		"negative_control": "Revert the delivered change and the check fails.",
	})
	var recorded struct {
		Result struct {
			ID      string `json:"id"`
			Session string `json:"session"`
		} `json:"result"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
		t.Fatalf("the %s result of %s at %s by %s answered %d %s, want 201", verdict, check, commit, session, status, answer)
	}
	var seq int64
	if err := i.s.provider.QueryRow(t.Context(), `select seq from events where issue_key = $1 and type = 'result.recorded'
		and payload->>'result_id' = $2`, i.key, recorded.Result.ID).Scan(&seq); err != nil {
		t.Fatalf("read the event of result %s: %v", recorded.Result.ID, err)
	}
	i.settled()
	return recorded.Result.ID, seq
}

func (i *prodCTIssue) settles(task attestationTask, receipt report.Receipt, after int64) {
	t := i.s.r.t
	t.Helper()
	var attempt dispatch.WorkflowAttempt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the settlement of "+task.start.Run, func() bool {
		attempt = attestationAttempt(t, readTypedPlan(t, i.s.client, i.key), task.start.Run)
		return attempt.Decision != string(report.TaskWaiting) && attempt.Decision != ""
	})
	i.pending(task, receipt, string(report.TaskPass), "after its agent's pass on the protected revision")
	if count := i.settlements(attempt.Definition.ID, after); count != 1 {
		t.Fatalf("task %s settled %d times after result event %d, want once", attempt.Definition.ID, count, after)
	}
}

func (i *prodCTIssue) settlements(task string, after int64) int {
	t := i.s.r.t
	t.Helper()
	var count int
	if err := i.s.provider.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'workflow.task.changed'
		and payload->>'task' = $2 and actor->>'kind' = 'system' and actor->>'id' = 'dispatch-check-states' and seq > $3`,
		i.key, task, after).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (i *prodCTIssue) closedAfter(task string, after int64) {
	t := i.s.r.t
	t.Helper()
	var settled, closed int64
	if err := i.s.provider.QueryRow(t.Context(), `select
		coalesce((select min(seq) from events where issue_key = $1 and type = 'workflow.task.changed' and payload->>'task' = $2
			and actor->>'id' = 'dispatch-check-states' and seq > $3), 0),
		coalesce((select min(seq) from events where issue_key = $1 and type = 'issue.closed'), 0)`, i.key, task, after).Scan(&settled, &closed); err != nil {
		t.Fatal(err)
	}
	if count := i.settlements(task, after); count != 1 || settled == 0 || closed <= settled {
		t.Fatalf("task %s settled %d times (first at event %d) around the close at event %d, want once before the close", task, count, settled, closed)
	}
}

func (i *prodCTIssue) onceEach(tasks ...attestationTask) {
	r := i.s.r
	t := r.t
	t.Helper()
	view := readTypedPlan(t, i.s.client, i.key)
	for _, task := range tasks {
		attempt := attestationAttempt(t, view, task.start.Run)
		starts := 0
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == task.worker.token {
				starts++
			}
		}
		if len(taskAttempts(view, attempt.Definition.ID)) != 1 || len(attempt.Launches) != 1 || starts != 1 {
			t.Fatalf("task %s has %d attempts, %d launches and %d process starts, want one of each: %+v",
				attempt.Definition.ID, len(taskAttempts(view, attempt.Definition.ID)), len(attempt.Launches), starts, attempt)
		}
	}
}
