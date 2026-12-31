//go:build testhooks

package conversations

import (
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ConversationVisibilityForTest = conversationVisibility

type DefinitionAnswerReadForTest = definitionAnswerRead

var ListIssueRootMessagesQueryForTest = listIssueRootMessagesQuery

const ListenerNotConfiguredTextForTest = listenerNotConfiguredText

var LockCommentAttemptTxForTest = lockCommentAttemptTx

var LockDeliveredMessageForTest = lockDeliveredMessage

var LockMessageAttemptTxForTest = lockMessageAttemptTx

var LockReplyParentMessageForTest = lockReplyParentMessage

var LockWithdrawnMessagesForTest = lockWithdrawnMessages

var MessageThreadPageQueryForTest = messageThreadPageQuery

func NewPendingMessageDeliveryForTest(f PendingMessageDeliveryFieldsForTest) *PendingMessageDelivery {
	return &PendingMessageDelivery{resolved: f.Resolved}
}

func NewSendOutcomeForTest(f SendOutcomeFieldsForTest) *SendOutcome {
	return &SendOutcome{envelopeID: f.EnvelopeID, queued: f.Queued}
}

func NewSettlementTxForTest(f apiMoveCore.SettlementTxFieldsForTest) *settlementTx {
	return &settlementTx{Tx: f.Tx, cutoff: f.Cutoff}
}

type PendingMessageDeliveryFieldsForTest struct {
	Resolved ResolvedMention
}

var ReceiptErrorForTest = receiptError

type SendOutcomeFieldsForTest struct {
	EnvelopeID *string
	Queued     bool
}

var SettlementBoundHitForTest = settlementBoundHit

var SettlementTxBeforeForTest = (*settlementTx).before

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const MessageReplyChainsQueryForTest = messageReplyChainsQuery

var ScopedMessageReplyChainsQueryForTest = scopedMessageReplyChainsQuery

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
