package answerkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	AskMissingRefusal = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
)

// MarkedMessageSeen passes the post at alias as what a mark names: the first post of a direct conversation by
// access.ConversationClause, as the lists take it, and each other post by access.PostClause.
func MarkedMessageSeen(alias, viewer string) string {
	return `case when ` + alias + `.reply_to is null then ` + access.ConversationClause(alias, viewer) + ` else ` + access.PostClause(alias, viewer) + ` end`
}
