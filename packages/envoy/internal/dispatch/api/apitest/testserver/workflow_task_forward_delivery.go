//go:build testhooks

package testserver

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// joinedCarryEvidence is the gate's evidence for the joined task's carry of receipt, read from
// the issue's current workflow snapshot.
func JoinedCarryEvidence(t *testing.T, gate *apiMoveDelivery.GateReader, issue, receipt string) apiMoveDelivery.TaskGateResultForTest {
	t.Helper()
	snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	w := snapshot.TaskWorkflow
	return *apiMoveDelivery.NewTaskGateResultForTest(apiMoveDelivery.TaskGateResultFieldsForTest{Snapshot: w, SourceTask: "join", Carried: []string{receipt},
		Basis: w.EvidenceBasis(mergewindowtest.Repo, apitest.SettlementPull, []string{receipt})})
}

func WriteTaskCarryHead(t *testing.T, f TaskSettlementFixture, repo, head, merge string) {
	t.Helper()
	now := time.Now()
	pull := delivery.PullRequestHead{
		Repo: repo, Number: apitest.SettlementPull, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key, BaseRef: "main",
		IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "open", EventAt: &now,
		CheckedAt: &now, VerifiedHeadRepository: repo,
	}
	if merge != "" {
		pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &now
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, apitest.WithTestPullIDs(pull)); err != nil {
		t.Fatal(err)
	}
}
