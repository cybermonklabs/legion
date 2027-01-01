package core

import "github.com/sjawhar/envoy/internal/dispatch/model"

func UnreadDirectRepliesArgs(actorID string, sessionID *string) []any {
	return []any{model.CanonicalLogin(actorID), actorID, sessionID}
}
