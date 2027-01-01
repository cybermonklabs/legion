package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var (
	AskMissingRefusal = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
)

// MarkedMessageSeen passes the message at alias as what a mark names: the first message of a conversation by
// access.ConversationClause, as the lists take it, and each other one by access.MessageClause.
func MarkedMessageSeen(alias, viewer string) string {
	return `case when ` + alias + `.in_reply_to is null then ` + access.ConversationClause(alias, viewer) + ` else ` + access.MessageClause(alias, viewer) + ` end`
}
