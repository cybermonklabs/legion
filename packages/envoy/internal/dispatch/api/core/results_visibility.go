package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SeenResults are the results of the issues that the request's viewer sees, in their order.
func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	seen := IssueKeySeen(ctx)
	return slices.DeleteFunc(slices.Clone(results), func(result displaymodel.CheckResult) bool { return !seen(result.IssueKey) })
}

func withholdUnseenResults(ctx context.Context, check *displaymodel.CheckBlock, compared comparison) {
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
	whole, among := &check.PassStands, passStandsOf(*check, compared)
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
	if result.Supersession == nil {
		return nil
	}
	seen, err := SeesResult(ctx, q, result.Supersession.Supersedes)
	if err == nil && !seen {
		result.Supersession = nil
	}
	return err
}

// SeesResult is whether the request's viewer sees the issue that the result with this id is recorded on.
func SeesResult(ctx context.Context, q Queryer, id string) (bool, error) {
	if !ViewerHidesRows(ctx) {
		return true, nil
	}
	defer AuthTimeOf(ctx).Span()()
	var issue string
	if err := q.QueryRow(ctx, `select issue_key from check_results where id = $1`, id).Scan(&issue); err != nil {
		return false, err
	}
	return IssueKeySeen(ctx)(issue), nil
}

// ProjectKeptResult is a kept answer that is a check result, less what it says of an earlier result whose issue the
// request's viewer does not see.
func ProjectKeptResult(ctx context.Context, q Queryer, body []byte) ([]byte, error) {
	var result displaymodel.CheckResult
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode a kept result: %w", err)
	}
	if result.Supersession == nil {
		return body, nil
	}
	if err := WithholdUnseenSupersession(ctx, q, &result); err != nil || result.Supersession != nil {
		return body, err
	}
	return contracts.WithoutMembers(body, "supersession")
}

func wholeSubject(stands displaymodel.CheckPassStands) model.PassStandsSubject {
	return model.PassStandsSubject{Answer: stands.Answer, Reason: stands.Reason, Roles: stands.Roles, NoRole: stands.NoRole, Results: stands.Results}
}

func evidenceAmong(every, seen model.PassStandsSubject, withheld map[string]bool) model.PassStandsSubject {
	if every.Answer == seen.Answer && every.Reason == seen.Reason {
		every.Roles, every.NoRole, every.Results = seen.Roles, seen.NoRole, seen.Results
		return every
	}
	every.Roles, every.NoRole = nil, false
	every.Results = slices.DeleteFunc(slices.Clone(every.Results), func(id string) bool { return withheld[id] })
	return every
}
