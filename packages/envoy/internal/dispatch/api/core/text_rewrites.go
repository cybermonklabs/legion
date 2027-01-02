package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func (s *Server) AskReads() *asks.Reads {
	return asks.NewReads(s.Deps.Store.Pool, asks.Settings{
		RewriteBound: AskRewriteBound(), QuestionWait: SideQuestionWait, Now: s.Clock().Now, Viewer: s.ReadingViewer,
		Unread: s.logUnreadEdit, Kept: keptSentences, QueueNamed: queueNamesSeen,
	})
}

func (s *Server) logUnreadEdit(ctx context.Context, askID string, event int64, err error) {
	s.Log().WarnContext(ctx, "dispatch: the rewording that an edit of an ask holds cannot be read",
		"ask", askID, "event_id", event, "error", docs.LoggedFault(err))
}
