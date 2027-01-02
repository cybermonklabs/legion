//go:build testhooks

package conversations

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"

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

type IntentWriteForTest struct {
	Name string
	Run  func(ctx context.Context) error
}

// IntentWritesForTest is each write by which the relay changes the row of intent, whose first try is over, in a
// transaction of its own.
func IntentWritesForTest(s *core.Server, intent model.DeliveryIntent) []IntentWriteForTest {
	server, failure := &Server{Server: s}, "the listener did not answer"
	relay := func(write func(ctx context.Context, relay *CommentRelay) error) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			relay := &CommentRelay{S: s, Intent: intent}
			if _, err := relay.load(ctx); err != nil {
				return err
			}
			return write(ctx, relay)
		}
	}
	settle := func(settle RelaySettle) func(ctx context.Context) error {
		return relay(func(ctx context.Context, relay *CommentRelay) error {
			settle.claim = AttemptClaim{attempt: intent.Attempt, claimedAt: *intent.ClaimedAt}
			_, err := server.SettleRelayIntent(ctx, intent, relay, settle, model.Fence{})
			return err
		})
	}
	return []IntentWriteForTest{
		{"the stamp of a try", relay(func(ctx context.Context, relay *CommentRelay) error {
			_, err := relay.stampTry(ctx, SendOutcome{failure: failure}, model.Fence{})
			return err
		})},
		{"the undo of a stamp", relay(func(ctx context.Context, relay *CommentRelay) error {
			relay.Intent.FirstTriedAt = nil
			return relay.undoStamp(ctx, stampedTry{firstTried: *intent.FirstTriedAt, changed: true}, model.Fence{})
		})},
		{"the next time of an intent that another sender holds", func(ctx context.Context) error {
			_, err := server.deferHeldIntent(ctx, intent, time.Now().Add(time.Hour), model.Fence{})
			return err
		}},
		{"the record of a retry", relay(func(ctx context.Context, relay *CommentRelay) error {
			_, err := server.recordIntentRetry(ctx, intent, relay, SendOutcome{failure: failure}, model.Fence{})
			return err
		})},
		{"the end of an attempt and its intent", settle(RelaySettle{
			intentState: model.IntentSent, attemptState: model.DeliveryStateSent, updateAttempt: true,
		})},
		{"the end of an intent alone", settle(RelaySettle{intentState: model.IntentRefused, failure: &failure})},
		{"the end of an attempt that cannot be read", func(ctx context.Context) error {
			_, err := server.endUnreadableIntent(ctx, intent, failure, model.Fence{})
			return err
		}},
	}
}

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

func WriteWithdrawalsForTest(s *Server, ctx context.Context, actor model.Actor, sessionID, turnID string, ids []string, pressedAt time.Time, replayed bool) ([]string, int, error) {
	withdrawn, changed, _, err := s.writeWithdrawals(ctx, actor, sessionID, turnID, ids, pressedAt, stopRoles{}, replayed)
	return withdrawn, changed, err
}
