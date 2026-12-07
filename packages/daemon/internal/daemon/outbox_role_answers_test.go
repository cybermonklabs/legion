package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Every outbox kind that publishes a role message on the daemon's own behalf meets each answer the
// listener's publish route gives as R7 of dispatch://INFRA-8449 reads it: a 200 that stored the
// message and a 202 that kept it end the row delivered; a 5xx, a 504 delivery_failed, a transport
// error, a 408 and a 429 sender_rate_limited send the row again under its own key
// (record.OutboxKey); a 404 that says no live session holds the role and nothing was kept keeps
// the kind's own answer at main and ends no row with an ERROR; and a 409 stream_refused, like
// every other 4xx, is final, and ends the row with exactly one ERROR line.
//
// Each row is a row of the real store, run by the outbox's own drain (RunOnce) through the daemon's
// own publisher (notify.HTTPPublisher) against a listener that answers as the real one writes each
// answer, so a row turns on how the daemon reads the answer's status and body. The 409
// stream_refused body is written as the listener of cybermonklabs/legion#4342 writes it
// (listenerwire.CodeStreamRefused, writeBusUnavailable at c9ac1b17), raw, since main's daemon has
// no name for it.
//
// The test first walks every kind of every lane (record.OutboxLanes, record.LaneKinds), as
// TestEveryOutboxKindIsInExactlyOneLane does, and fails a kind its tables name neither as a role
// publisher nor as not one with the reason: a kind added later fails here until someone decides
// which it is.
func TestEveryOutboxKindThatPublishesARoleMessageEndsOnEachFinalAnswer(t *testing.T) {
	t.Parallel()
	flows := roleFlows()
	publishes := map[record.OutboxKind][]string{}
	for _, flow := range flows {
		publishes[flow.kind] = append(publishes[flow.kind], flow.name)
	}
	onALane := map[record.OutboxKind]bool{}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			onALane[kind] = true
			_, publisher := publishes[kind]
			reason, other := notRolePublishers[kind]
			switch {
			case publisher && other:
				t.Errorf("%s (lane %s) is named both a role publisher (%v) and not one (%s): decide which", kind, lane, publishes[kind], reason)
			case !publisher && !other:
				t.Errorf("%s (lane %s) is named neither a role publisher nor not one: read its executor and add it to roleFlows with its rig, or to notRolePublishers with the reason", kind, lane)
			case other && strings.TrimSpace(reason) == "":
				t.Errorf("%s (lane %s) is named not a role publisher with no reason", kind, lane)
			}
		}
	}
	for kind := range publishes {
		if !onALane[kind] {
			t.Errorf("roleFlows names %s, which no lane runs", kind)
		}
	}
	for kind := range notRolePublishers {
		if !onALane[kind] {
			t.Errorf("notRolePublishers names %s, which no lane runs", kind)
		}
	}

	for _, flow := range flows {
		t.Run(flow.name, func(t *testing.T) {
			t.Parallel()
			for _, answer := range roleAnswers {
				if answer.keptOnly && !flow.keeps {
					// The listener answers 202 only to a publish that asks to keep
					// (roleSend's keep, packages/envoy/cmd/listener/confirmed.go): this kind
					// publishes with keep: false, so no listener answers it kept.
					continue
				}
				t.Run(answer.name, func(t *testing.T) {
					t.Parallel()
					runRoleAnswer(t, flow, answer)
				})
			}
		})
	}
}

// conflictConfirmPublishesNothing is why the second read of a conflicting head is no role
// publisher, though the plan's class table names it: the send site it gives, conflict_notice.go,
// is a role_message row's.
const conflictConfirmPublishesNothing = "reads a conflicting head again on GitHub and applies the answer as a fact (conflictConfirm, conflict_confirm.go:59-124); it publishes nothing. " +
	"The conflict notice, deliverHeld at conflict_notice.go:41, is a role_message row whose payload carries Conflict (roleMessage, outbox.go:2652-2654): the role_message_conflict flow"

// stateEventsPublishNoRoleMessage is why the state lane's kinds are no role publishers.
const stateEventsPublishNoRoleMessage = "publishes the project's state events to notifications.legion.<token>.state (stateEvents, outbox.go:3471), a topic no role holds"

