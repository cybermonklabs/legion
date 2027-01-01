package issues

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type votesQuery struct {
	Issue string `query:"issue"`
}

type vote struct {
	ID    string `json:"id"`
	Issue string `json:"issue"`
}

func (s *Server) listVotesExample(w http.ResponseWriter, r *http.Request) {
	var votes []vote
	query := core.V2Query[votesQuery](r)
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		if query.Issue != "" {
			named := core.StepPath{"key": query.Issue}
			found, sees, err := core.ReadCallerRow(ctx, tx, routing.ProjectPathIssue, named, viewer)
			if err != nil {
				return err
			}
			if !found || !sees {
				return core.IssueNotFoundV2(query.Issue)
			}
		}
		rows, err := tx.Query(ctx, `select v.id, v.issue from votes v
			where `+access.ProjectClause("v.project_key", "$1")+` and ($2 = '' or v.issue = $2)
			order by v.created_at desc, v.id`,
			access.VisibilityArgument(viewer), query.Issue)
		if err != nil {
			return err
		}
		votes, err = pgx.CollectRows(rows, pgx.RowToStructByPos[vote])
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, votes)
}
