//go:build testhooks

package apitest

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func RequireNativeMergeKept(t *testing.T, stage string, w workflowstore.TaskWorkflow, producer, producerReceipt string) {
	t.Helper()
	kept := TaskAttemptIn(t, w, producer)
	joins := 0
	for _, attempt := range w.Attempts {
		if attempt.Task == "join" {
			joins++
		}
	}
	pull := slices.IndexFunc(w.PullRequests, func(p workflowstore.TaskPull) bool {
		return strings.EqualFold(p.Repository, SettlementRepo) && p.Number == SettlementPull
	})
	if !kept.Delivered || kept.Report == nil || kept.Report.ID != producerReceipt ||
		TaskSlotIn(t, w, "join").Attempt != producer || joins != 1 ||
		pull < 0 || w.PullRequests[pull].State != "merged" || w.PullRequests[pull].Merge != MergeCommit {
		t.Fatalf("%s reopened or replaced the merged work %s: %+v", stage, producer, w)
	}
	if slices.ContainsFunc(w.FailureRounds, func(round workflowstore.TaskFailureRound) bool {
		return slices.Contains(round.Failed, producer) || slices.Contains(round.Inputs, producer)
	}) {
		t.Fatalf("%s opened a failure round on the merged work %s: %+v", stage, producer, w.FailureRounds)
	}
}