// notRolePublishers is every kind the lanes run that publishes no role message, with the reason,
// read from its executor at main (outbox.run). The publishes of the outbox are publish, publishTo
// and publishKept (outbox.go), and their callers are the flows of roleFlows and the state events.
var notRolePublishers = map[record.OutboxKind]string{
	record.OutboxKindDispatchStatus:           "writes the issue's status on Dispatch (status); it publishes nothing to the listener",
	record.OutboxKindDispatchMessage:          "posts a message on the Dispatch issue (message); it publishes nothing to the listener",
	record.OutboxKindSupervise:                "starts, stops and retires the issue's roles through the runtime and the claim's machine (supervise); a task goes over the claim's own stream, not the listener's publish route",
	record.OutboxKindGateSeed:                 "reads a design gate's approval from Dispatch and applies it as a fact (seedGate)",
	record.OutboxKindPendingBasisSeed:         "reads the ancestor's approval request from Dispatch and applies it as a fact (seedPendingBasis)",
	record.OutboxKindReparentSeed:             "reads a root's new Dispatch parent and applies it as a fact (seedReparent)",
	record.OutboxKindLingerClose:              "closes a lingering tree (linger)",
	record.OutboxKindIssueSuspend:             "suspends the issue's roles (suspendIssue)",
	record.OutboxKindIssueBundle:              "checks the workspace of an idle release (checkIssueWorkspace)",
	record.OutboxKindIssueRelease:             "releases the issue's pod (releaseIssue)",
	record.OutboxKindWorkspaceRemove:          "removes a workspace (removeWorkspace)",
	record.OutboxKindIssueBranch:              "writes the issue's branch on GitHub (issueBranch)",
	record.OutboxKindTaskBranch:               "writes a task's branch on GitHub (taskBranch)",
	record.OutboxKindCheckWake:                "wakes the production check's role through its claim (checkWake)",
	record.OutboxKindCheckLook:                "starts a look of the production check through its claim (checkLook)",
	record.OutboxKindCheckBound:               "ends a look of the production check at its bound (checkBound)",
	record.OutboxKindRetroBound:               "ends a retro nobody reported (retroBound)",
	record.OutboxKindGatedStepsPublish:        "writes the deployment's gated steps on the Dispatch project (publishGatedSteps)",
	record.OutboxKindProjectControllerPublish: "writes the project's controller on Dispatch (publishProjectController)",
	record.OutboxKindDesignGatesPublish:       "writes the issue's design-gate documents on Dispatch (publishDesignGates)",
	record.OutboxKindRoleHoldersPublish:       "writes the issue's role holders on Dispatch (publishRoleHolders)",
	record.OutboxKindCloseWaitPublish:         "writes what the issue's close waits for on Dispatch (closeWaitPublish)",
	record.OutboxKindClaimRelease:             "releases the issue's Dispatch claim (releaseClaim)",
	record.OutboxKindMergeQueueRead:           "reads a pull request on GitHub once it left the merge queue and applies the read (mergeQueueRead, merge_queue_removal.go); the message it can lead to is a merge_queue_removal row",
	record.OutboxKindConflictConfirm:          conflictConfirmPublishesNothing,
	record.OutboxKindDesignChanges:            "reads Dispatch for what changed in an approved design and queues the starts that tell it (designChanges)",
	record.OutboxKindCloseRead:                "reads the checks and children of an issue for the judge of its close (closeRead)",
	record.OutboxKindMergeRead:                "reads whether a closed issue's work merged and applies it as a fact (mergeRead)",
	record.OutboxKindStepRecord:               "writes a step's record on Dispatch (publishStepRecord)",
	record.OutboxKindPlanRecord:               "writes a run's plan on Dispatch (publishPlanRecord)",
	record.OutboxKindStateChange:              stateEventsPublishNoRoleMessage,
	record.OutboxKindStateAdmission:           stateEventsPublishNoRoleMessage,
	record.OutboxKindStateBoot:                stateEventsPublishNoRoleMessage,
}

// answerEnd is what an answer of the listener's publish route does to a role row (runRoleAnswer
// holds each).
type answerEnd int

const (
	// endsDelivered: the row ends at the answer, logs no ERROR line and is not sent again.
	endsDelivered answerEnd = iota
	// sentAgain: the row stays queued and its next attempt publishes again under its own key.
	// The ERROR lines it may log are settle's own line for each failed attempt ("outbox row
	// failed"), and no other.
	sentAgain
	// waitsForAHolder: main's wait for the role's next holder; the row stays queued, its next
	// attempt publishes again under its own key, and it logs no ERROR line.
	waitsForAHolder
	// endsUndelivered: main's end of the row for a role no live session holds, at Info; the row
	// ends at the answer, logs no ERROR line and is not sent again.
	endsUndelivered
	// endsWithOneError: the row ends at the answer and is not sent again, with exactly one ERROR
	// line in all it logs.
	endsWithOneError
)

