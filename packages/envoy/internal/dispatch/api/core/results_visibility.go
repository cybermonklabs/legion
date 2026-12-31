package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func resultSeen(ctx context.Context) func(displaymodel.CheckResult) bool {
	seen := IssueKeySeen(ctx)
	return func(result displaymodel.CheckResult) bool { return seen(result.IssueKey) }
}

// SeenResults are the results of the issues that the request's viewer sees, in their order.
func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	seen := resultSeen(ctx)
	return slices.DeleteFunc(slices.Clone(results), func(result displaymodel.CheckResult) bool { return !seen(result) })
}

func withholdUnseenResults(ctx context.Context, check *displaymodel.CheckBlock) {
	seen := resultSeen(ctx)
	withheld, roles := map[string]bool{}, map[string]bool{}
	for _, result := range check.Results {
		if !seen(result) {
			withheld[result.ID], roles[result.Role] = true, true
		}
	}
	if len(withheld) == 0 {
		return
	}
	check.Results = slices.DeleteFunc(slices.Clone(check.Results), func(result displaymodel.CheckResult) bool { return withheld[result.ID] })
	for index := range check.Results {
		if later := &check.Results[index]; later.Supersession != nil && withheld[later.Supersession.Supersedes] {
			later.Supersession = nil
		}
	}
	unseenRole := func(role, commit string) bool {
		return roles[role] && !slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
			return result.Role == role && result.Verdict == "pass" && StandingCommit(result) != "" && (commit == "" || result.CommitSHA == commit)
		})
	}
	withhold := func(ids, named *[]string, noRole *bool, commit string) {
		*ids = slices.DeleteFunc(slices.Clone(*ids), func(id string) bool { return withheld[id] })
		*named = slices.DeleteFunc(slices.Clone(*named), func(role string) bool { return unseenRole(role, commit) })
		*noRole = *noRole && !unseenRole("", commit)
	}
	stands := &check.PassStands
	withhold(&stands.Results, &stands.Roles, &stands.NoRole, stands.Commit)
	stands.Subjects = slices.Clone(stands.Subjects)
	for index := range stands.Subjects {
		subject := &stands.Subjects[index]
		withhold(&subject.Results, &subject.Roles, &subject.NoRole, subject.Basis.Commit)
	}
}
