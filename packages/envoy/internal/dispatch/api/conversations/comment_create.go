package conversations

import (
	"context"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
)

func loadStoredSuggestion(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var kind string
	err := tx.QueryRow(ctx, `
		select coalesce(suggestion->>'kind', '') from comments where id = $1
	`, id).Scan(&kind)
	return kind, err
}

const maxCommentMentions = contracts.MaxCommentMentions

func (s *Server) createComment(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	conversationkit.Of(s.Server).CreateCommentFor(w, r, core.IssueOwner(r.PathValue("key")), recovery)
}

const replyRecipientDescription = "A person's reply with no mentions goes to its thread's addressed_to, in delivery's mode or else that of the newest delivery between the two; an empty mentions list, under and responds_to each leave that recipient out. "

const noteDescription = "note true marks an agent's comment that is for everyone on the issue: it stands under All in the issue's Conversation and reaches nobody's Inbox, where one that names nobody and has no note stands under Agents. "
