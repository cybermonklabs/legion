package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SeenResults are the results of the issues that the request's viewer sees, in their order.
func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	seen := IssueKeySeen(ctx)
	return slices.DeleteFunc(slices.Clone(results), func(result displaymodel.CheckResult) bool { return !seen(result.IssueKey) })
}

func withholdUnseenResults(ctx context.Context, check *displaymodel.CheckBlock, judge func(displaymodel.CheckBlock) displaymodel.CheckPassStands) {
	seen := SeenResults(ctx, check.Results)
	if len(seen) == len(check.Results) {
		return
	}
	withheld := map[string]bool{}
	for _, result := range check.Results {
		withheld[result.ID] = true
	}
	for _, result := range seen {
		delete(withheld, result.ID)
	}
	for index := range seen {
		if later := seen[index].Supersession; later != nil && withheld[later.Supersedes] {
			seen[index].Supersession = nil
		}
	}
	check.Results = seen
	whole, among := &check.PassStands, judge(*check)
	top := evidenceAmong(wholeSubject(*whole), wholeSubject(among), withheld)
	if whole.Answer == among.Answer && whole.Reason == among.Reason {
		whole.Commit = among.Commit
	} else if len(top.Results) == 0 {
		whole.Commit = ""
	}
	whole.Roles, whole.NoRole, whole.Results = top.Roles, top.NoRole, top.Results
	whole.Subjects = slices.Clone(whole.Subjects)
	for index := range whole.Subjects {
		whole.Subjects[index] = evidenceAmong(whole.Subjects[index], among.Subjects[index], withheld)
	}
}

// WithholdUnseenSupersession drops what result says of an earlier result whose issue the request's viewer
// does not see.
func WithholdUnseenSupersession(ctx context.Context, q Queryer, result *displaymodel.CheckResult) error {
	if result.Supersession == nil || !ViewerHidesRows(ctx) {
		return nil
	}
	var issue string
	if err := q.QueryRow(ctx, `select issue_key from check_results where id = $1`, result.Supersession.Supersedes).Scan(&issue); err != nil {
		return err
	}
	if !IssueKeySeen(ctx)(issue) {
		result.Supersession = nil
	}
	return nil
}

func wholeSubject(stands displaymodel.CheckPassStands) model.PassStandsSubject {
	return model.PassStandsSubject{Answer: stands.Answer, Reason: stands.Reason, Roles: stands.Roles, NoRole: stands.NoRole, Results: stands.Results}
}

// evidenceAmong keeps the answer and the reason that every result gives, and names the evidence that the
// seen results give for that answer: a role stands only where the seen results alone make it stand.
func evidenceAmong(every, seen model.PassStandsSubject, withheld map[string]bool) model.PassStandsSubject {
	if every.Answer == seen.Answer && every.Reason == seen.Reason {
		every.Roles, every.NoRole, every.Results = seen.Roles, seen.NoRole, seen.Results
		return every
	}
	every.Roles, every.NoRole = nil, false
	every.Results = slices.DeleteFunc(slices.Clone(every.Results), func(id string) bool { return withheld[id] })
	return every
}
