package results

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	resultops "github.com/sjawhar/envoy/dispatchops/results"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) listResults(ctx context.Context, kept resultops.Filters, page resource.PlacePage) (dispatchwire.List[resultops.ListedResult], error) {
	list := dispatchwire.List[resultops.ListedResult]{Items: []resultops.ListedResult{}}
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		if err := refuseUnseenIssue(ctx, tx, kept.Issue); err != nil {
			return err
		}
		artifact, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, tx, kept.Issue, "")
		if err != nil || !held {
			return err
		}
		where, args := "check_results.check_artifact_id = $1::uuid", []any{artifact.ID}
		for _, filter := range []struct{ column, value string }{{"check_block_id", kept.Check}, {"commit_sha", kept.Commit}} {
			if filter.value != "" {
				args = append(args, filter.value)
				where += fmt.Sprintf(" and check_results.%s = $%d", filter.column, len(args))
			}
		}
		return store.AsOwnerIn(ctx, tx, store.OwnerJudgesChecks, func(q store.Queryer) error {
			withheld, err := checkkit.WithheldResultsOf(ctx, q, artifact.ID)
			if err != nil {
				return err
			}
			args = append(args, slices.AppendSeq([]string{}, maps.Keys(withheld)))
			where += fmt.Sprintf(" and check_results.id <> all($%d::uuid[])", len(args))
			if err := q.QueryRow(ctx, `select count(*) from check_results where `+where, args...).Scan(&list.Total); err != nil {
				return fmt.Errorf("count the results of %s: %w", kept.Issue, err)
			}
			behind, place := page.Behind(len(args) + 1)
			args = append(slices.Concat(args, place), page.Fetch())
			rows, err := readListedResults(ctx, q, fmt.Sprintf("%s and %s order by %s limit $%d", where, behind, page.Order.Terms(), len(args)), args...)
			if err != nil {
				return fmt.Errorf("list the results of %s: %w", kept.Issue, err)
			}
			list.Items, list.Next = keyset.Cut(page.Page, rows, placeOfResult)
			return addLaterRecords(ctx, q, artifact.ID, list.Items, withheld)
		})
	})
	return list, err
}

func (s *Server) readResult(ctx context.Context, id string) (resultops.ListedResult, error) {
	missing := apicode.Refuse(apicode.ResultNotFound, "result not found")
	parsed, err := uuid.Parse(id)
	if err != nil {
		return resultops.ListedResult{}, missing
	}
	var row resultops.ListedResult
	err = s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		return store.AsOwnerIn(ctx, tx, store.OwnerJudgesChecks, func(q store.Queryer) error {
			rows, err := readListedResults(ctx, q, "check_results.id = $1::uuid", parsed.String())
			if err != nil {
				return fmt.Errorf("read the result %s: %w", id, err)
			}
			if len(rows) == 0 || !core.IssueKeySeen(ctx)(rows[0].CheckIssueKey) {
				return missing
			}
			withheld, err := checkkit.WithheldResultsOf(ctx, q, rows[0].CheckArtifactID)
			if err != nil {
				return err
			}
			if withheld[rows[0].ID] {
				return missing
			}
			err = addLaterRecords(ctx, q, rows[0].CheckArtifactID, rows, withheld)
			row = rows[0]
			return err
		})
	})
	return row, err
}

func refuseUnseenIssue(ctx context.Context, q core.Queryer, key string) error {
	err := pgx.ErrNoRows
	if core.IssueKeySeen(ctx)(key) {
		err = core.RefuseMissingIssue(ctx, q, key)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	return err
}

func readListedResults(ctx context.Context, q store.Queryer, where string, args ...any) ([]resultops.ListedResult, error) {
	rows, err := q.Query(ctx, checkkit.CheckResultSelect+" where "+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]resultops.ListedResult{}, rows, func(row pgx.CollectableRow) (resultops.ListedResult, error) {
		result, err := checkkit.ScanCheckResult(row)
		return resultops.ListedResult{CheckResult: result}, err
	})
}

func placeOfResult(row resultops.ListedResult) keyset.Place {
	stored := row.RecordedAt
	if stored.IsZero() {
		stored = row.CreatedAt
	}
	return keyset.Place{keyset.IntegerValue(stored.UnixMicro()), keyset.UUIDValue(uuid.MustParse(row.ID))}
}

func addLaterRecords(ctx context.Context, q store.Queryer, artifactID string, rows []resultops.ListedResult, withheld map[string]bool) error {
	if len(rows) == 0 {
		return nil
	}
	if err := addReplacements(ctx, q, rows, withheld); err != nil {
		return fmt.Errorf("read what replaced the results of document %s: %w", artifactID, err)
	}
	retracted, err := checkkit.LoadCheckResultRetractions(ctx, q, artifactID)
	if err != nil {
		return err
	}
	for index := range rows {
		if retraction, held := retracted[rows[index].ID]; held {
			rows[index].Retracted = &retraction
		}
	}
	return nil
}

func addReplacements(ctx context.Context, q store.Queryer, rows []resultops.ListedResult, withheld map[string]bool) error {
	byID, ids := make(map[string]*resultops.ListedResult, len(rows)), make([]string, len(rows))
	for index := range rows {
		byID[rows[index].ID], ids[index] = &rows[index], rows[index].ID
	}
	links, err := q.Query(ctx, `
		select supersession.earlier_result_id::text, later.id::text,
		       exists (select from check_result_retractions retraction where retraction.result_id = later.id)
		from check_result_supersessions supersession
		join check_results later on later.id = supersession.later_result_id
		where supersession.earlier_result_id = any($1::uuid[]) or supersession.later_result_id = any($1::uuid[])
		order by coalesce(later.recorded_at, later.created_at), later.id
	`, ids)
	if err != nil {
		return err
	}
	var earlier, later string
	var retracted bool
	_, err = pgx.ForEachRow(links, []any{&earlier, &later, &retracted}, func() error {
		if row := byID[earlier]; row != nil && !retracted && !withheld[later] {
			row.SupersededBy = later
		}
		if row := byID[later]; row != nil && withheld[earlier] {
			row.Supersession = nil
		}
		return nil
	})
	return err
}

func (s *Server) addStanding(ctx context.Context, issue, at string, readOnly bool, rows []resultops.ListedResult) error {
	if len(rows) == 0 {
		return nil
	}
	compared := make(map[string]bool, len(rows))
	for _, row := range rows {
		compared[row.ID] = true
	}
	read, _, err := checkkit.Of(s.Server).ReadIssueChecksView(ctx, issue, at, readOnly, nil, nil, checkkit.ResultsView{Compared: compared, EveryResult: true, QueueWriters: true})
	if err != nil {
		return standingUnread(err)
	}
	standing := make(map[string]*displaymodel.CheckResult, len(rows))
	for _, check := range read.Checks {
		for index := range check.Results {
			standing[check.Results[index].ID] = &check.Results[index]
		}
	}
	for index := range rows {
		row := &rows[index]
		stands, held := standing[row.ID]
		row.CheckRemoved = new(!held)
		if held {
			row.CommitStands, row.CheckWordsMoved, row.NotCounted = stands.CommitStands, stands.CheckWordsMoved, stands.NotCounted
		}
	}
	return nil
}

func standingUnread(err error) error {
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) || errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read where the results stand: %s", err.Error())
	}
	return err
}
