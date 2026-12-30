package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ResultIDsOf(results []displaymodel.CheckResult) []string {
	ids := make([]string, len(results))
	for index := range results {
		ids[index] = results[index].ID
	}
	return ids
}

func resultsToJudge(ctx context.Context, q store.Queryer, artifactID string) (recorded map[string][]displaymodel.CheckResult, retracted map[string]model.CheckResultRetracted, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		var err error
		if recorded, err = LoadCheckResults(ctx, q, artifactID); err != nil {
			return err
		}
		retracted, err = LoadCheckResultRetractions(ctx, q, artifactID)
		return err
	})
	return recorded, retracted, err
}

// CheckResultsSeen is those of ids that q's caller sees. A result that Dispatch derives from a CI run has no row, and
// everybody who sees its check sees it.
func CheckResultsSeen(ctx context.Context, q store.Queryer, ids []string) (map[string]struct{}, error) {
	seen := make(map[string]struct{}, len(ids))
	stored := make([]string, 0, len(ids))
	for _, id := range ids {
		if strings.HasPrefix(id, CiResultIDPrefix) {
			seen[id] = struct{}{}
		} else {
			stored = append(stored, id)
		}
	}
	if len(stored) == 0 {
		return seen, nil
	}
	rows, err := q.Query(ctx, `select id::text from check_results where id = any($1::uuid[])`, stored)
	if err != nil {
		return nil, fmt.Errorf("read which check results the caller sees: %w", err)
	}
	var id string
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
		seen[id] = struct{}{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which check results the caller sees: %w", err)
	}
	return seen, nil
}

// HideUnseenResults takes out of checks, which reader judged by every result, each result that ctx's caller does not
// see and each supersession that names one. The verdicts stay. It returns, by block, the verdict that the results left
// would give, for each check that lost a result. A read at a cut has no reader and no verdict.
func (s *Server) HideUnseenResults(ctx context.Context, reader *ComparisonReader, checks []displaymodel.CheckBlock) (map[string]displaymodel.CheckPassStands, error) {
	if !s.Deps.Store.Pool.IsRequest() || access.SeesEveryRow(ViewerFrom(ctx)) {
		return nil, nil
	}
	var ids []string
	for i := range checks {
		ids = append(ids, ResultIDsOf(checks[i].Results)...)
	}
	seen, err := CheckResultsSeen(ctx, s.Deps.Store.Pool, ids)
	if err != nil {
		return nil, err
	}
	given := make(map[string]displaymodel.CheckPassStands)
	for i := range checks {
		check := &checks[i]
		results := make([]displaymodel.CheckResult, 0, len(check.Results))
		for _, result := range check.Results {
			if _, held := seen[result.ID]; !held {
				continue
			}
			if result.Supersession != nil {
				if _, held := seen[result.Supersession.Supersedes]; !held {
					result.Supersession = nil
				}
			}
			results = append(results, result)
		}
		whole := len(results) == len(check.Results)
		check.Results = results
		if whole || reader == nil {
			continue
		}
		given[check.BlockID] = passStandsOf(*check, reader.compared[check.BlockID])
		check.PassStands = passStandsSeen(*check, given[check.BlockID], seen)
	}
	return given, nil
}

func passStandsSeen(check displaymodel.CheckBlock, given displaymodel.CheckPassStands, seen map[string]struct{}) displaymodel.CheckPassStands {
	judged := check.PassStands
	unseen := func(id string) bool {
		_, held := seen[id]
		return !held
	}
	for i := range judged.Subjects {
		subject := &judged.Subjects[i]
		if subject.Answer == given.Subjects[i].Answer && subject.Reason == given.Subjects[i].Reason {
			*subject = given.Subjects[i]
			continue
		}
		subject.Roles, subject.NoRole = nil, false
		subject.Results = slices.DeleteFunc(subject.Results, unseen)
	}
	if judged.Answer == given.Answer && judged.Reason == given.Reason {
		given.Subjects = judged.Subjects
		return given
	}
	var passed passRoles
	standsAtCommit := false
	for _, result := range check.Results {
		if result.CommitSHA != judged.Commit {
			continue
		}
		stands := StandingCommit(result)
		standsAtCommit = standsAtCommit || stands == model.CommitAtBasis || stands == model.CommitUnknown
		if result.Verdict == "pass" && stands == model.CommitAtBasis {
			passed.add(result.Role)
		}
	}
	judged.Results = slices.DeleteFunc(judged.Results, unseen)
	judged.Roles = slices.DeleteFunc(judged.Roles, func(role string) bool { return !slices.Contains(passed.roles, role) })
	judged.NoRole = judged.NoRole && passed.noRole
	if check.When != docs.CheckWhenBeforeMerge && !standsAtCommit {
		judged.Commit = ""
	}
	return judged
}
