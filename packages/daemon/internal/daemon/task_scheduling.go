package daemon

import (
	"cmp"

	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func taskSchedulingSlot(slot dispatch.WorkflowTaskSlot, definition dispatch.WorkflowTask, waiting bool) taskgraph.Slot {
	result := taskgraph.Slot{
		Key: slot.Key, Attempt: slot.Attempt, TeamRun: slot.TeamRun, Role: cmp.Or(slot.Role, definition.Role), Type: definition.Type,
		Ready: slot.Ready, LaunchReady: slot.LaunchReady && !waiting, Waiting: waiting, Cancelled: slot.Cancelled,
		Releasing: slot.ClosedAt != nil || slot.ReleaseRequired,
	}
	observed := slot.Scheduling
	if observed == nil {
		return result
	}
	facts := &taskgraph.Scheduling{
		ResultAttempt: observed.ResultAttempt, ReleasedAttempt: observed.ReleasedAttempt,
		DependenciesStand: observed.DependenciesStand && slot.Child == nil && definition.ChildIssue == "", HeldDependencyMatch: observed.HeldDependencyMatch,
		InputGraphComplete: observed.InputGraphComplete, NextChange: observed.NextChange, PriorChangeOwed: observed.PriorChangeOwed,
		FailedWhenClosed: observed.FailedWhenClosed, TestingInputsMoved: observed.TestingInputsMoved,
		TakeApprovalHeld: observed.TakeApprovalHeld, LaunchApprovalHeld: observed.LaunchApprovalHeld,
		Inputs: make([]taskgraph.InputFact, 0, len(observed.Inputs)),
	}
	for _, in := range observed.Inputs {
		facts.Inputs = append(facts.Inputs, taskgraph.InputFact{
			Attempt: in.Attempt, Attests: in.Attests, RequiresDelivery: in.RequiresDelivery, WithoutCommit: in.WithoutCommit,
			Delegated: in.Delegated, DelegatedStands: in.DelegatedStands, ReviewOwed: in.ReviewOwed, Independent: in.Independent,
		})
	}
	if duty := observed.Generated; duty != nil {
		facts.Generated = &taskgraph.GeneratedDuty{Duty: duty.Duty, Source: duty.Source, CurrentPull: duty.CurrentPull,
			MergeChecksStand: duty.MergeChecksStand, JoinedCarryOwed: duty.JoinedCarryOwed, IndependentRequired: duty.IndependentRequired}
	}
	result.Scheduling = facts
	return result
}

func setSchedulingAttempts(issue *taskgraph.Issue, snapshot dispatch.WorkflowSnapshot) {
	issue.Attempts = make(map[string]taskgraph.AttemptState, len(snapshot.Attempts))
	for _, attempt := range snapshot.Attempts {
		facts := taskgraph.AttemptState{
			TaskKey: attempt.TaskKey, Found: true, Current: attempt.Current, Reported: attempt.Report != nil,
			PassStands: attempt.PassStands, Delivered: attempt.Delivered, Decision: attempt.Decision,
			Outside: attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue, Independent: attempt.Independent,
			Inputs: make([]taskgraph.Input, 0, len(attempt.Inputs)),
		}
		if size := len(attempt.Launches); size > 0 {
			facts.LatestActive = !attempt.Launches[size-1].Retired
		}
		for _, in := range attempt.Inputs {
			facts.Inputs = append(facts.Inputs, taskgraph.Input{Attempt: in.Attempt, Attests: in.Attests})
		}
		issue.Attempts[attempt.ID] = facts
	}
}
