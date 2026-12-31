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

func WholeSubject(stands displaymodel.CheckPassStands) model.PassStandsSubject {
	return model.PassStandsSubject{Answer: stands.Answer, Reason: stands.Reason, Roles: stands.Roles, NoRole: stands.NoRole, Results: stands.Results}
}

func EvidenceAmong(every, seen model.PassStandsSubject, withheld map[string]bool) model.PassStandsSubject {
	if every.Answer == seen.Answer && every.Reason == seen.Reason {
		every.Roles, every.NoRole, every.Results = seen.Roles, seen.NoRole, seen.Results
		return every
	}
	every.Roles, every.NoRole = nil, false
	every.Results = slices.DeleteFunc(slices.Clone(every.Results), func(id string) bool { return withheld[id] })
	return every
}