func (e answerEnd) String() string {
	switch e {
	case endsDelivered:
		return "ends delivered"
	case sentAgain:
		return "is sent again under its own key"
	case waitsForAHolder:
		return "waits for the role's next holder, sent again under its own key with no ERROR"
	case endsUndelivered:
		return "ends undelivered at Info with no ERROR"
	case endsWithOneError:
		return "ends with exactly one ERROR line"
	}
	return fmt.Sprintf("answerEnd(%d)", int(e))
}

// The reasons of a 404 that says no live session holds the role and nothing was kept
// (listenerwire.RoleRefusal, roleHolderRefusal in packages/envoy/cmd/listener/role_holder.go):
// a role no claim holds, a claim whose holder is gone, and one whose holder is only unresponsive,
// which the listener writes as holder_lapsed with holder_state unresponsive.
const (
	noHolderUnclaimed    = "unclaimed"
	noHolderLapsed       = "holder_lapsed"
	noHolderUnresponsive = "holder_unresponsive"
)

// roleAnswer is one answer of the listener's publish route. body writes the answer for a publish
// that asked to keep (keep) to role; reset answers nothing and resets the connection instead. end
// is what every role row does with it, but where noHolder names the reason of a 404 that keeps
// nothing: then the end is the flow's own answer at main (roleFlow.noHolder). A final answer's one
// ERROR line names its status where namesStatus is set, and each of names.
type roleAnswer struct {
	name        string
	status      int
	contentType string
	header      map[string]string
	body        func(keep bool, role string) string
	reset       bool
	keptOnly    bool
	end         answerEnd
	noHolder    string
	namesStatus bool
	names       []string
}

// noSourceSessionNotKept is the clause the listener adds to its 404 for a publish that asked to
// keep and names no source session, as no daemon publish names one (noSourceSessionNotKept,
// packages/envoy/cmd/listener/confirmed.go, refuseRoleNoSourceSession).
const noSourceSessionNotKept = "; nothing was kept, because the publish names no source_session: " +
	"a kept copy that no session took within its hour would expire with no notice to its sender"

// noHolderBody is the listener's 404 for role with no live holder (roleHolderRefusal): reason, and
// for a lapsed claim its former holder in state.
func noHolderBody(keep bool, role, reason, state string) string {
	answer := map[string]any{"reason": reason}
	switch reason {
	case noHolderUnclaimed:
		answer["error"] = "no holder for role " + role
	default:
		answer["error"] = "role " + role + " holder ses-former lapsed; claim retained (last seen 1)"
		answer["holder"], answer["holder_state"], answer["last_seen"], answer["claim_released"] = "ses-former", state, 1, false
	}
	if keep {
		answer["error"] = answer["error"].(string) + noSourceSessionNotKept
	}
	encoded, _ := json.Marshal(answer)
	return string(encoded)
}

// jsonBody is a body that is the same for every publish.
func jsonBody(body string) func(bool, string) string {
	return func(bool, string) string { return body }
}

// streamRefusedBody is the 409 the listener of cybermonklabs/legion#4342 answers a publish whose
// message the stream refuses however often it is sent (writeBusUnavailable and
// streamRefusedPrefix, packages/envoy/cmd/listener/api.go at c9ac1b17), under the code
// listenerwire.CodeStreamRefused, which main does not declare.
const streamRefusedBody = `{"code":"stream_refused","error":"envoy: the message bus stream refused the message, and refuses it however often it is sent: ` +
	`bus: the stream did not acknowledge storing the forward: nats: invalid operation on sealed stream"}`

