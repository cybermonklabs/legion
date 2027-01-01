package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/broadcasts", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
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
		Handler:  (&Server{Server: s}).createBroadcastV2,
		Resource: "broadcasts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:   core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: createBroadcastV2Input{}},
		Shape:  core.RouteShape{Status: http.StatusCreated, Response: broadcastCreated{}},
		Scope:  core.ScopeDeploymentForAPI,
		Replay: core.ReplayRecovered(s, (&Server{Server: s}).replayBroadcast),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, conversationkit.MessageInvalidRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal,
			core.EnvoyUnreachableRefusal, RecoveryUnreadableRefusal,
			{Condition: apicode.BroadcastInputInvalid, Code: apicode.BroadcastInput},
			{Condition: apicode.BroadcastReachesNobody, Code: apicode.BroadcastEmpty},
		},
		Going: goingapi.Declared{Own: goingapi.OwnBroadcast, Row: "Send a message to several agent sessions", Words: goingMessageWords, Leaves: goingapi.LeavesSent, Example: "tell every agent session to pause for the release"},
	}
})
