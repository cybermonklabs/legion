package access

import (
	"net/http"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/envoy-tokens", Caller: routing.Caller{Kind: routing.CallerNamedSession, NativeSessionID: true, Refusal: apicode.ActorSessionMismatch}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, OnRequestPool: true,
		OwnerRules: []ownerrule.Rule{store.OwnerManagesPersonalTokens},
		Description: "The session that the path names asks for an Envoy token: one with which it connects to the Envoy hub " +
			"itself and gets its messages there, such as an agent on a person's own machine. It presents a personal " +
			"agent token that may write as its bearer, which needs no scope, and in the DPoP header one proof (RFC 9449) " +
			"signed with the session's own key: htm POST, htu this address as it was called, ath the SHA-256 of the agent " +
			"token, iat now, and a new jti for each request. Any other credential is 403 AGENT_TOKEN_REQUIRED, and no proof or " +
			"several is 400 SESSION_PROOF_INVALID. Answers 201 the token, which the secrets broker gives, bound to the key of " +
			"the proof. It opens the hub and nothing else, carries the projects that the agent token lists and its " +
			"person sees now, and is good for expires_in seconds, an hour at most and never longer than the agent token. " +
			"There is no refresh: the session asks again with a new proof. An agent token that lists projects of " +
			"which its person sees none, and one of a restricted member that lists none, is 400 PROJECTS_REQUIRED. " +
			"The request is a use of the session by the agent token's person. A session that Dispatch knows as another person's is 403 " +
			"ACTOR_SESSION_MISMATCH, and no use is recorded. Revoking the agent token ends each Envoy token that was " +
			"given for it. A person's cookie and a credential that proves another session are 403 ACTOR_SESSION_MISMATCH too, and a " +
			"session_id that is no session id is 400 INVALID_INPUT. The answer is never kept, so the route takes no " +
			"Idempotency-Key. " + BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).createEnvoyTokenV2,
		Resource: "envoy-tokens", Kind: routing.KindCollection,
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: cipherwire.SessionToken{}, Refusals: BrokerRefusalAnswers(brokerEnvoyTokenCall),
		},
		Scope: routing.ScopeSession, SessionPath: "session_id", NoRequestKey: true, AnswerHoldsSecret: true,
		NoCommand: "program-only:envoy-tokens",
		Refusals: BrokerRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ValueInvalidRefusal, core.ActingSessionMismatchRefusal,
			envoyTokenWithoutAgentTokenRefusal, sessionProofMissingRefusal, agentTokenReachesNoProjectRefusal,
		}, brokerEnvoyTokenCall),
	}
})
