//go:build testhooks

package conversations

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AcceptedAsUserTurnForTest = AcceptedAsUserTurn

var AcceptedVersionNameForTest = acceptedVersionName

type AgentConversationReadForTest = agentConversationRead

type AgentInterruptInputForTest = agentInterruptInput

type AgentInterruptResponseForTest = agentInterruptResponse

type AgentMessageV2ForTest = agentMessageV2

var AnswersDeliveryForTest = AnswersDelivery

type AttemptClaimFieldsForTest struct {
	Attempt   int
	ClaimedAt time.Time
}

type BroadcastCreatedForTest = broadcastCreated

type BroadcastReadForTest = BroadcastRead

type BroadcastTargetFieldsForTest struct {
	SessionID string
	Title     string
}

type BroadcastTargetForTest = BroadcastTarget

var CommentBodyV2EtagForTest = commentBodyV2.etag

var CommentProjectForTest = CommentProject

type CommentBodyV2ForTest = commentBodyV2

func CommentBodyV2RevisionForTest(v *commentBodyV2) *int { return &v.revision }

const CommentListCacheBytesForTest = CommentListCacheBytes

type CommentThreadFollowerForTest = CommentThreadFollower

type CommentThreadFollowersForTest = commentThreadFollowers

const CommentThreadRepliesQueryForTest = commentThreadRepliesQuery

var DeliveryOutcomeForTest = deliveryOutcome

func DeliveryTargetResolveErrorForTest(v *DeliveryTarget) string { return v.resolveError }

func DeliveryTargetSessionIDForTest(v *DeliveryTarget) string { return v.sessionID }

var ErrQueuedPublishNotStartedAtExitForTest = errQueuedPublishNotStartedAtExit

var ErrQueuedPublishWaitAtExitForTest = errQueuedPublishWaitAtExit

var IntentStateForOutcomeForTest = intentStateForOutcome

const ItemBlockRowsQueryForTest = itemBlockRowsQuery

const ListenerTakeoverWindowForTest = listenerTakeoverWindow

var MentionSupersededTextForTest = mentionSupersededText

type MessageReadForTest = messageRead

type MessageReadV2ForTest = messageReadV2

func MessageReadV2ShapedMessageForTest(v *messageReadV2) core.ShapedMessage { return v.ShapedMessage }

func NewAttemptClaimForTest(f AttemptClaimFieldsForTest) *AttemptClaim {
	return &AttemptClaim{attempt: f.Attempt, claimedAt: f.ClaimedAt}
}

func NewBroadcastTargetForTest(f BroadcastTargetFieldsForTest) *BroadcastTarget {
	return &BroadcastTarget{sessionID: f.SessionID, title: f.Title}
}

var NewCommentListCacheForTest = NewCommentListCache

func NewPostWriterForTest(f PostWriterFieldsForTest) *PostWriter {
	return &PostWriter{Author: f.Author, ArtifactID: f.ArtifactID, IssueKey: f.IssueKey}
}

func NewRelaySettleForTest(f RelaySettleFieldsForTest) *RelaySettle {
	return &RelaySettle{attemptState: f.AttemptState, claim: f.Claim, envelopeID: f.EnvelopeID, intentState: f.IntentState, updateAttempt: f.UpdateAttempt}
}

type PostWriterFieldsForTest struct {
	Author     model.Actor
	ArtifactID *string
	IssueKey   *string
}

const ReceiptTimeoutTextForTest = receiptTimeoutText

func RelaySettleAttemptStateForTest(v *RelaySettle) *string { return &v.attemptState }

func RelaySettleDuplicateForTest(v *RelaySettle) *bool { return &v.duplicate }

func RelaySettleEnvelopeIDForTest(v *RelaySettle) **string { return &v.envelopeID }

func RelaySettleFailureForTest(v *RelaySettle) **string { return &v.failure }

type RelaySettleFieldsForTest struct {
	AttemptState  string
	Claim         AttemptClaim
	EnvelopeID    *string
	IntentState   string
	UpdateAttempt bool
}

func RelaySettleIntentStateForTest(v *RelaySettle) *string { return &v.intentState }

type RelayedAttemptForTest = RelayedAttempt

type ResolvedMentionFieldsForTest struct {
	Delivery         string
	ResolveError     string
	SessionID        *string
	Target           string
	AttemptSessionID string
	Redirect         *handoffRedirect[ResolvedMention]
}

var ResolvedMentionForTest = resolvedMention

var RetryableDeliveryFailureForTest = retryableDeliveryFailure

const RoleHolderWaitForTest = roleHolderWait

func SendOutcomeDuplicateForTest(v *SendOutcome) bool { return v.duplicate }

func SendOutcomeEnvelopeIDForTest(v *SendOutcome) *string { return v.envelopeID }

func SendOutcomeFailureForTest(v *SendOutcome) string { return v.failure }

type SendOutcomeForTest = SendOutcome

func SendOutcomeQueuedForTest(v *SendOutcome) bool { return v.queued }

const SessionAnswersOldestForTest = sessionAnswersOldest

type SessionAnswersV2ForTest = sessionAnswersV2

const SessionAnswersWindowForTest = sessionAnswersWindow

const UndeliverableMentionGoneForTest = undeliverableMentionGone
