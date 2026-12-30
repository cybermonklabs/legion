package core

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func AskRewriteBound() time.Duration {
	return 2*reviewer.DefaultTimeout + time.Minute
}

const RunHeartbeat = 5 * time.Second

func (s *Server) AskReads() *asks.Reads {
	return asks.NewReads(s.Deps.Store.Pool, asks.Settings{
		RewriteBound: AskRewriteBound(), QuestionWait: SideQuestionWait, Now: s.Clock().Now,
		Unread: s.logUnreadEdit, Kept: keptSentences, QueueNamed: queueNamesSeen,
		HidesRows: ViewerHidesRows, InSnapshot: readerInSnapshot,
	})
}

func readerInSnapshot(ctx context.Context, tx store.Tx, caller model.Actor) (context.Context, model.Viewer, error) {
	return SnapshotViewerOf(WithRequestViewer(ctx, caller), tx)
}

func (s *Server) logUnreadEdit(ctx context.Context, askID string, event int64, err error) {
	s.Log().WarnContext(ctx, "dispatch: the rewording that an edit of an ask holds cannot be read",
		"ask", askID, "event_id", event, "error", docs.LoggedFault(err))
}

func StoppedRun(alias string, bound time.Duration) string {
	return askrows.StoppedRewrite(alias, askrows.Interval(bound))
}

func keptSentences(kept []string) string {
	sentences := make([]string, 0, len(kept))
	for _, name := range kept {
		if sentence := reviewer.Keep(name).Sentence(); sentence != "" {
			sentences = append(sentences, sentence)
		}
	}
	return strings.Join(sentences, " ")
}
