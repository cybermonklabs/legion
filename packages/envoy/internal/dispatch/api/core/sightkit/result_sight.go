package sightkit

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	sightResultStatement        = `select ` + access.ResultClause("c", "$2") + `, c.carried_from is not null from check_results c where c.id = $1`
	sightResultSourcesStatement = `select c.id::text, c.issue_key, c.verdict, c.commit_sha, c.carried_from, c.run, c.surface, c.negative_control, c.event_seq, c.created_at
		from check_results named
		join check_results c on c.check_artifact_id = named.check_artifact_id and c.check_block_id = named.check_block_id
		where named.id = $1 and (c.verdict = 'pass' or c.id = named.id)`
)

// WithheldResults are the ids of the results that the request's viewer does not see. results holds every result of one
// check. A carried pass repeats the run, the surface and the negative control of an earlier pass, so it is seen where
// results holds such a pass with the same words and the viewer sees that one. One is enough.
func WithheldResults(ctx context.Context, results []displaymodel.CheckResult) map[string]bool {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return nil
	}
	return resultsWithheldFrom(viewer, results)
}

// SeesResult is whether the request's viewer sees the result with this id, by the rule of a route whose path names it.
func SeesResult(ctx context.Context, q store.Queryer, id string) (bool, error) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return true, nil
	}
	_, sees, err := ReadSightRow(ctx, q, routing.ProjectPathResult, wirekit.StepPath{"id": id}, viewer)
	return sees, err
}

func readResultRow(ctx context.Context, q store.Queryer, id string, viewer model.Viewer) (found, sees bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		var carried bool
		err := q.QueryRow(ctx, sightResultStatement, id, access.VisibilityArgument(viewer)).Scan(&sees, &carried)
		if Unaddressed(err) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		if !sees || !carried || access.SeesEveryRow(viewer) {
			return nil
		}
		rows, err := q.Query(ctx, sightResultSourcesStatement, id)
		if err != nil {
			return err
		}
		results, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (result displaymodel.CheckResult, err error) {
			err = row.Scan(&result.ID, &result.IssueKey, &result.Verdict, &result.CommitSHA, &result.CarriedFrom,
				&result.Run, &result.Surface, &result.NegativeControl, &result.EventSeq, &result.CreatedAt)
			return result, err
		})
		sees = err == nil && !resultsWithheldFrom(viewer, results)[id]
		return err
	})
	if err != nil {
		return false, false, fmt.Errorf("read whether the caller sees the result %s: %w", id, err)
	}
	return found, sees, nil
}

func resultsWithheldFrom(viewer model.Viewer, results []displaymodel.CheckResult) map[string]bool {
	sight := resultSight{results: results, sees: projectSeenBy(viewer), seen: make(map[string]bool, len(results))}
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
	sees    func(project string) bool
	seen    map[string]bool
}

func (sight resultSight) of(result *displaymodel.CheckResult) bool {
	seen, known := sight.seen[result.ID]
	if !known {
		sight.seen[result.ID] = false
		seen = sight.sees(wirekit.LegionProjectOf(result.IssueKey)) && sight.ofCopiedWords(result)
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
