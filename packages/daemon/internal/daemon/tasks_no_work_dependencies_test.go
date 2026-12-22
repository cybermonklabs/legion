package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestNoWorkFlowsThroughNeedsWithoutAJoinOrMerge(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{
		order: []string{"check", "accept"},
		needs: map[string][]string{"accept": {"check"}},
		steps: map[string]string{"check": "tester", "accept": "acceptance:owner"},
	})
	r.openGate(phase.Testing)
	r.assertNoWorkTaskHasNoBranch("check")
	if state := r.taskStates()["accept"]; state != record.TaskWaiting {
		t.Fatalf("accept is %s before check reports, want waiting", state)
	}
	worker, _ := r.nextStep("the test of the starting state")
	head := r.repo.Head(t, "main")
	if status, body := r.complete(worker, api.HandoffCompleteRequest{
		Summary: "The starting state meets the criteria", Verdict: "pass", Commit: head, Report: r.report(worker.session, "test"),
	}); status != http.StatusOK {
		t.Fatalf("check completion = %d %s, want 200", status, body)
	}
	worker.endTurn()
	r.waitPhase(phase.Accepting)
	r.assertNoWorkTaskHasNoBranch("accept")
	r.signOffMergeTask("accept", 1, 1)
	r.waitPhase(phase.Done)
	if starts := r.stepStarts(); slices.ContainsFunc(starts, func(start string) bool {
		return strings.Contains(start, " retro ") || strings.Contains(start, " merge ")
	}) {
		t.Errorf("step starts = %v, want no retro or merge", starts)
	}
	var pulls int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from pull_requests where issue = $1`, r.key).Scan(&pulls); err != nil {
		t.Fatal(err)
	}
	if pulls != 0 || len(r.launchesOfRole(claim.RoleMerger)) != 0 {
		t.Errorf("pulled %d requests and started %v mergers, want neither", pulls, r.launchesOfRole(claim.RoleMerger))
	}
	issue := recordOf(t, r.st.Pool(), r.records, r.key)
	if issue.Merge.Merged() || issue.ClosedOnChecksAt == nil {
		t.Fatalf("closed with merge %+v and checks at %v, want no merge and a close on checks", issue.Merge, issue.ClosedOnChecksAt)
	}
}

func TestAcceptanceOnlyIssueVerifiesWithAnUnassignedPullRequest(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("acceptance:owner")
	r.openGate(phase.Accepting)
	r.assertNoWorkTaskHasNoBranch("a")
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		pr := stepRecordsPullRequest(r.key, r.number)
		pr.Branch = claim.TaskBranch(r.key, "outside-plan")
		return r.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		t.Fatal(err)
	}
	if into := r.signOff(r.key); into != phase.Verifying && into != phase.Done {
		t.Fatalf("sign-off moved into %s, want verifying or done despite the unassigned pull request", into)
	}
	r.waitPhase(phase.Done)
	if issue := recordOf(t, r.st.Pool(), r.records, r.key); issue.Merge.Merged() || issue.ClosedOnChecksAt == nil {
		t.Fatalf("closed with merge %+v and checks at %v, want no merge and a close on checks", issue.Merge, issue.ClosedOnChecksAt)
	}
}