// roleAnswers is the listener's answers in the order of R7's table.
var roleAnswers = []roleAnswer{
	{name: "200_stored", status: http.StatusOK, end: endsDelivered},
	{name: "202_kept", status: http.StatusAccepted, keptOnly: true, end: endsDelivered,
		body: jsonBody(`{"event_id":"evt-kept","kept":true,"kept_reason":"unclaimed"}`)},

	{name: "500", status: http.StatusInternalServerError, end: sentAgain,
		body: jsonBody(`{"error":"envoy: the claim record of role legion-legion-208 is unreadable: unexpected end of JSON input"}`)},
	{name: "502", status: http.StatusBadGateway, end: sentAgain, contentType: "text/html",
		body: jsonBody("<html><head><title>502 Bad Gateway</title></head><body>502 Bad Gateway</body></html>")},
	{name: "503", status: http.StatusServiceUnavailable, end: sentAgain, header: map[string]string{"Retry-After": "1"},
		body: jsonBody(`{"error":"envoy: the message bus did not answer the publish in time"}`)},
	{name: "504_delivery_failed", status: http.StatusGatewayTimeout, end: sentAgain,
		body: jsonBody(`{"error":"the role's holder was not reached","reason":"delivery_failed","event_id":"evt-1","dedupe_key":"","holder":"","attempts":1}`)},
	{name: "transport_reset", reset: true, end: sentAgain},
	{name: "408", status: http.StatusRequestTimeout, end: sentAgain, body: jsonBody(`{"error":"request timeout"}`)},
	{name: "429_sender_rate_limited", status: http.StatusTooManyRequests, end: sentAgain, header: map[string]string{"Retry-After": "2"},
		body: jsonBody(`{"error":"Your sending is rate limited. This message was not sent. This listener lets one session send 60 messages a minute and 20 at once. You can send it again after 2 seconds.",` +
			`"reason":"sender_rate_limited","retry_after_seconds":2,"messages_per_minute":60,"burst":20}`)},

	{name: "404_unclaimed", status: http.StatusNotFound, noHolder: noHolderUnclaimed,
		body: func(keep bool, role string) string { return noHolderBody(keep, role, noHolderUnclaimed, "") }},
	{name: "404_holder_lapsed", status: http.StatusNotFound, noHolder: noHolderLapsed,
		body: func(keep bool, role string) string { return noHolderBody(keep, role, noHolderLapsed, "gone") }},
	{name: "404_holder_unresponsive", status: http.StatusNotFound, noHolder: noHolderUnresponsive,
		body: func(keep bool, role string) string {
			return noHolderBody(keep, role, noHolderLapsed, notify.StateUnresponsive)
		}},

	{name: "409_stream_refused", status: http.StatusConflict, end: endsWithOneError, body: jsonBody(streamRefusedBody)},

	{name: "400", status: http.StatusBadRequest, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"message is required","expected":["message"]}`)},
	{name: "401_broker_token_not_active", status: http.StatusUnauthorized, end: endsWithOneError, namesStatus: true, names: []string{"BROKER_TOKEN_NOT_ACTIVE"},
		body: jsonBody(`{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)},
	{name: "403_capability", status: http.StatusForbidden, end: endsWithOneError, namesStatus: true, names: []string{"capability"},
		body: jsonBody(`{"error":"the role's holder does not advertise the delivery mode","reason":"capability","holder":"ses-holder"}`)},
	{name: "403_publish_denied", status: http.StatusForbidden, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to \"notifications.agent.ses-holder\""}`)},
	{name: "404_no_holder_reason", status: http.StatusNotFound, end: endsWithOneError, namesStatus: true, names: []string{"no_holder"},
		body: jsonBody(`{"error":"no holder","reason":"no_holder"}`)},
	{name: "409_key_conflict", status: http.StatusConflict, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"the key names another role's withdrawn forward; use a new key for a different message"}`)},
	{name: "409_maybe_stored", status: http.StatusConflict, end: endsWithOneError, namesStatus: true, names: []string{"maybe_stored"},
		body: jsonBody(`{"code":"maybe_stored","error":"envoy: a conflict that is not the stream's refusal"}`)},
	{name: "413", status: http.StatusRequestEntityTooLarge, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"bus: the message is larger than the message bus takes"}`)},
	{name: "421", status: http.StatusMisdirectedRequest, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"request Host \"listener.internal.example\" is not a host this listener serves; an unauthenticated listener serves loopback and the names in ENVOY_ALLOWED_HOSTS"}`)},
	{name: "422", status: http.StatusUnprocessableEntity, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"unprocessable entity"}`)},
	{name: "429_token_check", status: http.StatusTooManyRequests, end: endsWithOneError, namesStatus: true, header: map[string]string{"Retry-After": "60"},
		body: jsonBody(`{"error":"too many access tokens checked from this address"}`)},
	{name: "403_not_json", status: http.StatusForbidden, end: endsWithOneError, namesStatus: true, contentType: "text/html",
		body: jsonBody("<html><head><title>403 Forbidden</title></head><body>403 Forbidden</body></html>")},
}

// roleRig is one flow's outbox over a database of its own, as the daemon runs it: the runner, its
// pool, the topic the flow publishes to, and the session a 200 names as the holder the listener
// stored the message for.
type roleRig struct {
	runner *outbox
	pool   *store.Pool
	topic  string
	holder string
}

// roleFlow is one way the outbox sends a role message: the kind, the send site at main, whether it
// publishes with keep, main's own answer to each 404 that keeps nothing (noHolder), and its rig,
// which builds the outbox over notices and log and answers the row's issue and payload.
type roleFlow struct {
	name     string
	kind     record.OutboxKind
	send     string
	keeps    bool
	noHolder map[string]answerEnd
	rig      func(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload)
}

// waitsOnEveryNoHolder is the answer at main of a flow that holds its row for the role's next
// holder on each 404 that keeps nothing.
var waitsOnEveryNoHolder = map[string]answerEnd{
	noHolderUnclaimed: waitsForAHolder, noHolderLapsed: waitsForAHolder, noHolderUnresponsive: waitsForAHolder,
}

// roleFlows is every send of a role message the outbox makes at main, ten flows over nine kinds:
// role_message sends twice, the plain message and the conflict notice its payload's Conflict
// turns it into.
func roleFlows() []roleFlow {
	return []roleFlow{
		{
			name: "notice", kind: record.OutboxKindNotice,
			send: "deliverNotice's publishTo (outbox.go:2595) and its answers (noticeAnswered); a 504 receipt_timeout's re-hold is reholdNotice (notice_exceptions.go:338)",
			// noticeAnswered: ErrNoHolder holds the row for an architect that can hold its role
			// again (errNoticeWaits), ErrHolderUnresponsive is a wait (notice_exceptions.go:242-275).
			noHolder: waitsOnEveryNoHolder,
			rig:      noticeFlowRig,
		},
		{
			name: "role_message", kind: record.OutboxKindRoleMessage,
			send: "roleMessage's publish (outbox.go:2675)",
			// roleMessage: ErrNoHolder ends the row at Info (outbox.go:2696-2699), unless a pause
			// stopped the role, which this row's is not; ErrHolderUnresponsive waits
			// (outbox.go:2676-2682).
			noHolder: map[string]answerEnd{noHolderUnclaimed: endsUndelivered, noHolderLapsed: endsUndelivered, noHolderUnresponsive: waitsForAHolder},
			rig:      roleMessageFlowRig,
		},
		{
			name: "role_message_conflict", kind: record.OutboxKindRoleMessage,
			send: "conflictRoleMessage's deliverHeld (conflict_notice.go:41, publishTo at merge_queue_removal.go:314)",
			// deliverHeld waits on ErrNoHolder and on ErrHolderUnresponsive
			// (merge_queue_removal.go:329-332).
			noHolder: waitsOnEveryNoHolder,
			rig:      conflictNoticeFlowRig,
		},
		{
			name: "phase_ended", kind: record.OutboxKindPhaseEnded, keeps: true,
			send: "phaseEnded's publishKeptToRole (outbox.go:2802, publishKept at kept_role_message.go:205)",
			// publishKeptToRole waits on both (kept_role_message.go:212-213).
			noHolder: waitsOnEveryNoHolder,
			rig:      phaseEndedFlowRig,
		},
		{
			name: "hook_prompt", kind: record.OutboxKindHookPrompt, keeps: true,
			send:     "hookPrompt's publishKeptToRole (outbox.go:2921, publishKept at kept_role_message.go:205)",
			noHolder: waitsOnEveryNoHolder,
			rig:      hookPromptFlowRig,
		},
		{
			name: "cap_prompt", kind: record.OutboxKindCapPrompt, keeps: true,
			send:     "capPrompt's publishKeptToRole (outbox.go:2955, publishKept at kept_role_message.go:205)",
			noHolder: waitsOnEveryNoHolder,
			rig:      capPromptFlowRig,
		},
		{
			name: "update_ask", kind: record.OutboxKindUpdateAsk,
			send: "updateAsk's publishToRole (outbox.go:3039, publish at outbox.go:3095)",
			// publishToRole ends the row at Info on ErrNoHolder, the sweep asking the claim again
			// (outbox.go:3094-3099); ErrHolderUnresponsive is not ErrNoHolder, so updateAsk returns
			// it as a failed publish (outbox.go:3049-3050) and settle retries the row, logging
			// "outbox row failed" at each attempt (outbox.go:558-560).
			noHolder: map[string]answerEnd{noHolderUnclaimed: endsUndelivered, noHolderLapsed: endsUndelivered, noHolderUnresponsive: sentAgain},
			rig:      updateAskFlowRig,
		},
		{
			name: "controller_notice", kind: record.OutboxKindControllerNotice,
			send: "controllerNotice's publish (outbox.go:3225)",
			// controllerNotice waits on both (outbox.go:3227-3228).
			noHolder: waitsOnEveryNoHolder,
			rig:      controllerNoticeFlowRig,
		},
		{
			name: "merge_queue_removal", kind: record.OutboxKindMergeQueueRemoval,
			send:     "mergeQueueRemoval's deliverHeld (merge_queue_removal.go:159, publishTo at :314)",
			noHolder: waitsOnEveryNoHolder,
			rig:      mergeQueueRemovalFlowRig,
		},
		{
			name: "merge_forward", kind: record.OutboxKindMergeForward,
			send:     "mergeForwardMessage's deliverHeld (merge_forward.go:98, publishTo at merge_queue_removal.go:314)",
			noHolder: waitsOnEveryNoHolder,
			rig:      mergeForwardFlowRig,
		},
	}
}

// noticeFlowRig is an architect's notice on LEGION-2, a child of LEGION-1, whose architect claim
// works under session ses_live (TestANoticeTheHolderRefusesFinishesUndelivered's rig).
func noticeFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: notices, supervisor: sup, project: "legion", now: time.Now}
	return roleRig{runner: runner, pool: pool, topic: architectTopic(t, "LEGION-1"), holder: "ses_live"},
		"LEGION-2", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}
}

// roleMessageFlowRig is a plain role message to LEGION-208's implementer, a role this daemon
// supervises no claim of, so nothing but the publish decides the row.
func roleMessageFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Implementing, "in_progress", notices, log)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-implementer"},
		"LEGION-208", record.RoleMessage{Role: string(token), Body: "CI settled at head sha-1"}
}

// conflictNoticeFlowRig is the conflict notice of LEGION-208's pull request #86, confirmed
// conflicting at sha-1 while the issue stands in testing, to its tester, whose launch is up and
// ready on session ses-tester: the row and the record the workflow writes for it
// (tellConfirmedConflict).
func conflictNoticeFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, sup, pool := runnerIn(t, phase.Testing, "testing", notices, log)
	token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208",
		HeadSHA: "sha-1", HeadUpdatedAt: time.Now(), Failing: []string{}, CheckRuns: []record.AttemptRun{}, Base: "main", ConflictingHead: "sha-1",
		ConflictNotice: &record.ConflictNoticeState{Head: "sha-1", Generation: 1, Phase: phase.Testing, Owner: token}}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		t.Fatalf("seed the conflicting pull request: %v", err)
	}
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-tester"},
		"LEGION-208", record.RoleMessage{Role: string(token), Body: record.ConflictNotice(&pr),
			Conflict: &record.ConflictDelivery{Generation: 1, Phase: phase.Testing, Repo: "acme/widgets", Number: 86, Head: "sha-1"}}
}

// phaseEndedFlowRig is the phase-ended message the admission pass queues for LEGION-208's tester
// (endedByTheWait), a role this daemon supervises no claim of.
func phaseEndedFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Testing, "testing", notices, log)
	token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-tester"}, "LEGION-208", endedByTheWait
}

// hookPromptFlowRig is the prompt of a hook that fired on LEGION-208's move back to implementing
// (firedHook), to its implementer, a role this daemon supervises no claim of (hookRunner's rig).
func hookPromptFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Implementing, "in_progress", notices, log)
	holdSlot(t, pool, "LEGION-208")
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-implementer"}, "LEGION-208", firedHook
}

// capPromptFlowRig is the review round cap's prompt to LEGION-208's reviewer, a role this daemon
// supervises no claim of.
func capPromptFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Reviewing, "reviewing", notices, log)
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-reviewer"}, "LEGION-208",
		record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: "The review round cap is reached: list every finding still open, agreed with the task's other agents."}
}

// updateAskFlowRig is an update round's ask (askedRound) to LEGION-208's tester, whose claim
// records that round (askRunner's claim).
func updateAskFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, sup, pool := runnerIn(t, phase.Testing, "testing", notices, log)
	token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleTester, State: supervise.StateQueued, UpdateRound: askedRound}, ""); err != nil {
		t.Fatalf("create the tester's claim: %v", err)
	}
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-tester"}, "LEGION-208",
		record.UpdateAsk{Role: claim.RoleTester, Round: askedRound, Pod: askedPod, Text: askedText}
}

// controllerNoticeFlowRig is a controller notice of LEGION-208, for a project whose registered
// controller session ses_controller the listener names as the controller role's live holder.
func controllerNoticeFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Planning, "in_progress", notices, log)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	return roleRig{runner: runner, pool: pool, topic: controllerRoleTopic, holder: "ses_controller"}, "LEGION-208",
		record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}
}

// mergeQueueRemovalFlowRig is the message that tells LEGION-208's merger its pull request #86 left
// the merge queue at sha-1, the issue standing in merging and its merger's launch up and ready on
// session ses-merger.
func mergeQueueRemovalFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, sup, pool := runnerIn(t, phase.Merging, "in_progress", notices, log)
	seedOpenPullRequest(t, runner, pool, nil)
	token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleMerger)
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-merger"}, "LEGION-208",
		record.MergeQueueRemoval{Number: 86, Head: "sha-1"}
}

// mergeForwardFlowRig is the ask of a merge forward of sha-1 to LEGION-208's implementer, the
// issue standing in testing, its pull request #86 recording the ask, and the implementer's launch
// up and ready on session ses-implementer (mergeForwardRunner's rig).
func mergeForwardFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, sup, pool := runnerIn(t, phase.Testing, "testing", notices, log)
	seedOpenPullRequest(t, runner, pool, &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing, Why: record.ConflictCheckNotGreen, AskedAt: time.Now()})
	token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleImplementer)
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-implementer"}, "LEGION-208",
		record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
			Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}
}

// seedOpenPullRequest records LEGION-208's pull request #86 open at sha-1 on main, with asked as
// the merge forward it holds.
func seedOpenPullRequest(t *testing.T, runner *outbox, pool *store.Pool, asked *record.MergeForward) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: time.Now(), Failing: []string{},
			CheckRuns: []record.AttemptRun{}, Base: "main", MergeForward: asked})
	}); err != nil {
		t.Fatalf("seed the pull request: %v", err)
	}
}

// answeredPublish is one publish the answering listener took: its topic, its idempotency key and
// whether it asked to keep.
type answeredPublish struct {
	topic, key string
	keep       bool
}

// answeringListener is the Envoy listener as one answer meets every publish: it records each
// publish and answers it with answer, and it answers a role lookup (GET /v1/roles/<role>) with
// holder live, which a controller notice reads before it publishes (controllerHolds). A request
// to any other route is stray.
type answeringListener struct {
	answer roleAnswer
	holder string

	mu        sync.Mutex
	publishes []answeredPublish
	stray     []string
}

func (l *answeringListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"holder":%q,"holder_state":"live"}`, l.heldBy())
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		l.strayRequest(r.Method + " " + r.URL.Path)
		http.NotFound(w, r)
		return
	}
	var request listenerwire.PublishRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		l.strayRequest("a publish whose body does not decode: " + err.Error())
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	keep := request.Keep != nil && *request.Keep
	l.mu.Lock()
	l.publishes = append(l.publishes, answeredPublish{topic: request.Topic, key: request.DedupeKey, keep: keep})
	l.mu.Unlock()
	if l.answer.reset {
		resetConnection(w)
		return
	}
	contentType := l.answer.contentType
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	for name, value := range l.answer.header {
		w.Header().Set(name, value)
	}
	body := fmt.Sprintf(`{"event_id":"evt-1","topic":%q,"dedupe_key":%q,"holder":%q,"holder_state":"live"}`, request.Topic, request.DedupeKey, l.heldBy())
	if l.answer.body != nil {
		body = l.answer.body(keep, strings.TrimPrefix(request.Topic, notify.RoleTopicPrefix))
	}
	w.WriteHeader(l.answer.status)
	_, _ = io.WriteString(w, body)
}

