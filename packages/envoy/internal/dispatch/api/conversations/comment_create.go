package conversations

import (
	"context"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func loadStoredSuggestion(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var kind string
	err := tx.QueryRow(ctx, `
		select coalesce(suggestion->>'kind', '') from comments where id = $1
	`, id).Scan(&kind)
	return kind, err
}

const maxCommentMentions = contracts.MaxCommentMentions

func (s *Server) createComment(w http.ResponseWriter, r *http.Request) {
	s.CreateCommentFor(w, r, core.IssueOwner(r.PathValue("key")))
}
