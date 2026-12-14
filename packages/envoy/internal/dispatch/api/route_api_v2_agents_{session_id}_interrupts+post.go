package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Auth: authAny,
		Description: "Stop the turn named by turn_id under the same caller rules as sending the session a message. " +
			"Answers 200 with the turn_id and outcome. A stopped answer includes withdrawn, the IDs of the messages " +
			"whose withdrawals are recorded, possibly empty, and interrupt_unanswered, true, where the session " +
			"says its host never answered the stop's interrupt, so the turn may still run: Dispatch passes it on " +
			"from the session's answer for display. A cannot_stop answer includes the session's reason. A " +
			"session with no responder, a timed-out answer or an invalid answer is 409 AGENT_NO_ANSWER with cause " +
			"no_responder, timeout or unreadable, respectively: no_responder when no session listened, so nothing " +
			"stopped, timeout when the session did not answer in time, and unreadable when it answered with a " +
			"frame the route cannot read. On timeout, the turn may still stop, and the live view says so for " +
			"timeout and unreadable alike. While serving, Dispatch " +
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
			"withdrawn lists the messages whose withdrawal is recorded on an attempt to that session, in the order " +
			"the session reported them and without duplicates, so a message two of whose attempts were withdrawn " +
			"is named once. Dispatch skips malformed IDs, unknown messages and messages with no attempt to that " +
			"session. Dispatch also skips an attempt already answered with a reply or a command outcome: it " +
			"records no withdrawal of that attempt and leaves its message out of withdrawn unless a withdrawal " +
			"of another of the message's attempts is recorded. The Stop locks the attempt's row as it reads it, " +
			"the row a session's reply locks while it decides, so of a reply and a Stop the first to commit is " +
			"the Send's outcome. The session's stopped answer may name the attempt of each withdrawal in " +
			"withdrawn_attempts, a list as long as its withdrawn whose i-th entry is the attempt of the i-th " +
			"message: a whole number from 1 to " + strconv.Itoa(contracts.AgentStreamWithdrawnAttemptMax) +
			", or null where the session does not know which attempt " +
			"of that message it withdrew. Any other value of withdrawn_attempts, a list of another length among " +
			"them, makes the answer unreadable, and so does the field on either of the other two outcomes. With " +
			"it, each new withdrawal marks exactly the named attempt, where that attempt is to that session and " +
			"existed when Stop was pressed, and skips any other, so a session that withdrew a restored older " +
			"attempt leaves the message's newer attempt unmarked; one answer may name two attempts of one " +
			"message, and a repeated pair of message and attempt counts once. A null entry marks the newest " +
			"attempt of its message to that session that existed when Stop was pressed, as an answer without " +
			"the field does, and every other entry still marks the attempt it names; an attempt that a null " +
			"entry and a named entry both reach counts once. Without it, as a plugin built before the field " +
			"answers, each new withdrawal marks the newest attempt to that session that existed when Stop was " +
			"pressed, and a repeated message counts once; a Dispatch built before the field reads it as an " +
			"extension and applies that rule. Each new withdrawal appends one quiet message.withdrawn receipt. " +
			"A retry made after " +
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
		OAuthScopes: v2PersonScope,
		Scope:       scopeSession, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.InterruptTurnInvalid, Code: apicode.InterruptInput},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
	}
})
