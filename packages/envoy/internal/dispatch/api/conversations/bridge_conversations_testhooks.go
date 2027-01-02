//go:build testhooks

package conversations

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/listenerwire"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentCommentRootsForTest = agentCommentRoots

type AgentConversationMessageForTest = agentConversationMessage

type AgentInterruptNoAnswerResponseForTest = agentInterruptNoAnswerResponse

func AgentMessageV2AgentConversationMessageForTest(v *agentMessageV2) agentConversationMessage {
	return v.agentConversationMessage
}

func AgentPublishRecorderStoredForTest(v *AgentPublishRecorder) []RecordedCopyForTest {
	stored := v.stored()
	copies := make([]RecordedCopyForTest, len(stored))
	for index, held := range stored {
		copies[index] = RecordedCopyForTest{Subject: held.subject, MsgID: held.msgID, Envelope: held.envelope}
	}
	return copies
}

func AttemptClaimClaimedAtForTest(v *AttemptClaim) *time.Time { return &v.claimedAt }

var CommentAttemptsReadForTest = commentAttemptsRead

type CommentBodyBlockV2ForTest = commentBodyBlockV2

type CommentListWarmPlanFieldsForTest struct {
	Active      time.Duration
	Lists       int
	MinComments int
}

type CreateAgentMessageInputForTest = CreateAgentMessageInput

const DeletedPostDeliveryErrorForTest = deletedPostDeliveryError

type DeliveryTargetForTest = DeliveryTarget

func DeliveryTargetRedirectForTest(v *DeliveryTarget) *handoffRedirect[DeliveryTarget] {
	return v.redirect
}

func DeliveryTargetTitleForTest(v *DeliveryTarget) string { return v.title }

type HandoffRedirectFieldsForTest struct {
	KeepForRole    string
	ListenerAnswer ResolvedMention
}

func HandoffRedirectKeepForRoleForTest[A any](v *handoffRedirect[A]) string { return v.keepForRole }

func HandoffRedirectListenerAnswerForTest(v *handoffRedirect[ResolvedMention]) *ResolvedMention {
	return &v.listenerAnswer
}

var IntentMayRetryForTest = intentMayRetry

const LateStopAnswerWindowForTest = lateStopAnswerWindow

const ListenerUnreachablePrefixForTest = listenerUnreachablePrefix

var LoadPendingIntentForTest = loadPendingIntent

func NewCommentListWarmPlanForTest(f CommentListWarmPlanFieldsForTest) *CommentListWarmPlan {
	return &CommentListWarmPlan{active: f.Active, lists: f.Lists, minComments: f.MinComments}
}

func NewHandoffRedirectForTest(f HandoffRedirectFieldsForTest) *handoffRedirect[ResolvedMention] {
	return &handoffRedirect[ResolvedMention]{keepForRole: f.KeepForRole, listenerAnswer: f.ListenerAnswer}
}

func NewPressTimeForTest(f PressTimeFieldsForTest) *PressTime {
	return &PressTime{at: f.At, done: f.Done}
}

func NewResolvedDeliveryForTest(f ResolvedDeliveryFieldsForTest) *ResolvedDelivery {
	return &ResolvedDelivery{body: f.Body, frame: f.Frame, idempotencyKey: f.IdempotencyKey, post: f.Post, route: f.Route, target: f.Target, throughRoleService: f.ThroughRoleService, wanted: f.Wanted}
}

func NewResolvedMentionForTest(f ResolvedMentionFieldsForTest) *ResolvedMention {
	return &ResolvedMention{Delivery: f.Delivery, ResolveError: f.ResolveError, SessionID: f.SessionID, Target: f.Target, attemptSessionID: f.AttemptSessionID, redirect: f.Redirect}
}

var OpenCommentDeliveryAttemptForTest = openCommentDeliveryAttempt

type PendingAttemptsReadForTest = pendingAttemptsRead

func PressTimeDoneForTest(v *PressTime) chan struct{} { return v.done }

type PressTimeFieldsForTest struct {
	At   time.Time
	Done chan struct{}
}

type PressTimeForTest = PressTime

var QueueDeletedPostSettlementForTest = queueDeletedPostSettlement

type RecordedCopyForTest struct {
	Subject, MsgID string
	Envelope       contracts.Envelope
}

func ResolvedDeliveryConnectedOnlyForTest(v *ResolvedDelivery) *bool { return &v.connectedOnly }

type ResolvedDeliveryFieldsForTest struct {
	Body               string
	Frame              []byte
	IdempotencyKey     string
	Post               listenerwire.DispatchPost
	Route              string
	Target             ResolvedMention
	ThroughRoleService bool
	Wanted             contracts.ExpectsReply
}

func ResolvedDeliveryFrameForTest(v *ResolvedDelivery) *[]byte { return &v.frame }

func ResolvedMentionRedirectForTest(v *ResolvedMention) *handoffRedirect[ResolvedMention] {
	return v.redirect
}

var SeenBroadcastCountQueryForTest = seenBroadcastCountQuery

var SeenBroadcastSummariesQueryForTest = seenBroadcastSummariesQuery

func SendOutcomeKeptForTest(v *SendOutcome) bool { return v.kept }

func SendOutcomeNotSentForTest(v *SendOutcome) bool { return v.notSent }

var SendOutcomeObserveDeliveredForTest = SendOutcome.observeDelivered

func SendOutcomeReachedForTest(v *SendOutcome) string { return v.reached }

func SendOutcomeRefusedForTest(v *SendOutcome) *ResolvedMention { return v.refused }

const StopAnswerWaitForTest = stopAnswerWait

const StopPressTimeQueryForTest = stopPressTimeQuery

var StoppingRolesBackoffForTest = stoppingRolesBackoff

const StoreUnconfirmedTextForTest = storeUnconfirmedText
