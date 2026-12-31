package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const HandoffColumns = `id::text, issue_key, phase, version, author, created_at, check_states_serial, step_session`

func (s *Server) WriteHandoff(w http.ResponseWriter, r *http.Request, missing, query string, args ...any) {
	var read HandoffRead
	err := s.InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, _, err := SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		read.HandoffSummary, err = ScanHandoff(tx.QueryRow(ctx, query, args...), &read.Body)
		if err != nil {
			return err
		}
		return ProjectHandoffIdentities(ctx, tx, read.IssueKey, []*model.HandoffSummary{&read.HandoffSummary})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		WriteError(w, r, apicode.HandoffNotFound, missing)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	texttrees.ShapeBuilt(texttrees.Wanted(r), read.Shape)
	routing.WriteJSON(w, http.StatusOK, read)
}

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
	visibleRows, err := q.Query(ctx, access.RosterSessionsSQL, sessions, access.VisibilityArgument(viewer))
	if err != nil {
		return fmt.Errorf("read handoff session visibility: %w", err)
	}
	visible := make(map[string]bool, len(sessions))
	var session string
	if _, err := pgx.ForEachRow(visibleRows, []any{&session}, func() error {
		visible[session] = true
		return nil
	}); err != nil {
		return fmt.Errorf("collect visible handoff sessions: %w", err)
	}
	for _, row := range rows {
		if row.StepSession != nil && !visible[*row.StepSession] {
			row.StepSession = nil
		}
	}
	return nil
}

func ScanHandoff(row pgx.Row, extra ...any) (model.HandoffSummary, error) {
	var handoff model.HandoffSummary
	var author []byte
	dest := append([]any{
		&handoff.ID, &handoff.IssueKey, &handoff.Phase, &handoff.Version, &author, &handoff.CreatedAt, &handoff.CheckStatesSerial, &handoff.StepSession,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		return model.HandoffSummary{}, err
	}
	if err := json.Unmarshal(author, &handoff.Author); err != nil {
		return model.HandoffSummary{}, fmt.Errorf("decode handoff author: %w", err)
	}
	return handoff, nil
}
