package api

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ImportLegacyDefects(ctx context.Context, migration Deps, project string, input io.Reader) error {
	if err := migration.Store.Migrate(ctx); err != nil {
		return err
	}
	return (&server{deps: migration}).importLegacyDefectExport(ctx, project, input)
}

func (s *server) importLegacyDefectExport(ctx context.Context, project string, input io.Reader) error {
	export, err := store.ReadLegacyDefectExport(input, project)
	if err != nil || len(export.Defects) == 0 {
		return err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
		return err
	}
	issues := make(map[string]engineIssue)
	for _, row := range export.Defects {
		issues[row.Issue] = engineIssue{}
	}
	keys := slices.Collect(maps.Keys(issues))
	rows, err := tx.Query(ctx, `select key from issues where key=any($1) or key in (select parent_key from issues where key=any($1))`, keys)
	if err != nil {
		return err
	}
	owners, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Owner, error) {
		var key string
		err := row.Scan(&key)
		return store.IssueOwner(key), err
	})
	if err != nil {
		return err
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	projects := []string{project}
	for _, key := range keys {
		issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1`, key))
		if err != nil {
			return err
		}
		if issue.Project != project {
			return fmt.Errorf("legacy defect issue %s is not in export project %s", key, project)
		}
		issues[key] = issue
		_, destination, err := defectAddress(ctx, tx, key)
		if err != nil {
			return err
		}
		projects = append(projects, destination)
	}
	if err := events.LockEngineProjects(ctx, tx, projects); err != nil {
		return err
	}
	var written []model.Event
	ctx = context.WithValue(ctx, engineCommitEventsKey{}, &written)
	actor := model.Actor{Kind: "system", ID: "legacy-defect-import"}
	for _, row := range export.Defects {
		id := uuid.NewString()
		state := row.State
		if state == "merged" {
			state = "withdrawn"
		}
		inserted, err := tx.Exec(ctx, `insert into issue_defects(defect_id,issue_key,task_id,check_id,reporter,summary,evidence_link,
			state,run_epoch,recorded_at,withdrawn_at,withdraw_reason,legacy_source,legacy_project,legacy_id,legacy_merged_at)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
			on conflict (legacy_source,legacy_project,legacy_id) do nothing`, id, row.Issue, row.Task, row.Check,
			row.Reporter, row.Summary, row.EvidenceLink, state, row.RunEpoch, row.RecordedAt, row.WithdrawnAt, row.WithdrawReason, export.Source, project, row.ID, row.MergedAt)
		if err != nil {
			return err
		}
		if inserted.RowsAffected() == 0 || state != "open" {
			continue
		}
		issue := issues[row.Issue]
		defect := defectRecord{ID: id, Task: row.Task, Check: row.Check, Reporter: row.Reporter.DefectReporter,
			Summary: row.Summary, EvidenceLink: row.EvidenceLink, State: state}
		if _, err := s.publishOpenDefect(ctx, tx, issue, actor, defect); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, written...)
	return nil
}
