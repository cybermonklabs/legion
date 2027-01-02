package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Own: goingapi.OwnBroadcast, Row: "Send a message to several agent sessions", Words: goingMessageWords, Leaves: goingapi.LeavesSent, Example: "tell every agent session to pause for the release"},

		Method: http.MethodPost, Pattern: "/broadcasts", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Send one message to many sessions, which needs the person scope: one " +
			"targeted message per recipient under a shared broadcast, answered 201 once it is committed while each " +
			"recipient's delivery runs behind the answer. A selected session the Envoy listener knows and that is not " +
			"running is a recipient like any other, its copy stored for it; one " +
			"the listener knows nothing about or the caller may not see, or one that does not advertise the mode, is " +
			"excluded and named in excluded, never switched to another mode, and a send " +
			"none of whose sessions can take it is 400 BROADCAST_EMPTY. A repeat under its Idempotency-Key answers 201 the " +
			"broadcast the key made, the attempts of every recipient the caller may read as they stand and the first answer's exclusions. 400 " +
			"BROADCAST_INPUT, INVALID_MESSAGE, CAP_EXCEEDED or DECISION_BLOCK_IN_BODY for a send it refuses, 503 " +
			"ENVOY_UNAVAILABLE without a listener.",
		Recovery: core.RecoverableWrite[core.BroadcastRecovery]{Write: (&Server{Server: s}).createBroadcastV2, Replay: (&Server{Server: s}).replayBroadcast}.On(s),
		Resource: "broadcasts", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: createBroadcastV2Input{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: broadcastCreated{}},
		Scope: routing.ScopeDeployment,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, conversationkit.MessageInvalidRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal,
			core.EnvoyUnreachableRefusal, RecoveryUnreadableRefusal,
			{Condition: apicode.BroadcastInputInvalid, Code: apicode.BroadcastInput},
			{Condition: apicode.BroadcastReachesNobody, Code: apicode.BroadcastEmpty},
		},
	}
})
