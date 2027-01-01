package core

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProjectHandoffIdentities uses the same snapshot for the issue, reader and saved identities.
func ProjectHandoffIdentities(ctx context.Context, q Queryer, issue string, rows []*model.HandoffSummary) error {
	project, _, err := IssueProject(ctx, q, issue)
	if err != nil {
		return err
	}
	if project == "" || !ProjectSeen(ctx)(project) {
		return pgx.ErrNoRows
	}
	if !ViewerHidesRows(ctx) {
		return nil
	}
	var sessions []string
	for _, row := range rows {
		author := VisibleActor(ctx, project, row.Author)
		if author != row.Author {
			row.Author, row.StepSession = author, nil
		}
		if row.StepSession != nil {
			sessions = append(sessions, *row.StepSession)
		}
	}
	if len(sessions) == 0 {
		return nil
	}
	viewer, _ := ViewerFrom(ctx)
	visible := make(map[string]bool, len(sessions))
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		visibleRows, err := q.Query(ctx, access.RosterSessionsSQL, sessions, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		var session string
		_, err = pgx.ForEachRow(visibleRows, []any{&session}, func() error {
			visible[session] = true
			return nil
		})
		return err
	}); err != nil {
		return fmt.Errorf("read handoff session visibility: %w", err)
	}
	for _, row := range rows {
		if row.StepSession != nil && !visible[*row.StepSession] {
			row.StepSession = nil
		}
	}
	return nil
}
