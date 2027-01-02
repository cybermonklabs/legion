package conversations

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/comments/{id}/deliveries/{attempt}/state", Caller: core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.AcceptForbidden}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "The attempt's session records that it took a direct post as its user's own turn, under a bearer " +
			"credential, the session naming itself in actor, with the plugin's timing fields envoy_stored_at and " +
			"plugin_receipt_to_accept_ms where it has them, and first_handling, the token of the listener's record of the " +
			"attempt's first handoff to the session: a cookie caller and another session's attempt are 403 " +
			"ACCEPT_FORBIDDEN, and 503 ENVOY_UNAVAILABLE where the Envoy listener does not say whether that session " +
			"replaced the post's. One compare-and-set: only a post of a direct conversation written to that session " +
			"itself, its one mention session:<id>, on no issue and no document, neither a broadcast's copy nor in a " +
			"copy's thread (409 ACCEPT_NOT_DIRECT), that a person wrote (409 ACCEPT_NOT_WRITTEN_BY_PERSON) themselves, not an agent for them (409 ACCEPT_WRITTEN_BY_AGENT), sent as a Send " +
			"or an Aside (409 ACCEPT_NOT_ASIDE_OR_STEER); only the post's latest attempt to that session (409 " +
			"ACCEPT_SUPERSEDED), when no attempt of it was accepted before (409 ACCEPT_ALREADY_ACCEPTED), which a person " +
			"requested (409 ACCEPT_NOT_REQUESTED_BY_PERSON), that person being the post's author (409 " +
			"ACCEPT_NOT_REQUESTED_BY_AUTHOR), which did not fail (409 ACCEPT_FAILED). Dispatch takes a qualifying attempt " +
			"within one minute of the delivery request. For an older attempt, first_handling and Idempotency-Key must " +
			"match the listener's record of this attempt's first handoff to this session, and that handoff must have " +
			"occurred within the past minute. " + acceptWaitDescription +
			"Connected-only deliveries (connected_only) and model or thinking switches " +
			"expire one minute after the delivery request. Dispatch refuses an older attempt without eligible proof (409 " +
			"ACCEPT_STALE). An attempt a Stop of the session withdrew that passes every check above is 409 " +
			"ACCEPT_WITHDRAWN. A session that reports the post as saved says that its conversation already has it: the " +
			"same checks hold, but no time limit, and first_handling is not read. Answers the attempt with accepted_at and accepted_as and the post's stored body under " +
			"comment_id, and appends comment.accepted. A repeat of a take under its Idempotency-Key gets the first answer; " +
			"one under another key answers 409 ACCEPT_ALREADY_ACCEPTED until the plugins read already_accepted. An " +
			"attempt the post does not have is 404 DELIVERY_NOT_FOUND. A process of a build that has no such route " +
			"answers it as no route.",
		Handler:     (&Server{Server: s}).takeCommentDelivery,
		GoingExempt: core.GoingWriteNoToolYet,
		Resource:    "state", Kind: core.KindStateForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]reflect.Type{
			"accepted": reflect.TypeFor[AcceptDeliveryStateInput](),
			"saved":    reflect.TypeFor[AcceptDeliveryStateInput](),
		}},
		Shape:          core.RouteShape{Status: http.StatusOK, Response: core.AcceptedCommentDelivery{}},
		Scope:          core.ScopeSessionForAPI,
		IDs:            V2CommentIDs(),
		SessionOwnsKey: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, deliveryMissingRefusal, core.EnvoyUnreachableRefusal,
			{Condition: apicode.AcceptNotTheRecipient, Code: apicode.AcceptForbidden},
			{Condition: apicode.AcceptOfIndirectMessage, Code: apicode.AcceptNotDirect},
			{Condition: apicode.AcceptOfMessageNoPersonWrote, Code: apicode.AcceptNotWrittenByPerson},
			{Condition: apicode.AcceptOfAgentWrittenMessage, Code: apicode.AcceptWrittenByAgent},
			{Condition: apicode.AcceptOfOtherMode, Code: apicode.AcceptNotAsideOrSteer},
			{Condition: apicode.AcceptOfOlderAttempt, Code: apicode.AcceptSuperseded},
			{Condition: apicode.AcceptAfterAccept, Code: apicode.AcceptAlreadyAccepted},
			{Condition: apicode.AcceptOfAttemptNoPersonAsked, Code: apicode.AcceptNotRequestedByPerson},
			{Condition: apicode.AcceptOfAttemptAnotherAsked, Code: apicode.AcceptNotRequestedByAuthor},
			{Condition: apicode.AcceptOfFailedAttempt, Code: apicode.AcceptFailed},
			{Condition: apicode.AcceptOfStaleAttempt, Code: apicode.AcceptStale},
			{Condition: apicode.AcceptOfWithdrawnAttempt, Code: apicode.AcceptWithdrawn},
		},
	}
})
