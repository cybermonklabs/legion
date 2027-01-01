package legionkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const HandoffColumns = `id::text, issue_key, phase, version, author, created_at, check_states_serial, step_session`

func (s *Server) WriteHandoff(w http.ResponseWriter, r *http.Request, missing, query string, args ...any) {
	var read documentkit.HandoffRead
	err := s.InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(r.Context(), tx)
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
		core.WriteError(w, r, apicode.HandoffNotFound, missing)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	texttrees.ShapeBuilt(texttrees.Wanted(r), read.Shape)
	routing.WriteJSON(w, http.StatusOK, read)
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
