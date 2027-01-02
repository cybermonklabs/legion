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

// SeenResults are the results that the request's viewer sees, in their order: those of the issues that it sees, less each
// carry of a pass of a project that it does not see.
func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	seen := resultSeen(ctx)
	return slices.DeleteFunc(slices.Clone(results), func(result displaymodel.CheckResult) bool {
		return !seen(result.IssueKey, result.CarriedProjects)
	})
}

func resultSeen(ctx context.Context) func(issue string, carried []string) bool {
	issueSeen, projectSeen := IssueKeySeen(ctx), ProjectSeen(ctx)
	return func(issue string, carried []string) bool {
		return issueSeen(issue) && !slices.ContainsFunc(carried, func(project string) bool { return !projectSeen(project) })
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

// SeesResult is whether the request's viewer sees the result with this id, as SeenResults judges it.
func SeesResult(ctx context.Context, q Queryer, id string) (bool, error) {
	if !ViewerHidesRows(ctx) {
		return true, nil
	}
	defer AuthTimeOf(ctx).Span()()
	var issue string
	var carried []string
	if err := q.QueryRow(ctx, `select issue_key, `+CarriedProjectsColumn+` from check_results where id = $1`, id).Scan(&issue, &carried); err != nil {
		return false, err
	}
	return resultSeen(ctx)(issue, carried), nil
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
