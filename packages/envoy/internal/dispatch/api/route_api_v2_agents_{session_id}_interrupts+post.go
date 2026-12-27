package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerRecordsWithdrawals},
		Method:     http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Auth: authAny,
		Sight: sightFiltered,
		Description: "Stop the turn named by turn_id under the same credential rules as sending the session a message, " +
			"with current session-content access required before requesting a stop and before returning its answer. " +
			"A hidden session answers as no responder. An access check that cannot complete is 500 INTERNAL, the same " +
			"for every session ID, and does not establish whether the turn stopped. " +
			"An admitted stop still records withdrawals if access changes before its answer. " +
			"Answers 200 with the turn_id and outcome. A stopped answer includes withdrawn, the IDs of the recorded " +
			"withdrawals, possibly empty. A cannot_stop answer includes the session's reason. A session with no " +
			"responder, a timed-out answer or an invalid answer is 409 AGENT_NO_ANSWER with cause no_responder, " +
			"timeout or unreadable, respectively. An actual absent responder means nothing stopped; an answer masked " +
			"by an access change does not establish that. A timeout means the session did not answer in time, and " +
			"unreadable means it answered with a frame the route cannot read. On timeout, the turn may still stop, " +
			"and the live view says so for timeout and unreadable alike. While serving, Dispatch " +
			"accepts valid late answers for up to one minute after the timeout, without changing the HTTP answer, " +
			"and records their withdrawals. Shutdown cancels late collection and recording. An unconfigured or " +
			"failed relay is 503 STREAM_UNAVAILABLE." +
			"\n\n" +
			"The route requires a session UUID and the turn_id from the live view. Dispatch sends the stop " +
			"request for that turn on the session's core NATS control subject. It waits up to " +
			countInWords(wholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			" for a reply on a subject scoped to that session, even if an unkeyed client disconnects. A stop " +
			"that Dispatch admitted keeps that reply window during a graceful shutdown. Stop and replay do not " +
			"wait for the NATS connection lock or for the cleanup of the reply subscription past their own " +
			"deadlines.\n\n" +
			"withdrawn lists the attempts to that session whose withdrawal is recorded, in the order the session " +
			"reported them and without duplicates. Dispatch skips malformed IDs, unknown messages and messages " +
			"with no attempt to that session. Each new withdrawal marks the newest attempt to that session that " +
			"existed when Stop was pressed, and appends one quiet message.withdrawn receipt. A retry made after " +
			"the press stays unmarked, for an answer in time and for a late one. The press time is the " +
			"database's clock, which Dispatch reads beside the Stop request: the Stop does not wait for that " +
			"read. When a stopped answer names a withdrawal and that read fails or does not end by the Stop's " +
			"answer deadline of " +
			countInWords(wholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			", Dispatch answers 500 and records no withdrawal; for a late reply it records nothing and logs " +
			"record_error. Dispatch commits these writes before it answers " +
			"200, also during a graceful shutdown. The receipt reaches the browser feed, and Dispatch does not " +
			"send it to Envoy. An attempt marked earlier is still in the answer and gets no new write.\n\n" +
			"nothing_to_stop changes nothing. 409 AGENT_NO_ANSWER does not cause a keyed retry. Dispatch cannot " +
			"recall a publish that is already in progress. Dispatch skips late collection if shutdown already " +
			"started. Shutdown cancels the late wait, a late withdrawal write and the registry lookup for a late " +
			"reply. Blocked stop transport calls do not count toward the shutdown drain. The withdrawal write " +
			"has its own deadline, and Dispatch logs late replies apart from the HTTP result.",
		Handler:  s.createAgentInterrupt,
		Resource: "interrupts", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: agentInterruptInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: agentInterruptResponse{},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		AuthorizeStoredAnswer: s.authorizeStoredInterrupt,
		OAuthScopes:           v2PersonScope,
		Scope:                 scopeSession, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.InterruptTurnInvalid, Code: apicode.InterruptInput},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
	}
})