func (l *answeringListener) strayRequest(what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stray = append(l.stray, what)
}

// heldBy is the session the listener names as the role's holder.
func (l *answeringListener) heldBy() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holder
}

func (l *answeringListener) answered() ([]answeredPublish, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.publishes), slices.Clone(l.stray)
}

// resetConnection answers a request it has read with no answer at all: it takes the connection
// and resets it, so the daemon's request fails as a transport error, with no status.
func resetConnection(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
	_ = conn.Close()
}

// runRoleAnswer runs one row of flow against a listener that answers it with answer, twice: the
// first drain is the row's first attempt, and the second, two minutes later, past the backoff of
// that attempt, is the attempt a row that is sent again makes. It then holds the row to the end
// the answer gives it. It is the body of each row's subtest, not a helper: a failure names the
// line of the assertion that failed.
func runRoleAnswer(t *testing.T, flow roleFlow, answer roleAnswer) {
	end := answer.end
	if answer.noHolder != "" {
		var known bool
		if end, known = flow.noHolder[answer.noHolder]; !known {
			t.Fatalf("the flow names no answer of its own at main for the 404 %s", answer.noHolder)
		}
	}
	listener := &answeringListener{answer: answer}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	logs := &syncBuffer{}
	// The publisher sends on the server's own transport, whose connections no other test's server
	// closes (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
	rig, issue, payload := flow.rig(t, notify.NewWithTransport(server.URL, server.Client().Transport), jsonLogger(logs))
	listener.mu.Lock()
	listener.holder = rig.holder
	listener.mu.Unlock()
	var id int64
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = rig.runner.records.EnqueueID(ctx, tx, mustOutboxRow(t, issue, payload, time.Now().Add(-time.Minute)))
		return err
	}); err != nil {
		t.Fatalf("enqueue the %s row: %v", flow.kind, err)
	}
	key := record.OutboxKey(id)

	drainAt(t, rig.runner, 0, "the row's first attempt")
	first, _ := listener.answered()
	queuedAfterFirst := outboxRowStands(t, rig.pool, id)
	drainAt(t, rig.runner, 2*time.Minute, "the row's attempt after its backoff")
	publishes, stray := listener.answered()
	queuedAfterSecond := outboxRowStands(t, rig.pool, id)
	errorLines := loggedLines(t, logs.String(), `"level":"ERROR"`)

	if len(stray) != 0 {
		t.Errorf("the listener was sent %q, which no row of %s sends", stray, flow.kind)
	}
	if len(first) != 1 {
		t.Fatalf("the row's first attempt made %d publishes (%+v), want one: the rig does not reach the send (%s)", len(first), first, flow.send)
	}
	for i, published := range publishes {
		if published.topic != rig.topic || published.key != key || published.keep != flow.keeps {
			t.Errorf("publish %d went to %s under key %q with keep %t, want %s under the row's own key %q with keep %t",
				i+1, published.topic, published.key, published.keep, rig.topic, key, flow.keeps)
		}
	}
	want := fmt.Sprintf("the answer %s %s", answer.name, end)
	switch end {
	case endsDelivered, endsUndelivered:
		if queuedAfterFirst {
			t.Errorf("%s: the row is still queued after the answer, want it ended", want)
		}
		if len(publishes) != 1 {
			t.Errorf("%s: the row was published %d times, want once", want, len(publishes))
		}
		if len(errorLines) != 0 {
			t.Errorf("%s: ERROR lines %v, want none", want, errorLines)
		}
	case sentAgain, waitsForAHolder:
		if !queuedAfterFirst || !queuedAfterSecond {
			t.Errorf("%s: the row is queued after the first attempt %t and after the second %t, want it queued after both", want, queuedAfterFirst, queuedAfterSecond)
		}
		if len(publishes) != 2 {
			t.Errorf("%s: the row was published %d times over two attempts, want twice, both under %q", want, len(publishes), key)
		}
		// settle logs each failed attempt that is no wait at ERROR (outbox.go:558-560), and R7
		// asks nothing of that line; a wait logs none.
		allowed := `none but settle's "outbox row failed" for each failed attempt`
		if end == waitsForAHolder {
			allowed = "none"
		}
		for _, line := range errorLines {
			if end == waitsForAHolder || line["msg"] != "outbox row failed" {
				t.Errorf("%s: ERROR line %v, want %s", want, line, allowed)
			}
		}
	case endsWithOneError:
		if queuedAfterFirst {
			t.Errorf("%s: the row is still queued after the answer (and queued after the next attempt: %t), want it ended: the answer is final", want, queuedAfterSecond)
		}
		if len(publishes) != 1 {
			t.Errorf("%s: the row was published %d times, want once: the answer is final, and sending it again changes nothing", want, len(publishes))
		}
		if len(errorLines) != 1 {
			t.Errorf("%s: ERROR lines %v, want exactly one", want, errorLines)
			return
		}
		if answer.namesStatus && !lineNames(errorLines[0], regexp.MustCompile(`\b`+strconv.Itoa(answer.status)+`\b`)) {
			t.Errorf("%s: the ERROR line %v does not name the status %d", want, errorLines[0], answer.status)
		}
		for _, name := range answer.names {
			if !lineNames(errorLines[0], regexp.MustCompile(regexp.QuoteMeta(name))) {
				t.Errorf("%s: the ERROR line %v does not name the code %q", want, errorLines[0], name)
			}
		}
	}
}

// lineNames says whether a value of line, a decoded JSON log line, matches pattern. The line's
// time is left out: its digits name no answer.
func lineNames(line map[string]any, pattern *regexp.Regexp) bool {
	for field, value := range line {
		if field != "time" && pattern.MatchString(fmt.Sprint(value)) {
			return true
		}
	}
	return false
}

// outboxRowStands says whether the outbox still holds row id. A finished row is deleted
// (record.Postgres.FinishOutbox).
func outboxRowStands(t *testing.T, pool *store.Pool, id int64) bool {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where id = $1", id).Scan(&rows); err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return rows == 1
}
