//go:build product_gap

package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheMergerOfADeliveredTaskReportsADefectAfterItsMerge runs the daemon with the fake runtime, a
// GitHub stand-in and a scratch Dispatch. The generated merger of task a merges a's pull request
// through a GitHub webhook and then, in the same launch, reports an incidental defect of a's merged
// work with a failed verdict through its bound report route (R23: a merger reports incidental defects
// for new tasks). Dispatch must take the report, record the defect against a's delivered attempt at
// the first read after it, keep a delivered with no new attempt, and queue exactly one message that
// names the report's receipt to the issue's architect.
func TestTheMergerOfADeliveredTaskReportsADefectAfterItsMerge(t *testing.T) {
	t.Parallel()
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "merger-defect", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
	})
	architect := r.worker(claim.RoleArchitect)
	issue := r.key
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(issue) + ".a"
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "a\n"}, "Implement a")
	provider, number := attestationPull(r, branch, head, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="true" workspace="worktree"}
Implement a.
:::

:::plan_task{#a-review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review a.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-a", pullURL))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented a.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "a-review", claim.RoleReviewer, head, number)
	review.submit(t, client, report.Facts{Summary: "Reviewed a.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	merger := takeAttestationTask(r, client, "generated/merger/1/"+work.saved.Task, claim.RoleMerger, head, number)

	mergeCommit := mergeByWebhook(r, listener, branch, head, number)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver a at its protected merge", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, issue), work.start.Run).Delivered
	})
	t.Logf("a's attempt %s is delivered at merge %s of pull #%d; merger attempt %s launch %d is still running",
		work.start.Run, mergeCommit, number, merger.start.Run, merger.start.Launch)

	defect := report.Facts{
		Summary: "Incidental defect in a's merged work, head " + head + ": an empty input loses its error.",
		Verdict: "fail", Commit: head, FailedTasks: []string{"a"},
	}
	receipt, err := merger.send(t, client, defect)
	if err != nil {
		t.Fatalf("Dispatch refused the defect report that a's merger sent after the merge of a: %v", err)
	}
	if !receipt.ForLaunch(issue, merger.start.Run, merger.start.Launch, merger.saved.Session) {
		t.Fatalf("the defect report's receipt %+v does not name merger attempt %s launch %d of session %s",
			receipt, merger.start.Run, merger.start.Launch, merger.saved.Session)
	}
	view := readTypedPlan(t, client, issue)
	want := dispatch.WorkflowDefect{Attempt: work.start.Run, Receipt: receipt.ID}
	if !slices.Contains(view.Defects, want) {
		t.Fatalf("the merger's defect is not on the issue at the first read after it came: defects %+v, want %+v", view.Defects, want)
	}
	delivered := attestationAttempt(t, view, work.start.Run)
	attempts := 0
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == "a" {
			attempts++
		}
	}
	if !delivered.Delivered || typedPlanSlot(t, view, "a").Attempt != work.start.Run || attempts != 1 {
		t.Fatalf("the merger's defect reopened a's merged work: attempt %+v, slot %+v, %d attempts of a",
			delivered, typedPlanSlot(t, view, "a"), attempts)
	}
	var notices []string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to queue the defect's message to the architect", func() bool {
		notices = architectNoticesNaming(r, issue, architect.session, receipt.ID)
		return len(notices) > 0
	})
	if len(notices) != 1 {
		t.Fatalf("Dispatch queued %d messages to the architect %s for defect %s, want one: %q", len(notices), architect.session, receipt.ID, notices)
	}
}
