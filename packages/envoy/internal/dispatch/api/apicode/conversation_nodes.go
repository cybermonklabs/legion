package apicode

import "net/http"

var (
	NodeOperationInput = both("NODE_OPERATION_INPUT", http.StatusBadRequest)
	NodeKindNotServed  = both("NODE_KIND_NOT_SERVED", http.StatusBadRequest)
	NodeNeedsSource    = both("NODE_NEEDS_SOURCE", http.StatusBadRequest)
	NodeChanged        = both("NODE_CHANGED", http.StatusConflict)
	DeleteNotPermitted = both("DELETE_NOT_PERMITTED", http.StatusForbidden)
)

var (
	ConversationOperationInvalid = Condition{"the typed conversation operation's input is invalid"}
	ConversationKindUnknown      = Condition{"the node kind takes no typed conversation operation"}
	ConversationSourceMissing    = Condition{"the node has no licensed source on the issue or an ancestor"}
	ConversationControlMissing   = Condition{"a before-merge check has no negative control"}
	ConversationRevisionOld      = Condition{"the node revision changed before the operation"}
	ConversationTargetGone       = Condition{"the conversation node was deleted"}
	ConversationDeleteRefused    = Condition{"the credential cannot delete this conversation node"}
)
