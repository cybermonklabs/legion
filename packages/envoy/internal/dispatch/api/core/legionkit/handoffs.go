package legionkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const HandoffColumns = `id::text, issue_key, phase, version, author, created_at, check_states_serial, step_session`

func (s *Server) WriteHandoff(w http.ResponseWriter, r *http.Request, missing, query string, args ...any) {
	read, err := s.ReadHandoff(r.Context(), texttrees.Wanted(r), missing, query, args...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

// ReadHandoff is the one handoff that query finds, with the trees of its text where trees asks for them.
func (s *Server) ReadHandoff(ctx context.Context, trees bool, missing, query string, args ...any) (documentkit.HandoffRead, error) {
	var read documentkit.HandoffRead
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		read.HandoffSummary, err = ScanHandoff(tx.QueryRow(ctx, query, args...), &read.Body)
		if err != nil {
			return err
		}
		return core.ProjectHandoffIdentities(ctx, tx, read.IssueKey, []*model.HandoffSummary{&read.HandoffSummary})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return read, core.Errorf(apicode.HandoffNotFound, "%s", missing)
	}
	if err != nil {
		return read, err
	}
	texttrees.ShapeBuilt(trees, read.Shape)
	return read, nil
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
