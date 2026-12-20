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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Every outbox kind that publishes a role message on the daemon's own behalf meets each answer the
// listener's publish route gives: a 200 that stored the message and a 202 that kept it end the row
// delivered; a 5xx, a 504 delivery_failed, a transport error, a 408, any 429 (no earlier than its
// Retry-After floor) and a complete coded 401 BROKER_TOKEN_NOT_ACTIVE whose exact presentation the
// broker token transport invalidated send the row again under its own key (record.OutboxKey, and
// for an update ask the claim's and row's record.UpdateAskKey); a 404 that says no live session
// holds the role and nothing was kept keeps the kind's own answer and ends no row with an ERROR;
// and a 409 stream_refused, like every other 4xx (including a fixed-bearer or absent-credential
// coded 401), is final and ends the row with exactly one ERROR line (and, for hook_prompt, also
// queues its undelivered issue message, but for a message the listener refuses for itself, a 400
// or a 413 with its own error, notify.ErrMessageRefused, which ends with that one line and no
// follow-up of any kind).
//
// Each row is a row of the real store, run by the outbox's own drain (RunOnce) through the daemon's
// own publisher (notify.HTTPPublisher) against a listener that answers as the real one writes each
// answer, so a row turns on how the daemon reads the answer's status and body. The 409
// stream_refused body uses listenerwire.CodeStreamRefused; only a listener that tells the stream's
// refusal apart gives that answer.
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
	// A kind that publishes to one role waits for that role (record.OutboxKind.WaitsForRole), and
	// its message refused for itself ends by that rule (messageRefused), so the two lists agree: a
	// kind that later starts to publish to a role fails here until it is a role publisher.
	for kind := range onALane {
		if _, other := notRolePublishers[kind]; other == kind.WaitsForRole() {
			t.Errorf("%s waits for a role %t, but notRolePublishers names it %t: notRolePublishers names exactly the kinds that wait for no role", kind, kind.WaitsForRole(), other)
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
	t.Run("broker_mode_401_broker_token_not_active", func(t *testing.T) {
		t.Parallel()
		runBrokerModeInactiveTokenRow(t)
	})
	t.Run("fixed_bearer_401_broker_token_not_active", func(t *testing.T) {
		t.Parallel()
		runFixedBearerInactiveTokenRow(t)
	})
	t.Run("429_retry_after_timing", func(t *testing.T) {
		t.Parallel()
		run429RetryAfterTimingRows(t)
	})
	t.Run("kept_role_floor_local_ends", func(t *testing.T) {
		t.Parallel()
		runKeptRoleSendFloorEnds(t)
	})
	t.Run("drop_while_429_in_flight", func(t *testing.T) {
		t.Parallel()
		runDroppedInFlightNoticeFloor(t)
	})
	t.Run("floored_stopped_by_and_clear_generation", func(t *testing.T) {
		t.Parallel()
		runFlooredTerminalNoticeCases(t)
	})
	t.Run("surviving_kept_claims_sibling_hands_over", func(t *testing.T) {
		t.Parallel()
		runSurvivingKeptClaimsSibling(t)
	})
	t.Run("stale_lease_ended_notice_changes_nothing", func(t *testing.T) {
		t.Parallel()
		runStaleLeaseEndedNoticeChangesNothing(t)
	})
	t.Run("stale_lease_notice_settlements_change_nothing", func(t *testing.T) {
		t.Parallel()
		runStaleLeaseNoticeSettlements(t)
	})
	t.Run("stale_lease_receipt_timeout_rehold_changes_nothing", func(t *testing.T) {
		t.Parallel()
		runStaleLeaseReceiptTimeoutRehold(t)
	})
}

// conflictConfirmPublishesNothing is why the second read of a conflicting head is no role
// publisher: conflictRoleMessage publishes the notice through a role_message row.
const conflictConfirmPublishesNothing = "reads a conflicting head again on GitHub and applies the answer as a fact (conflictConfirm); it publishes nothing. " +
	"The conflict notice, conflictRoleMessage's deliverHeld, is a role_message row whose payload carries Conflict (roleMessage): the role_message_conflict flow"

// stateEventsPublishNoRoleMessage is why the state lane's kinds are no role publishers.
const stateEventsPublishNoRoleMessage = "publishes the project's state events to notifications.legion.<token>.state (stateEvents), a topic no role holds"

// notRolePublishers is every kind the lanes run that publishes no role message, with the reason,
// read from its executor (outbox.run). The publishes of the outbox are publish, publishTo and
// publishKept (outbox.go), and their callers are the flows of roleFlows and the state events.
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
	record.OutboxKindPullRequestLinkRead:      "reads a linked pull request on GitHub and applies the answer as a fact (pullRequestLinkRead); it publishes no role message",
	record.OutboxKindPullRequestBranchRead:    "reads open pull requests on the issue's task branches on GitHub and applies the answer as a fact (pullRequestBranchRead); it publishes no role message",
	record.OutboxKindDesignChanges:            "reads Dispatch for what changed in an approved design and queues the starts that tell it (designChanges)",
	record.OutboxKindCloseRead:                "reads the checks and children of an issue for the judge of its close (closeRead)",
	record.OutboxKindMergeRead:                "reads whether a closed issue's work merged and applies it as a fact (mergeRead)",
	record.OutboxKindStepRecord:               "writes a step's record on Dispatch (publishStepRecord)",
	record.OutboxKindPlanRecord:               "writes a run's plan on Dispatch (publishPlanRecord)",
	record.OutboxKindStateChange:              stateEventsPublishNoRoleMessage,
	record.OutboxKindStateAdmission:           stateEventsPublishNoRoleMessage,
	record.OutboxKindStateBoot:                stateEventsPublishNoRoleMessage,
	record.OutboxKindForwardMergeRead:         "reads Dispatch's answer to a forward merge and records it as a fact; it starts no turn and publishes nothing",
	record.OutboxKindTaskCopyRemove:           "removes a removed task's working copy from the daemon's host; it launches no role and publishes nothing",
	record.OutboxKindTaskPullRequestsClose:    "closes the pull requests of tasks on GitHub as the implement App; it launches no role and publishes nothing",
	record.OutboxKindWaitDue:                  "hands a worker the task of its declared wait's time, or wakes its released pod for it, through the workflow and the claim's machine (waitDue); it publishes nothing to the listener",
	record.OutboxKindAgentMessage:             "is a message for an agent whose claim the daemon released, and no executor publishes it (run has no case for it)",
	record.OutboxKindCoreOutage:               "opens or closes the project's outage issue through Dispatch's outage route (coreOutage); it publishes nothing to the listener",
	record.OutboxKindCorePoint:                "applies one point of an obligation in the workflow core's runner (corePoint); a notice the point queues is a notice or controller_notice row of its own",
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
	// waitsForAHolder: the row waits for the role's next holder, stays queued, publishes again
	// under its own key on its next attempt, and logs no ERROR line.
	waitsForAHolder
	// endsUndelivered: the row ends at Info for a role no live session holds, logs no ERROR line
	// and is not sent again.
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
// nothing: then the end is the flow's own answer (roleFlow.noHolder). A final answer's one ERROR
// line names its status where namesStatus is set, and each of names.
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
	// messageRefused: the listener refused the message itself (notify.ErrMessageRefused), which
	// ends a hook prompt with no issue message, as every kind with no follow-up (messageRefused).
	messageRefused bool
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

// streamRefusedBody is the 409 for a publish whose message the stream refuses however often it is
// sent, which only a listener that tells the stream's refusal apart answers.
const streamRefusedBody = `{"code":"` + listenerwire.CodeStreamRefused + `","error":"envoy: the message bus stream refused the message, and refuses it however often it is sent: ` +
	`bus: the stream did not acknowledge storing the forward: nats: invalid operation on sealed stream"}`

// roleAnswers lists the listener's answers and the end each daemon role-publishing flow gives them.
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

	{name: "409_stream_refused", status: http.StatusConflict, end: endsWithOneError, namesStatus: true, names: []string{listenerwire.CodeStreamRefused}, body: jsonBody(streamRefusedBody)},

	{name: "400", status: http.StatusBadRequest, end: endsWithOneError, namesStatus: true, messageRefused: true,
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
	{name: "413", status: http.StatusRequestEntityTooLarge, end: endsWithOneError, namesStatus: true, messageRefused: true,
		body: jsonBody(`{"error":"bus: the message is larger than the message bus takes"}`)},
	{name: "421", status: http.StatusMisdirectedRequest, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"request Host \"listener.internal.example\" is not a host this listener serves; an unauthenticated listener serves loopback and the names in ENVOY_ALLOWED_HOSTS"}`)},
	{name: "422", status: http.StatusUnprocessableEntity, end: endsWithOneError, namesStatus: true,
		body: jsonBody(`{"error":"unprocessable entity"}`)},
	{name: "429_token_check", status: http.StatusTooManyRequests, end: sentAgain, header: map[string]string{"Retry-After": "60"},
		body: jsonBody(`{"error":"too many access tokens checked from this address"}`)},
	{name: "403_not_json", status: http.StatusForbidden, end: endsWithOneError, namesStatus: true, contentType: "text/html",
		body: jsonBody("<html><head><title>403 Forbidden</title></head><body>403 Forbidden</body></html>")},
}

// roleRig is one flow's outbox over a database of its own, as the daemon runs it: the runner, its
// pool, the topic the flow publishes to, the session a 200 names as the holder the listener
// stored the message for, and the key every attempt of row id publishes under, nil for the row's
// own (record.OutboxKey).
type roleRig struct {
	runner *outbox
	pool   *store.Pool
	topic  string
	holder string
	key    func(id int64) string
}

// keyOf is the key every attempt of row id publishes under in this rig's flow.
func (r roleRig) keyOf(id int64) string {
	if r.key != nil {
		return r.key(id)
	}
	return record.OutboxKey(id)
}

// roleFlow is one way the outbox sends a role message: the kind, the send site, whether it
// publishes with keep, its own answer to each 404 that keeps nothing (noHolder), and its rig,
// which builds the outbox over notices and log and answers the row's issue and payload.
type roleFlow struct {
	name     string
	kind     record.OutboxKind
	send     string
	keeps    bool
	noHolder map[string]answerEnd
	rig      func(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload)
}

// waitsOnEveryNoHolder is the answer of a flow that holds its row for the role's next holder on
// each 404 that keeps nothing.
var waitsOnEveryNoHolder = map[string]answerEnd{
	noHolderUnclaimed: waitsForAHolder, noHolderLapsed: waitsForAHolder, noHolderUnresponsive: waitsForAHolder,
}

// roleFlows is every send of a role message the outbox makes, ten flows over nine kinds:
// role_message sends twice, the plain message and the conflict notice its payload's Conflict
// turns it into.
func roleFlows() []roleFlow {
	return []roleFlow{
		{
			name: "notice", kind: record.OutboxKindNotice,
			send: "deliverNotice's publishTo and its answers (noticeAnswered); a 504 receipt_timeout's re-hold is reholdNotice",
			// noticeAnswered: ErrNoHolder holds the row for an architect that can hold its role
			// again (errNoticeWaits), ErrHolderUnresponsive is a wait.
			noHolder: waitsOnEveryNoHolder,
			rig:      noticeFlowRig,
		},
		{
			name: "role_message", kind: record.OutboxKindRoleMessage,
			send: "roleMessage's publish",
			// roleMessage: ErrNoHolder ends the row at Info, unless a pause stopped the role,
			// which this row's is not; ErrHolderUnresponsive waits.
			noHolder: map[string]answerEnd{noHolderUnclaimed: endsUndelivered, noHolderLapsed: endsUndelivered, noHolderUnresponsive: waitsForAHolder},
			rig:      roleMessageFlowRig,
		},
		{
			name: "role_message_conflict", kind: record.OutboxKindRoleMessage,
			send: "conflictRoleMessage's deliverHeld, which calls publishTo",
			// deliverHeld waits on ErrNoHolder and on ErrHolderUnresponsive.
			noHolder: waitsOnEveryNoHolder,
			rig:      conflictNoticeFlowRig,
		},
		{
			name: "phase_ended", kind: record.OutboxKindPhaseEnded, keeps: true,
			send: "phaseEnded's publishKeptToRole, which calls publishKept",
			// publishKeptToRole waits on both.
			noHolder: waitsOnEveryNoHolder,
			rig:      phaseEndedFlowRig,
		},
		{
			name: "hook_prompt", kind: record.OutboxKindHookPrompt, keeps: true,
			send:     "hookPrompt's publishKeptToRole, which calls publishKept",
			noHolder: waitsOnEveryNoHolder,
			rig:      hookPromptFlowRig,
		},
		{
			name: "cap_prompt", kind: record.OutboxKindCapPrompt, keeps: true,
			send:     "capPrompt's publishKeptToRole, which calls publishKept",
			noHolder: waitsOnEveryNoHolder,
			rig:      capPromptFlowRig,
		},
		{
			name: "update_ask", kind: record.OutboxKindUpdateAsk,
			send: "updateAsk's publishToRole, which calls publish",
			// publishToRole ends the row at Info on ErrNoHolder, the sweep asking the claim again;
			// ErrHolderUnresponsive is not ErrNoHolder, so updateAsk returns it as a failed
			// publish and settle retries the row, logging "outbox row failed" at each attempt.
			noHolder: map[string]answerEnd{noHolderUnclaimed: endsUndelivered, noHolderLapsed: endsUndelivered, noHolderUnresponsive: sentAgain},
			rig:      updateAskFlowRig,
		},
		{
			name: "controller_notice", kind: record.OutboxKindControllerNotice,
			send: "controllerNotice's publish",
			// controllerNotice waits on both.
			noHolder: waitsOnEveryNoHolder,
			rig:      controllerNoticeFlowRig,
		},
		{
			name: "merge_queue_removal", kind: record.OutboxKindMergeQueueRemoval,
			send:     "mergeQueueRemoval's deliverHeld, which calls publishTo",
			noHolder: waitsOnEveryNoHolder,
			rig:      mergeQueueRemovalFlowRig,
		},
		{
			name: "merge_forward", kind: record.OutboxKindMergeForward,
			send:     "mergeForwardMessage's deliverHeld, which calls publishTo",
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
		"LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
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

// capPromptFlowRig is an attestation message to LEGION-208's reviewer, a role this daemon
// supervises no claim of.
func capPromptFlowRig(t *testing.T, notices outboxNotices, log *slog.Logger) (roleRig, string, record.OutboxPayload) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Reviewing, "reviewing", notices, log)
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	return roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-reviewer"}, "LEGION-208",
		record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: "Input task b passed its attestation at head h2."}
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
	rig := roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-tester",
		key: func(id int64) string { return record.UpdateAskKey(token, id) }}
	return rig, "LEGION-208", record.UpdateAsk{Role: claim.RoleTester, Round: askedRound, Pod: askedPod, Text: askedText}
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
			t.Fatalf("the flow names no answer of its own for the 404 %s", answer.noHolder)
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
	id := enqueueRoleAnswerRow(t, rig, issue, payload, time.Now().Add(-time.Minute))
	key := rig.keyOf(id)

	drainAt(t, rig.runner, 0, "the row's first attempt")
	first, _ := listener.answered()
	queuedAfterFirst := outboxRowStands(t, rig.pool, id)
	var hookMessages []string
	if flow.kind == record.OutboxKindHookPrompt && end == endsWithOneError {
		hookMessages = issueMessages(t, rig.pool)
		// Remove only the follow-up architect notice queued by tellHookPromptUndelivered so the
		// second drain strictly proves the finished hook_prompt row itself never publishes again.
		if _, err := rig.pool.Exec(context.Background(), `delete from outbox where kind = $1`, string(record.OutboxKindNotice)); err != nil {
			t.Fatalf("clear follow-up undelivered notice row: %v", err)
		}
	}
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
			t.Errorf("publish %d went to %s under key %q with keep %t, want %s under the row's key %q with keep %t",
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
		// settle logs each failed attempt that is no wait at ERROR; that line is not a final
		// refusal. A wait logs none.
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
		if flow.kind == record.OutboxKindHookPrompt && answer.messageRefused {
			if len(hookMessages) != 0 {
				t.Errorf("%s: hook_prompt issue messages %q, want none: a message the listener refuses for itself ends with no follow-up", want, hookMessages)
			}
		} else if flow.kind == record.OutboxKindHookPrompt {
			if len(hookMessages) != 1 {
				t.Errorf("%s: hook_prompt issue messages = %d (%q), want 1 naming the refusal", want, len(hookMessages), hookMessages)
			} else {
				if !strings.Contains(hookMessages[0], strconv.Itoa(answer.status)) {
					t.Errorf("%s: hook_prompt issue message %q does not name status %d", want, hookMessages[0], answer.status)
				}
				for _, name := range answer.names {
					if !strings.Contains(hookMessages[0], name) {
						t.Errorf("%s: hook_prompt issue message %q does not name code %q", want, hookMessages[0], name)
					}
				}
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

func runBrokerModeInactiveTokenRow(t *testing.T) {
	broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
		minted := "daemon-token-" + strconv.FormatInt(n, 10)
		return http.StatusOK, map[string]any{
			"access_token": minted, "token_type": "DPoP", "expires_in": 3600,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		}
	})
	var mu sync.Mutex
	var publishes []listenerRequest
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no claim","reason":"unclaimed"}`)
			return
		}
		var req listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		publishes = append(publishes, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()})
		keys = append(keys, req.DedupeKey)
		first := len(publishes) == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"holder":"ses_live","holder_state":"live"}`)
	}))
	t.Cleanup(server.Close)

	cfg := listenerBrokerConfig(server.URL)
	brokerClient, _, err := daemonBrokerClient(cfg, "role answers broker test", getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("daemonBrokerClient: %v", err)
	}
	cred, err := listenerCredentialOf(t.Context(), cfg, "", brokerClient, quietLogger())
	if err != nil {
		t.Fatalf("listenerCredentialOf: %v", err)
	}
	logs := &syncBuffer{}
	rig, issue, payload := noticeFlowRig(t, cred.publisher(server.URL), jsonLogger(logs))
	id := enqueueRoleAnswerRow(t, rig, issue, payload, time.Now().Add(-time.Minute))
	key := record.OutboxKey(id)

	drainAt(t, rig.runner, 0, "first broker 401 attempt")
	if !outboxRowStands(t, rig.pool, id) {
		t.Fatalf("broker-mode coded 401 ended the row; want it queued for retry; logs: %s", logs.String())
	}
	for _, line := range loggedLines(t, logs.String(), `"level":"ERROR"`) {
		if line["msg"] != "outbox row failed" {
			t.Fatalf("unexpected final-refusal ERROR line on broker-mode coded 401: %v", line)
		}
	}

	drainAt(t, rig.runner, 2*time.Minute, "second broker attempt after token drop")
	if outboxRowStands(t, rig.pool, id) {
		t.Fatalf("broker-mode row still queued after fresh token attempt; logs: %s", logs.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(publishes) != 2 {
		t.Fatalf("publishes = %d, want 2", len(publishes))
	}
	if keys[0] != key || keys[1] != key {
		t.Fatalf("keys = %q, want both %q", keys, key)
	}
	requireDPoP(t, server.URL, publishes[0], "daemon-token-0")
	requireDPoP(t, server.URL, publishes[1], "daemon-token-1")
}

func runFixedBearerInactiveTokenRow(t *testing.T) {
	var mu sync.Mutex
	var publishes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		publishes++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
	}))
	t.Cleanup(server.Close)

	cfg := config.Config{Project: "EXAMPLE", EnvoyURL: server.URL}
	cred, err := listenerCredentialOf(t.Context(), cfg, "fixed-bearer-token", nil, quietLogger())
	if err != nil {
		t.Fatalf("listenerCredentialOf fixed bearer: %v", err)
	}
	logs := &syncBuffer{}
	rig, issue, payload := noticeFlowRig(t, cred.publisher(server.URL), jsonLogger(logs))
	id := enqueueRoleAnswerRow(t, rig, issue, payload, time.Now().Add(-time.Minute))

	drainAt(t, rig.runner, 0, "first fixed-bearer 401 attempt")
	if outboxRowStands(t, rig.pool, id) {
		t.Fatalf("fixed-bearer coded 401 left the row queued; want final refusal")
	}
	drainAt(t, rig.runner, 2*time.Minute, "second drain after fixed-bearer final refusal")
	mu.Lock()
	got := publishes
	mu.Unlock()
	if got != 1 {
		t.Fatalf("fixed-bearer publishes = %d, want 1", got)
	}
	errorLines := loggedLines(t, logs.String(), `"level":"ERROR"`)
	if len(errorLines) != 1 || !lineNames(errorLines[0], regexp.MustCompile(`\b401\b`)) || !lineNames(errorLines[0], regexp.MustCompile(`BROKER_TOKEN_NOT_ACTIVE`)) {
		t.Fatalf("fixed-bearer ERROR lines = %v, want exactly 1 naming 401 and BROKER_TOKEN_NOT_ACTIVE", errorLines)
	}
}

func run429RetryAfterTimingRows(t *testing.T) {
	for _, tc := range []struct {
		name           string
		header         func(now time.Time) string
		body           string
		cutBody        bool
		preFailures    int
		beforeOffset   time.Duration
		atOffset       time.Duration
		ready, restart bool
	}{
		{
			name:         "header longer than backoff",
			header:       func(time.Time) string { return "60" },
			body:         `{"error":"too many access tokens checked from this address"}`,
			beforeOffset: 59 * time.Second,
			atOffset:     60 * time.Second,
		},
		{
			name: "ready release preserves floor", header: func(time.Time) string { return "60" },
			body: `{"error":"too many requests"}`, beforeOffset: 59 * time.Second, atOffset: 60 * time.Second, ready: true,
		},
		{
			name: "restart then ready preserves floor", header: func(time.Time) string { return "60" },
			body: `{"error":"too many requests"}`, beforeOffset: 59 * time.Second, atOffset: 60 * time.Second, ready: true, restart: true,
		},
		{
			name:         "header shorter than backoff",
			header:       func(time.Time) string { return "1" },
			body:         `{"error":"too many access tokens checked from this address"}`,
			preFailures:  2, // attempt 3 backoff is 4s (> 1s header)
			beforeOffset: 3 * time.Second,
			atOffset:     4 * time.Second,
		},
		{
			name:         "http date header",
			header:       func(now time.Time) string { return now.Add(40 * time.Second).UTC().Format(http.TimeFormat) },
			body:         `{"error":"too many requests"}`,
			beforeOffset: 39 * time.Second,
			atOffset:     40 * time.Second,
		},
		{
			name:         "missing header uses backoff",
			header:       func(time.Time) string { return "" },
			body:         `{"error":"too many requests"}`,
			beforeOffset: 500 * time.Millisecond,
			atOffset:     time.Second,
		},
		{
			name:         "cut body preserves usable header",
			header:       func(time.Time) string { return "45" },
			body:         `{"error":"partial`,
			cutBody:      true,
			beforeOffset: 44 * time.Second,
			atOffset:     45 * time.Second,
		},
		{
			name:         "sender rate body only",
			header:       func(time.Time) string { return "" },
			body:         `{"error":"rate limited","reason":"sender_rate_limited","retry_after_seconds":20}`,
			beforeOffset: 19 * time.Second,
			atOffset:     20 * time.Second,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			baseNow := time.Now().UTC().Truncate(time.Second)
			var mu sync.Mutex
			var keys []string
			attempt := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req listenerwire.PublishRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				keys = append(keys, req.DedupeKey)
				attempt++
				n := attempt
				mu.Unlock()
				if n <= tc.preFailures {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":"service unavailable"}`)
					return
				}
				if n == tc.preFailures+1 {
					w.Header().Set("Content-Type", "application/json")
					if hdr := tc.header(baseNow); hdr != "" {
						w.Header().Set("Retry-After", hdr)
					}
					if tc.cutBody {
						w.Header().Set("Content-Length", "200")
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, tc.body)
						if f, ok := w.(http.Flusher); ok {
							f.Flush()
						}
						if hj, ok := w.(http.Hijacker); ok {
							if conn, _, err := hj.Hijack(); err == nil {
								_ = conn.Close()
							}
						}
						return
					}
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"holder":"ses_live","holder_state":"live"}`)
			}))
			t.Cleanup(server.Close)

			logs := &syncBuffer{}
			rig, issue, payload := noticeFlowRig(t, notify.NewWithTransport(server.URL, server.Client().Transport), jsonLogger(logs))
			id := enqueueRoleAnswerRow(t, rig, issue, payload, baseNow.Add(-5*time.Minute))
			key := record.OutboxKey(id)
			cur := baseNow.Add(-2 * time.Minute)
			for i := range tc.preFailures {
				drainAtTime(t, rig.runner, cur, fmt.Sprintf("pre-failure %d", i+1))
				cur = cur.Add(time.Minute)
			}
			drainAtTime(t, rig.runner, baseNow, "429 attempt")
			if !outboxRowStands(t, rig.pool, id) {
				t.Fatalf("429 ended the row; want it queued")
			}
			if tc.restart {
				old := rig.runner
				rig.runner = &outbox{log: old.log, pool: old.pool, dispatchProject: old.dispatchProject,
					records: record.NewStore(), notices: old.notices, supervisor: old.supervisor,
					project: old.project, now: old.now}
			}
			if tc.ready {
				rig.runner.now = func() time.Time { return baseNow.Add(tc.beforeOffset) }
				if err := rig.runner.releaseWaiting(t.Context(), mustClaimToken(t, "LEGION-1", claim.RoleArchitect)); err != nil {
					t.Fatal(err)
				}
			}
			drainAtTime(t, rig.runner, baseNow.Add(tc.beforeOffset), "drain strictly before permitted time")
			mu.Lock()
			beforeCount := len(keys)
			mu.Unlock()
			if beforeCount != tc.preFailures+1 {
				t.Fatalf("publishes before permitted time = %d, want %d", beforeCount, tc.preFailures+1)
			}
			drainAtTime(t, rig.runner, baseNow.Add(tc.atOffset), "drain at permitted time")
			if outboxRowStands(t, rig.pool, id) {
				t.Fatalf("row still queued after permitted retry at +%s; logs: %s", tc.atOffset, logs.String())
			}
			mu.Lock()
			defer mu.Unlock()
			if len(keys) != tc.preFailures+2 {
				t.Fatalf("publishes after permitted time = %d, want %d", len(keys), tc.preFailures+2)
			}
			for i, k := range keys {
				if k != key {
					t.Fatalf("publish %d key = %q, want %q", i+1, k, key)
				}
			}
		})
	}
}
