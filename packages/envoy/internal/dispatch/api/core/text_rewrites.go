package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) AskReads() *asks.Reads { return s.askReadsOn(s.Deps.Store) }

// AskReadsOf is AskReads on the store that the request's statements use (StoreOf).
func (s *Server) AskReadsOf(ctx context.Context) *asks.Reads { return s.askReadsOn(s.StoreOf(ctx)) }

func (s *Server) askReadsOn(held *store.Store) *asks.Reads {
	return asks.NewReads(held.Pool, asks.Settings{
		RewriteBound: AskRewriteBound(), QuestionWait: SideQuestionWait, Now: s.Clock().Now,
		Unread: s.logUnreadEdit, Kept: keptSentences, QueueNamed: queueNamesSeen,
	})
}

func (s *Server) logUnreadEdit(ctx context.Context, askID string, event int64, err error) {
	s.Log().WarnContext(ctx, "dispatch: the rewording that an edit of an ask holds cannot be read",
		"ask", askID, "event_id", event, "error", docs.LoggedFault(err))
}
