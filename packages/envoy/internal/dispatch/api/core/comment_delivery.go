package core

import (
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var titledModeRefusal = regexp.MustCompile(`(?s)^(session \S+) \(.*\)( does not advertise \S+| sent a delivery mode that cannot be read unambiguously)$`)

func withoutAgentTitle(reason *string) *string {
	if reason == nil {
		return nil
	}
	return new(titledModeRefusal.ReplaceAllString(*reason, "$1$2"))
}

// ScanCommentDelivery reads an attempt of a comment's mention. Attempts stored by earlier releases, and those that an earlier
// listener refuses, hold the agent's title in their reason. It leaves the title out, since not everybody who reads the comment may
// see the agent.
func ScanCommentDelivery(row pgx.Row, extra ...any) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	fields := []any{
		&attempt.CommentID, &attempt.Target, &attempt.Attempt, &attempt.Delivery, &attempt.SessionID,
		&attempt.EnvelopeID, &attempt.Duplicate, &attempt.State, &attempt.Error, &attempt.ResolveError,
		&attempt.ReplyID, &attempt.CreatedAt,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.CommentDelivery{}, err
	}
	attempt.Error, attempt.ResolveError = withoutAgentTitle(attempt.Error), withoutAgentTitle(attempt.ResolveError)
	return attempt, nil
}
