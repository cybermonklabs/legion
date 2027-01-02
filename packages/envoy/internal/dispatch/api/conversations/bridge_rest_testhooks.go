//go:build testhooks

package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type BroadcastSummaryForTest = broadcastSummary

type DefinitionAnswerReadForTest = definitionAnswerRead

var ListIssueMessageRootsQueryForTest = listIssueMessageRootsQuery

const ListenerNotConfiguredTextForTest = listenerNotConfiguredText

var LockCommentAttemptTxForTest = lockCommentAttemptTx

var LockCommentMentionForTest = lockCommentMention

var LockWithdrawnAttemptsForTest = lockWithdrawnAttempts

var LockWithdrawnPostsForTest = lockWithdrawnPosts

var MessageThreadPageQueryForTest = messageThreadPageQuery

func NewQueuedSendForTest(f QueuedSendFieldsForTest) *QueuedSend {
	return &QueuedSend{body: f.Body, delivery: f.Delivery, sessionID: f.SessionID}
}

func NewSendOutcomeForTest(f SendOutcomeFieldsForTest) *SendOutcome {
	return &SendOutcome{envelopeID: f.EnvelopeID, queued: f.Queued}
}

func NewSettlementTxForTest(f core.SettlementTxFieldsForTest) *settlementTx {
	return &settlementTx{Tx: f.Tx, cutoff: f.Cutoff}
}

type QueuedSendFieldsForTest struct {
	Body      string
	Delivery  string
	SessionID string
}

var ReceiptErrorForTest = receiptError

type SendOutcomeFieldsForTest struct {
	EnvelopeID *string
	Queued     bool
}

var SettlementBoundHitForTest = settlementBoundHit

var SettlementTxBeforeForTest = (*settlementTx).before
