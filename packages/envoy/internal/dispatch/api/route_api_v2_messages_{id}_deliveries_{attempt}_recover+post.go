package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The row is served at /api/v2 alone, where the plugin calls it: no released client calls a /api/v1
// path of it, and /api/v1 is deprecated.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries/{attempt}/recover", Auth: authBearer, Versions: onlyV2,
		Sight: sightPath,
		Description: "Read only the calling session's existing user-turn acceptance of the attempt; never accept an " +
			"unaccepted attempt, and write nothing. Under a bearer credential, the session naming itself in actor: a " +
			"cookie caller and another session's attempt are 403 ACCEPT_FORBIDDEN. Answers 200 the attempt and the " +
			"message's stored body, with answered=true for a stored reply, host failure or withdrawal, without changing " +
			"legacy receipt metadata. Freshness and latest-attempt checks do not apply to that existing acceptance. No " +
			"stored acceptance of this attempt by this session is 409 RECOVER_NO_ACCEPTANCE; another accepted attempt " +
			"of this message is 409 ACCEPT_ALREADY_ACCEPTED. The acceptance's original eligibility checks still apply: " +
			"409 ACCEPT_NOT_DIRECT for an indirect message, ACCEPT_NOT_WRITTEN_BY_PERSON for a nonperson author, " +
			"ACCEPT_WRITTEN_BY_AGENT for an agent acting for a person, ACCEPT_NOT_ASIDE_OR_STEER for another delivery " +
			"mode. A missing message or attempt, including an attempt outside 1..2147483647, is 404 MESSAGE_NOT_FOUND.",
		Handler:  s.recoverDelivery,
		Resource: "recover", Kind: kindComputation,
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: acceptedDelivery{}},
		Scope: scopeSession, IDs: v2MessageIDs(),
		NoCommand: "The plugin recovers its own acceptance of a Send after a restart.",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, messageMissingRefusal,
			{Condition: apicode.AcceptNotTheRecipient, Code: apicode.AcceptForbidden},
			{Condition: apicode.AcceptOfIndirectMessage, Code: apicode.AcceptNotDirect},
			{Condition: apicode.AcceptOfMessageNoPersonWrote, Code: apicode.AcceptNotWrittenByPerson},
			{Condition: apicode.AcceptOfAgentWrittenMessage, Code: apicode.AcceptWrittenByAgent},
			{Condition: apicode.AcceptOfOtherMode, Code: apicode.AcceptNotAsideOrSteer},
			{Condition: apicode.AcceptAfterAccept, Code: apicode.AcceptAlreadyAccepted},
			{Condition: apicode.RecoverOfUnacceptedAttempt, Code: apicode.RecoverNoAcceptance}},
	}
})
