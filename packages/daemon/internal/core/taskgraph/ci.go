package taskgraph

import "slices"

type CINotice struct {
	Repository string
	Number     int
	Head       string
	Check      string
}

func issueCINotices(issue Issue) []Action {
	if !issue.Runnable || !issue.Selected || issue.Stopped || issue.Closed || issue.MergeOrRetroHolds || len(issue.CINotices) == 0 {
		return nil
	}
	role := "architect"
	for _, candidate := range []string{"implementer", "tester", "reviewer"} {
		if slices.ContainsFunc(issue.Slots, func(slot Slot) bool {
			return !slot.Cancelled && !slot.Releasing && slot.Role == candidate
		}) {
			role = candidate
			break
		}
	}
	var actions []Action
	for _, notice := range issue.CINotices {
		actions = append(actions, Action{Kind: NotifyCI, Notice: &notice, Role: role})
	}
	return actions
}
