package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func AskRewriteBound() time.Duration {
	return 2*reviewer.DefaultTimeout + time.Minute
}

const RunHeartbeat = 5 * time.Second

func (s *Server) AskReads() *asks.Reads {
	return asks.NewReads(s.Deps.Store.Pool, asks.Settings{
		RewriteBound: AskRewriteBound(), QuestionWait: SideQuestionWait, Now: s.Clock().Now,
		Unread: s.logUnreadEdit, Kept: keptSentences, QueueNamed: queueNamesSeen,
	})
}

func (s *Server) logUnreadEdit(ctx context.Context, askID string, event int64, err error) {
	s.Log().WarnContext(ctx, "dispatch: the rewording that an edit of an ask holds cannot be read",
		"ask", askID, "event_id", event, "error", docs.LoggedFault(err))
}

func (s *Server) LogLeftOutQuestions(ctx context.Context, issue string, leftOut []*asks.UndecodableError) {
	for _, value := range leftOut {
		s.Log().WarnContext(ctx, "dispatch: an ask whose stored value does not decode is left out of the issue's open questions",
			"ask", value.AskID, "issue", issue, "value", value.Value, "error", docs.LoggedFault(value))
	}
}

func (s *Server) LogLackingAsks(ctx context.Context, shown []asks.Shown) {
	for _, ask := range shown {
		if len(ask.Lacking) == 0 {
			continue
		}
		names, faults := make([]string, len(ask.Lacking)), make([]error, len(ask.Lacking))
		for index, value := range ask.Lacking {
			names[index], faults[index] = value.Value, value
		}
		s.Log().WarnContext(ctx, "dispatch: an ask is shown without a stored value that does not decode",
			"ask", ask.ID, "issue", DerefString(ask.IssueKey), "value", strings.Join(names, ", "), "error", docs.LoggedFault(errors.Join(faults...)))
	}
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
