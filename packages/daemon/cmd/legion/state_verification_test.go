package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestCurrentStateReadsVerificationFromDispatch(t *testing.T) {
	const issue = "DEMO-9"
	state := api.State{Issues: map[string]api.Issue{
		issue:    {Key: issue, RunEpoch: new(int64(2)), Phase: phase.Verifying},
		"DEMO-8": {Key: "DEMO-8", RunEpoch: new(int64(4)), Phase: phase.Implementing},
	}}
	var reads []string
	got := stateDispatchVerification(state, func(key string) (dispatch.IssueResults, error) {
		reads = append(reads, key)
		return dispatch.IssueResults{Issue: issue, Checks: []dispatch.CheckBlock{{BlockID: "build", When: dispatch.CheckAfterMerge,
			PassStands: dispatch.PassStands{Answer: "no", Reason: "fail"}}}}, nil
	})
	if !slices.Equal(reads, []string{issue}) || !slices.Equal(got, []string{"Dispatch verification DEMO-9: build: no (fail)"}) {
		t.Fatalf("reads %v and output %q", reads, got)
	}
	missing := stateDispatchVerification(state, func(string) (dispatch.IssueResults, error) { return dispatch.IssueResults{}, errors.New("unavailable") })
	empty := stateDispatchVerification(state, func(string) (dispatch.IssueResults, error) {
		return dispatch.IssueResults{Issue: issue, Checks: []dispatch.CheckBlock{}}, nil
	})
	if !slices.Equal(missing, []string{"Dispatch verification DEMO-9: unread (unavailable)"}) ||
		!slices.Equal(empty, []string{"Dispatch verification DEMO-9: no recorded checks"}) {
		t.Fatalf("unread %q and empty %q must be distinguishable", missing, empty)
	}
}
