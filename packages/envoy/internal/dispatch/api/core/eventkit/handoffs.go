package eventkit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ProjectHandoffIdentities uses the same snapshot for the issue, reader and saved identities.
func ProjectHandoffIdentities(ctx context.Context, q wirekit.Queryer, issue string, rows []*model.HandoffSummary) error {
	project, _, err := sightkit.IssueProject(ctx, q, issue)
	if err != nil {
		return err
	}
	if project == "" || !sightkit.ProjectSeen(ctx)(project) {
		return pgx.ErrNoRows
	}
	if !sightkit.ViewerHidesRows(ctx) {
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
	viewer, _ := sightkit.ViewerFrom(ctx)
	visible, err := access.SeenSessions(ctx, q, sessions, viewer)
	if err != nil {
		return fmt.Errorf("read handoff session visibility: %w", err)
	}
	for _, row := range rows {
		if row.StepSession != nil && !visible[*row.StepSession] {
			row.StepSession = nil
		}
	}
	return nil
}
