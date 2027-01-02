package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SeenResults are the results that the request's viewer sees, in their order. results holds every result of one check: a
// carried pass repeats the run, the surface and the negative control of an earlier pass, so a viewer who does not see
// them there does not see the carried pass either. One earlier pass that the viewer sees and that holds the same words is
// enough here. The row policy of check_results compares no words and hides a carried pass as soon as one earlier pass is
// hidden, so the lists read the texts of the results that they name under store.OwnerJudgesChecks.
func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	withheld := WithheldResults(ctx, results)
	if len(withheld) == 0 {
		return results
	}
	return slices.DeleteFunc(slices.Clone(results), func(result displaymodel.CheckResult) bool { return withheld[result.ID] })
}

// WithheldResults are the ids of the results that SeenResults leaves out.
func WithheldResults(ctx context.Context, results []displaymodel.CheckResult) map[string]bool {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	return resultsWithheldFrom(IssueKeySeen(ctx), results)
}

func resultsWithheldFrom(sees func(issue string) bool, results []displaymodel.CheckResult) map[string]bool {
	sight := resultSight{results: results, sees: sees, seen: make(map[string]bool, len(results))}
	withheld := map[string]bool{}
	for index := range results {
		if !sight.of(&results[index]) {
			withheld[results[index].ID] = true
		}
	}
	return withheld
}

type resultSight struct {
	results []displaymodel.CheckResult
	sees    func(issue string) bool
	seen    map[string]bool
}

func (sight resultSight) of(result *displaymodel.CheckResult) bool {
	seen, known := sight.seen[result.ID]
	if !known {
		sight.seen[result.ID] = false
		seen = sight.sees(result.IssueKey) && sight.ofCopiedWords(result)
		sight.seen[result.ID] = seen
	}
	return seen
}

func (sight resultSight) ofCopiedWords(result *displaymodel.CheckResult) bool {
	if result.CarriedFrom == nil {
		return true
	}
	hidden := false
	for index := range sight.results {
		source := &sight.results[index]
		if source.Verdict != "pass" || source.CommitSHA != *result.CarriedFrom || !recordedBefore(source, result) {
			continue
		}
		if !sight.of(source) {
			hidden = true
		} else if source.Run == result.Run && source.Surface == result.Surface && source.NegativeControl == result.NegativeControl {
			return true
		}
	}
	return !hidden
}

func recordedBefore(earlier, later *displaymodel.CheckResult) bool {
	if earlier.EventSeq != nil && later.EventSeq != nil {
		return *earlier.EventSeq < *later.EventSeq
	}
	return cmp.Or(earlier.CreatedAt.Compare(later.CreatedAt), strings.Compare(earlier.ID, later.ID)) < 0
}

// WithholdUnseenSupersession drops what result says of an earlier result that the request's viewer does not see
// (SeesResult).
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

// SeesResult is whether the request's viewer sees the result with this id, by the rule of SeenResults. A viewer does not see
// one that is gone. It reads under store.OwnerJudgesChecks.
func SeesResult(ctx context.Context, q store.Queryer, id string) (bool, error) {
	if !ViewerHidesRows(ctx) {
		return true, nil
	}
	return resultSeenBy(ctx, q, IssueKeySeen(ctx), id)
}

// ReadSightRow is whether the row that path names is there, and whether viewer sees it. A result is seen by the rule of
// SeenResults, for which a route that names one declares store.OwnerJudgesChecks.
func ReadSightRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path PathValues, viewer model.Viewer) (found, sees bool, err error) {
	found, sees, err = sightkit.ReadSightRow(ctx, q, of, path, viewer)
	if !sees || of != routing.ProjectPathResult || access.SeesEveryRow(viewer) {
		return found, sees, err
	}
	id, _ := access.CanonicalID(path.PathValue("id"))
	sees, err = resultSeenBy(ctx, q, func(issue string) bool { return viewer.Reads(LegionProjectOf(issue)) }, id)
	return found, sees, err
}

// ReadCallerRow is ReadSightRow for a caller to whom nothing is hidden too.
func ReadCallerRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path PathValues, viewer model.Viewer) (found, sees bool, err error) {
	if access.SeesEveryRow(viewer) {
		viewer = *model.ServerViewer
	}
	return ReadSightRow(ctx, q, of, path, viewer)
}

func resultSeenBy(ctx context.Context, q store.Queryer, sees func(issue string) bool, id string) (bool, error) {
	defer AuthTimeOf(ctx).Span()()
	var results []displaymodel.CheckResult
	if err := store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
			select r.id::text, r.issue_key, r.commit_sha, r.verdict, r.run, r.surface, r.negative_control, r.carried_from, r.event_seq, r.created_at
			from check_results named
			join check_results r on r.check_artifact_id = named.check_artifact_id and r.check_block_id = named.check_block_id
				and (r.id = named.id or named.carried_from is not null and r.verdict = 'pass')
			where named.id = $1`, id)
		if err != nil {
			return err
		}
		results, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (result displaymodel.CheckResult, err error) {
			err = row.Scan(&result.ID, &result.IssueKey, &result.CommitSHA, &result.Verdict, &result.Run, &result.Surface,
				&result.NegativeControl, &result.CarriedFrom, &result.EventSeq, &result.CreatedAt)
			return result, err
		})
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the caller sees the result %s: %w", id, err)
	}
	withheld := resultsWithheldFrom(sees, results)
	return slices.ContainsFunc(results, func(result displaymodel.CheckResult) bool { return result.ID == id && !withheld[id] }), nil
}

// ProjectKeptResult is a kept answer that is a check result, less what it says of an earlier result that the request's
// viewer does not see.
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
