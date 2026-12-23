package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Every outbox kind that publishes a role message on the daemon's own behalf meets each answer the
// listener's publish route gives: a 200 that stored the message and a 202 that kept it end the row
// delivered; a 5xx, a 504 delivery_failed, a transport error, a 408, any 429 (no earlier than its
// Retry-After floor) and a complete coded 401 BROKER_TOKEN_NOT_ACTIVE whose exact presentation the
// broker token transport invalidated send the row again under its own key
// (record.OutboxPublishKey, and for an update ask the claim's and row's record.UpdateAskKey); a 404
// that says no live session holds the role and nothing was kept keeps the kind's own answer and
// ends no row with an ERROR; and a 409 stream_refused, like every other 4xx (including a
// fixed-bearer or absent-credential coded 401), is final and ends the row with exactly one ERROR
// line (and, for hook_prompt, also queues its undelivered issue message, but for a message the
// listener refuses for itself, a 400 or a 413 with its own error, notify.ErrMessageRefused, which
// ends with that one line and no follow-up of any kind).
//
// Each row is a row of the real store, run by the outbox's own drain (RunOnce) through the daemon's
// own publisher (notify.HTTPPublisher) against a listener that answers as the real one writes each
// answer, so a row turns on how the daemon reads the answer's status and body. The 409
// stream_refused body uses listenerwire.CodeStreamRefused; only a listener that tells the stream's
// refusal apart gives that answer.
//
// A final answer's ERROR line is logged by the finish that ends the row under its lease, once that
// finish commits, never by a run whose finish did not land (terminal_refusal_commits_once).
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
	t.Run("terminal_refusal_commits_once", func(t *testing.T) {
		t.Parallel()
		runTerminalRefusalCommitsOnce(t, flows)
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
	record.OutboxKindGatewayClass:             "writes or removes the gateway-class mark and its fencing counter on one Sandbox's pod template through the runtime (gatewayClass); the follow-up it queues is a gateway_class row, and it publishes nothing to the listener",
	record.OutboxKindAttestationRecord:        "writes a task's attestation on Dispatch (publishAttestationRecord)",
	record.OutboxKindStackedCarryRead:         "reads GitHub for a stacked task's carry and applies the read as a fact (stackedCarryRead); it publishes no role message",
	record.OutboxKindWorkerEvent:              "publishes the project's worker events to notifications.legion.<token>.worker (notify.WorkerTopic) through the publisher directly (run's WorkerEvent case), a topic no role holds",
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
// stored the message for, and the key every attempt of row id publishes under, given the row's
// created_at, nil for the row's own (record.OutboxPublishKey).
type roleRig struct {
	runner *outbox
	pool   *store.Pool
	topic  string
	holder string
	key    func(id int64, createdAt time.Time) string
}

// keyOf is the key every attempt of row id publishes under in this rig's flow. It reads the row's
// created_at, so it is called while the row is queued.
func (r roleRig) keyOf(t testing.TB, id int64) string {
	t.Helper()
	createdAt := rowCreatedAt(t, r.pool, id)
	if r.key != nil {
		return r.key(id, createdAt)
	}
	return record.OutboxPublishKey(id, createdAt)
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
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleTester, State: supervise.StateQueued, UpdateRound: askedRound}, ""); err != nil {
		t.Fatalf("create the tester's claim: %v", err)
	}
	rig := roleRig{runner: runner, pool: pool, topic: notify.RoleTopicPrefix + string(token), holder: "ses-tester",
		key: func(id int64, createdAt time.Time) string { return record.UpdateAskKey(token, id, createdAt) }}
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
	key := rig.keyOf(t, id)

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

// A final answer's one ERROR line says the row ended, so only the finish that ends the row under
// its lease logs it, once that finish commits. Each case meets the final answer through the
// outbox's own execute and settle, on a row leased as a lane leases it (claimedRow) on a held
// clock, and makes the row's finish fail to land once:
//   - lost_finish_then_replay: the finish fails before its transaction (failFinish), the lease
//     lapses, and the row's next claim, under a lease of its own, meets the same answer and
//     finishes the row;
//   - replaced_lease_then_winner: runner A is held at its finish (failFinish) while its lease lapses
//     and runner B claims the row, meets the answer and finishes the row; then A's finish runs,
//     under the lease it no longer holds;
//   - finish_transaction_rolls_back: the database refuses the row's delete inside the finish's
//     transaction, after the kind's follow-up wrote (refuseOutboxDelete), and the row's next claim,
//     once the database takes the delete again, finishes the row.
//
// Until a finish commits, no terminal line is logged and nothing of the kind's follow-up stands;
// the finish that commits logs the line once, with the follow-up, beside settle's own line about
// the finish that did not land. Each flow meets the stream's refusal, and the notice and the
// plain role message also the two 403s their executors answer on arms of their own; the last
// schedule also runs the notices whose finish writes more than the row's end (terminalVariants).
func runTerminalRefusalCommitsOnce(t *testing.T, flows []roleFlow) {
	for _, flow := range flows {
		t.Run(flow.name, func(t *testing.T) {
			t.Parallel()
			for _, answer := range terminalAnswers(t, flow) {
				t.Run(answer.name, func(t *testing.T) {
					t.Parallel()
					for _, schedule := range terminalSchedules {
						t.Run(schedule.name, func(t *testing.T) {
							t.Parallel()
							if schedule.variants && answer.name == "409_stream_refused" {
								for _, variant := range terminalVariants(flow.name) {
									t.Run(variant.name, func(t *testing.T) {
										t.Parallel()
										schedule.run(t, variant.build(t))
									})
								}
							}
							schedule.run(t, flowCase(t, flow, answer))
						})
					}
				})
			}
		})
	}
}

// terminalAnswers is the final answers flow meets in runTerminalRefusalCommitsOnce.
func terminalAnswers(t *testing.T, flow roleFlow) []roleAnswer {
	t.Helper()
	answers := []roleAnswer{roleAnswerNamed(t, "409_stream_refused")}
	if flow.name == "notice" || flow.name == "role_message" {
		answers = append(answers, roleAnswerNamed(t, "403_capability"), roleAnswerNamed(t, "403_publish_denied"))
	}
	return answers
}

// roleAnswerNamed is the answer of roleAnswers named name.
func roleAnswerNamed(t *testing.T, name string) roleAnswer {
	t.Helper()
	for _, answer := range roleAnswers {
		if answer.name == name {
			return answer
		}
	}
	t.Fatalf("roleAnswers names no answer %s", name)
	return roleAnswer{}
}

// terminalSchedules are the schedules of runTerminalRefusalCommitsOnce; variants is whether the
// schedule also runs its flow's terminalVariants.
var terminalSchedules = []struct {
	name     string
	run      func(t *testing.T, c *terminalCase)
	variants bool
}{
	{name: "lost_finish_then_replay", run: runLostFinishThenReplay},
	{name: "replaced_lease_then_winner", run: runReplacedLeaseThenWinner},
	{name: "finish_transaction_rolls_back", run: runFinishTransactionRollsBack, variants: true},
}

// terminalVariant is a notice whose finish writes more than its row's end.
type terminalVariant struct {
	name  string
	build func(t *testing.T) *terminalCase
}

// terminalVariants is flow's notices whose finish writes more than the row's end: a catch-up that
// claims a kept decision, an owner-step that ends its run's notice, and the architect's notice of a
// pod no path can read, a copy of it and the controller's, each of which writes how it ended on
// the store's record of that read.
func terminalVariants(flow string) []terminalVariant {
	switch flow {
	case "notice":
		return []terminalVariant{
			{"kept_catch_up", keptCatchUpCase},
			{"owner_step", ownerStepTerminalCase},
			{"no_reader_architect", func(t *testing.T) *terminalCase {
				return noReaderTerminalCase(t, queueNoReaderNotice, store.NoReaderArchitect)
			}},
			{"no_reader_architect_copy", func(t *testing.T) *terminalCase {
				return noReaderTerminalCase(t, queueNoReaderNoticeCopy, store.NoReaderArchitect)
			}},
		}
	case "controller_notice":
		return []terminalVariant{
			{"no_reader_controller", func(t *testing.T) *terminalCase {
				return noReaderTerminalCase(t, queueNoReaderControllerNotice, store.NoReaderController)
			}},
		}
	}
	return nil
}

// injectedFinishFailure and injectedDeleteRefusal are the failures runTerminalRefusalCommitsOnce
// injects into a finish. A line whose error names one, or a lost lease, is settle's own line about
// a finish that did not land, not the answer's.
const (
	injectedFinishFailure = "the test fails this finish before its transaction"
	injectedDeleteRefusal = "the test refuses the delete of this outbox row"
)

// terminalCase is one row whose publish meets a final answer: the outbox that runs it, on clock,
// and its pool; the row, the key each publish of it goes under and the answer; the log the outbox
// writes; the keys of the publishes the listener took (sent); and committed, which fails the test
// unless what the kind's finish commits beside the row's delete stands.
type terminalCase struct {
	runner    *outbox
	pool      *store.Pool
	clock     *heldClock
	id        int64
	key       string
	answer    roleAnswer
	logs      *syncBuffer
	sent      func() []string
	committed func(t *testing.T)
}

// lines sorts the ERROR lines of the case's log: recording, settle's lines about a finish that did
// not land, whose error names an injected failure or a lost lease; terminal, every other line about
// the row, which only the final answer's line is; and other, every other line.
func (c *terminalCase) lines(t *testing.T) (terminal, recording, other []map[string]any) {
	t.Helper()
	for _, line := range loggedLines(t, c.logs.String(), `"level":"ERROR"`) {
		failed := fmt.Sprint(line["error"])
		switch {
		case strings.Contains(failed, injectedFinishFailure), strings.Contains(failed, injectedDeleteRefusal),
			strings.Contains(failed, record.ErrOutboxLeaseLost.Error()):
			recording = append(recording, line)
		case line["row"] == float64(c.id):
			terminal = append(terminal, line)
		default:
			other = append(other, line)
		}
	}
	return terminal, recording, other
}

// noTerminalYet fails the test if the row's terminal line is logged, when no finish of the row has
// committed.
func (c *terminalCase) noTerminalYet(t *testing.T, when string) {
	t.Helper()
	if terminal, _, _ := c.lines(t); len(terminal) != 0 {
		t.Fatalf("terminal refusal logged before its leased finish committed: %s, row %d logged %v", when, c.id, terminal)
	}
}

// unfinished fails the test unless the row stands under lease, the lease of the run whose finish
// did not land, and what a finish commits is as it was before the run (terminalState).
func (c *terminalCase) unfinished(t *testing.T, when, lease, before string) {
	t.Helper()
	if got := leaseOf(t, c.pool, c.id); got != lease {
		t.Fatalf("%s: row %d stands under the lease %q, want %q, the lease of the run whose finish did not land", when, c.id, got, lease)
	}
	if after := terminalState(t, c.pool); after != before {
		t.Fatalf("%s: what the finish of row %d commits stands with no finish:\nbefore:\n%s\nafter:\n%s", when, c.id, before, after)
	}
}

// endedOnce fails the test unless the row is finished with its one terminal line, which names the
// answer's status and codes, beside settle's recorded lines about the finishes that did not land,
// no other ERROR line, two publishes under the row's key, one by each run, and the follow-up its
// kind's finish commits.
func (c *terminalCase) endedOnce(t *testing.T, recorded int) {
	t.Helper()
	if outboxRowStands(t, c.pool, c.id) {
		t.Fatalf("row %d stands after the finish that ends it", c.id)
	}
	terminal, recording, other := c.lines(t)
	if len(terminal) != 1 {
		t.Fatalf("row %d logged the terminal refusal lines %v, want exactly one, from the finish that committed", c.id, terminal)
	}
	if c.answer.namesStatus && !lineNames(terminal[0], regexp.MustCompile(`\b`+strconv.Itoa(c.answer.status)+`\b`)) {
		t.Fatalf("the terminal refusal line %v does not name the status %d", terminal[0], c.answer.status)
	}
	for _, name := range c.answer.names {
		if !lineNames(terminal[0], regexp.MustCompile(regexp.QuoteMeta(name))) {
			t.Fatalf("the terminal refusal line %v does not name the code %q", terminal[0], name)
		}
	}
	if len(recording) != recorded {
		t.Fatalf("settle's lines about a finish that did not land = %v, want %d", recording, recorded)
	}
	if len(other) != 0 {
		t.Fatalf("ERROR lines %v, want none but the row's terminal line and settle's lines about its finishes", other)
	}
	if sent := c.sent(); len(sent) != 2 || sent[0] != c.key || sent[1] != c.key {
		t.Fatalf("the publishes of row %d went under the keys %q, want two, one from each run, under its key %q", c.id, sent, c.key)
	}
	c.committed(t)
}

// rest is what the finish of the case's row finds beside it: every other outbox row and every
// pull request's record.
func (c *terminalCase) rest(t *testing.T) string {
	t.Helper()
	var rows string
	if err := c.pool.QueryRow(t.Context(), `select coalesce(string_agg(concat_ws(' ', id, kind, attempts, payload), E'\n' order by id), '')
		from outbox where id <> $1`, c.id).Scan(&rows); err != nil {
		t.Fatalf("read the outbox rows beside row %d: %v", c.id, err)
	}
	return rows + "\n" + pullRequestsState(t, c.pool)
}

// restIs fails the test unless the rows beside the case's row and the pull requests' records are
// before.
func (c *terminalCase) restIs(t *testing.T, before string) {
	t.Helper()
	if after := c.rest(t); after != before {
		t.Fatalf("the finish of row %d changed the rows beside it or a pull request's record:\nbefore:\n%s\nafter:\n%s", c.id, before, after)
	}
}

// runLostFinishThenReplay is lost_finish_then_replay (runTerminalRefusalCommitsOnce).
func runLostFinishThenReplay(t *testing.T, c *terminalCase) {
	ctx := testwait.Context(t)
	var fired atomic.Int32
	c.runner.failFinish = func(row record.OutboxRow) error {
		if row.ID == c.id && fired.Add(1) == 1 {
			return errors.New(injectedFinishFailure)
		}
		return nil
	}
	before := terminalState(t, c.pool)
	first := claimedRow(t, c.runner, c.id)
	err := c.runner.execute(ctx, first)
	c.noTerminalYet(t, "after the answer, before the run's settle")
	c.runner.settle(ctx, first, err)
	c.noTerminalYet(t, "after the settle whose finish failed")
	if got := fired.Load(); got != 1 {
		t.Fatalf("the finish of row %d reached its seam %d times, want once", c.id, got)
	}
	c.unfinished(t, "after the settle whose finish failed", first.LeaseToken, before)
	if _, recording, _ := c.lines(t); len(recording) != 1 {
		t.Fatalf("settle's lines about the finish that failed = %v, want one", recording)
	}
	c.clock.advance(outboxLease + time.Second)
	replay := claimedRow(t, c.runner, c.id)
	if replay.LeaseToken == first.LeaseToken {
		t.Fatalf("row %d was claimed again under its first run's lease %q, want a lease of its own", c.id, first.LeaseToken)
	}
	err = c.runner.execute(ctx, replay)
	c.noTerminalYet(t, "after the replay's answer, before its settle")
	c.runner.settle(ctx, replay, err)
	c.endedOnce(t, 1)
}

// runReplacedLeaseThenWinner is replaced_lease_then_winner (runTerminalRefusalCommitsOnce). Both
// runners are the case's outbox, as two lanes of one daemon run rows on one outbox; the seam holds
// the finish of A's lease alone.
func runReplacedLeaseThenWinner(t *testing.T, c *terminalCase) {
	ctx := testwait.Context(t)
	a := claimedRow(t, c.runner, c.id)
	entered, release, settled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enter, free sync.Once
	c.runner.failFinish = func(row record.OutboxRow) error {
		if row.ID == c.id && row.LeaseToken == a.LeaseToken {
			enter.Do(func() { close(entered) })
			<-release
		}
		return nil
	}
	before := terminalState(t, c.pool)
	errA := c.runner.execute(ctx, a)
	c.noTerminalYet(t, "after runner A's answer, before its settle")
	go func() {
		defer close(settled)
		c.runner.settle(ctx, a, errA)
	}()
	t.Cleanup(func() {
		free.Do(func() { close(release) })
		testwait.Receive(t, "runner A's settle", settled)
	})
	testwait.Receive(t, "runner A at its finish", entered)
	c.noTerminalYet(t, "while runner A is held at its finish")
	c.unfinished(t, "while runner A is held at its finish", a.LeaseToken, before)
	c.clock.advance(outboxLease + time.Second)
	b := claimedRow(t, c.runner, c.id)
	if b.LeaseToken == a.LeaseToken {
		t.Fatalf("runner B claimed row %d under runner A's lease %q, want a lease of its own", c.id, a.LeaseToken)
	}
	errB := c.runner.execute(ctx, b)
	c.noTerminalYet(t, "after runner B's answer, before its settle")
	c.runner.settle(ctx, b, errB)
	if terminal, _, _ := c.lines(t); len(terminal) != 1 {
		t.Fatalf("runner B's finish logged the terminal refusal lines %v, want exactly one", terminal)
	}
	won := terminalState(t, c.pool)
	free.Do(func() { close(release) })
	testwait.Receive(t, "runner A's settle under the lease it lost", settled)
	if after := terminalState(t, c.pool); after != won {
		t.Fatalf("runner A's finish under the lease it lost changed what runner B's finish committed:\nB's:\n%s\nafter A's:\n%s", won, after)
	}
	c.endedOnce(t, 1)
}

// runFinishTransactionRollsBack is finish_transaction_rolls_back (runTerminalRefusalCommitsOnce).
func runFinishTransactionRollsBack(t *testing.T, c *terminalCase) {
	ctx := testwait.Context(t)
	open := refuseOutboxDelete(t, c.pool, c.id)
	before := terminalState(t, c.pool)
	first := claimedRow(t, c.runner, c.id)
	err := c.runner.execute(ctx, first)
	c.noTerminalYet(t, "after the answer, before the run's settle")
	c.runner.settle(ctx, first, err)
	c.noTerminalYet(t, "after the settle whose finish transaction rolled back")
	c.unfinished(t, "after the settle whose finish transaction rolled back", first.LeaseToken, before)
	if _, recording, _ := c.lines(t); len(recording) != 1 || !strings.Contains(fmt.Sprint(recording[0]["error"]), injectedDeleteRefusal) {
		t.Fatalf("settle's lines about the finish that rolled back = %v, want one naming the refused delete", recording)
	}
	open()
	c.clock.advance(outboxLease + time.Second)
	replay := claimedRow(t, c.runner, c.id)
	if replay.LeaseToken == first.LeaseToken {
		t.Fatalf("row %d was claimed again under its first run's lease %q, want a lease of its own", c.id, first.LeaseToken)
	}
	err = c.runner.execute(ctx, replay)
	c.noTerminalYet(t, "after the replay's answer, before its settle")
	c.runner.settle(ctx, replay, err)
	c.endedOnce(t, 1)
}

// refuseOutboxDelete makes pool's database refuse the delete of outbox row id, inside whatever
// transaction makes it, until the open it returns is called. pool must be a database of the test's
// own (isolatedOutboxPool), since the trigger stays on it.
func refuseOutboxDelete(t *testing.T, pool *store.Pool, id int64) (open func()) {
	t.Helper()
	for _, statement := range []string{
		`create table outbox_delete_gate (opened boolean not null)`,
		`insert into outbox_delete_gate (opened) values (false)`,
		`create function refuse_outbox_delete() returns trigger language plpgsql as $$
			begin
				if not (select opened from outbox_delete_gate) then
					raise exception '` + injectedDeleteRefusal + `';
				end if;
				return old;
			end $$`,
		fmt.Sprintf(`create trigger refuse_outbox_delete before delete on outbox for each row when (old.id = %d)
			execute function refuse_outbox_delete()`, id),
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the delete of outbox row %d fail: %v", id, err)
		}
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `update outbox_delete_gate set opened = true`); err != nil {
			t.Fatalf("let the delete of outbox row %d through: %v", id, err)
		}
	}
}

// flowCase is flow's row, due on a held clock, answered answer by a listener that answers as the
// real one writes it, with the follow-up its kind's finish commits.
func flowCase(t *testing.T, flow roleFlow, answer roleAnswer) *terminalCase {
	t.Helper()
	listener := &answeringListener{answer: answer}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	logs := &syncBuffer{}
	rig, issue, payload := flow.rig(t, notify.NewWithTransport(server.URL, server.Client().Transport), jsonLogger(logs))
	listener.mu.Lock()
	listener.holder = rig.holder
	listener.mu.Unlock()
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}
	rig.runner.now = clock.Now
	id := enqueueRoleAnswerRow(t, rig, issue, payload, clock.Now().Add(-time.Minute))
	c := &terminalCase{runner: rig.runner, pool: rig.pool, clock: clock, id: id, key: rig.keyOf(t, id), answer: answer, logs: logs,
		sent: func() []string {
			published, _ := listener.answered()
			keys := make([]string, 0, len(published))
			for _, p := range published {
				keys = append(keys, p.key)
			}
			return keys
		}}
	switch flow.name {
	case "notice":
		rest := c.rest(t)
		c.committed = func(t *testing.T) {
			t.Helper()
			c.restIs(t, rest)
			if !noticeEnded(t, c.pool, c.id) {
				t.Fatalf("the logical notice of row %d did not end with its finish", c.id)
			}
		}
	case "role_message":
		next := enqueueRoleAnswerRow(t, rig, issue, record.RoleMessage{Role: payload.(record.RoleMessage).Role, Body: "the role's next message"},
			clock.Now().Add(time.Hour))
		rest := c.rest(t)
		c.committed = func(t *testing.T) {
			t.Helper()
			c.restIs(t, rest)
			if due := dueAt(t, c.pool, next); due.After(c.clock.Now()) {
				t.Fatalf("the role's next message, row %d, is due at %s, want it made due by the finish at %s", next, due, c.clock.Now())
			}
		}
	case "hook_prompt":
		prompt := payload.(record.HookPrompt)
		c.committed = func(t *testing.T) {
			t.Helper()
			messages := issueMessages(t, c.pool)
			if len(messages) != 1 || !strings.Contains(messages[0], strconv.Itoa(answer.status)) || !strings.Contains(messages[0], prompt.Prompt) {
				t.Fatalf("the issue's messages = %q, want one, naming the prompt's words and the status %d", messages, answer.status)
			}
			for _, name := range answer.names {
				if !strings.Contains(messages[0], name) {
					t.Fatalf("the issue's message %q does not name the code %q", messages[0], name)
				}
			}
			var notices int
			if err := c.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and payload->>'kind' = $2`,
				string(record.OutboxKindNotice), string(record.HookPromptUndeliveredNotice)).Scan(&notices); err != nil {
				t.Fatal(err)
			}
			if notices != 1 {
				t.Fatalf("the architect's notices of the undelivered prompt = %d, want one", notices)
			}
			var warned int
			for _, line := range loggedLines(t, c.logs.String(), `"level":"WARN"`) {
				if line["row"] == float64(c.id) {
					warned++
				}
			}
			if warned != 1 {
				t.Fatalf("WARN lines about row %d = %d, want one, the line that says the issue's message names the prompt", c.id, warned)
			}
		}
	case "update_ask":
		token := mustClaimToken(t, issue, claim.RoleTester)
		rest := c.rest(t)
		c.committed = func(t *testing.T) {
			t.Helper()
			c.restIs(t, rest)
			if asked := c.runner.supervisedClaim(token).UpdateTaskedAt; asked != nil {
				t.Fatalf("the tester's claim is marked asked at %s, want no mark: the ask reached no session", asked)
			}
		}
	default:
		rest := c.rest(t)
		c.committed = func(t *testing.T) {
			t.Helper()
			c.restIs(t, rest)
		}
	}
	return c
}

// standInCase is the case of row id that runner runs on clock, answered by listener, a listener
// stand-in that answers the stream's refusal.
func standInCase(t *testing.T, listener *listenerStandIn, runner *outbox, id int64, clock *heldClock) *terminalCase {
	t.Helper()
	logs := &syncBuffer{}
	runner.log, runner.now = jsonLogger(logs), clock.Now
	return &terminalCase{runner: runner, pool: runner.pool, clock: clock, id: id, key: publishKey(t, runner.pool, id),
		answer: roleAnswerNamed(t, "409_stream_refused"), logs: logs,
		sent: func() []string {
			var keys []string
			for _, published := range listener.publishes() {
				keys = append(keys, published.DedupeKey)
			}
			return keys
		}}
}

// streamRefusingStandIn is a listener stand-in that answers every publish the stream's refusal.
func streamRefusingStandIn(t *testing.T) *listenerStandIn {
	t.Helper()
	return newListenerStandIn(t, http.StatusConflict, streamRefusedBody)
}

// noReaderTerminalCase is the notice queue queues of LEGION-1's pod pod-a, a read no path can make
// (newNoReaderReholdRig), whose finish writes recipient's end on the store's record of that read.
func noReaderTerminalCase(t *testing.T, queue func(*testing.T, *listenerStandIn) (*outbox, int64, string), recipient store.NoReaderRecipient) *terminalCase {
	t.Helper()
	listener := streamRefusingStandIn(t)
	runner, id, _ := queue(t, listener)
	c := standInCase(t, listener, runner, id, &heldClock{at: runner.now().UTC()})
	logical := logicalNotice(t, c.pool, id)
	_, otherBefore := noReaderEnds(noReaderObservation(t, c.pool), recipient)
	rest := c.rest(t)
	c.committed = func(t *testing.T) {
		t.Helper()
		c.restIs(t, rest)
		if recipient == store.NoReaderArchitect && !noticeEnded(t, c.pool, logical) {
			t.Fatalf("the logical notice of row %d did not end with its finish", logical)
		}
		mine, other := noReaderEnds(noReaderObservation(t, c.pool), recipient)
		if !strings.Contains(mine.Outcome, streamRefusal) || !mine.DeliveredAt.IsZero() || other != otherBefore {
			t.Fatalf("the %s's end of the record = %+v and the other end %+v; want the stream's refusal with no moment of delivery, and the other end as it was: %+v",
				recipient, mine, other, otherBefore)
		}
	}
	return c
}

// keptCatchUpCase is the catch-up a ready of LEGION-1's architect writes, which names and claims
// one kept decision (keptCatchUp). Its finish forgets no decision it did not tell and hands none
// over to a fresh catch-up: the decision stays kept, and the delete of the row releases its claim.
func keptCatchUpCase(t *testing.T) *terminalCase {
	t.Helper()
	listener := streamRefusingStandIn(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}
	const ask = "dispatch://LEGION-1/ask/ask-terminal"
	keepDecision(t, pool, records, "LEGION-1", ask, clock.Now().Add(-time.Hour))
	keptCatchUp(t, pool, records, "LEGION-1", 1, clock.Now())
	rows := catchUpRows(t, pool, "LEGION-1")
	if len(rows) != 1 {
		t.Fatalf("%d catch-ups of LEGION-1, want the one the ready wrote", len(rows))
	}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: listener.publisher, supervisor: sup,
		project: "legion", engine: wakeEngine(records, nil, clock.Now)}
	c := standInCase(t, listener, runner, rows[0].ID, clock)
	rest := c.rest(t)
	c.committed = func(t *testing.T) {
		t.Helper()
		c.restIs(t, rest)
		if !noticeEnded(t, c.pool, c.id) {
			t.Fatalf("the logical notice of row %d did not end with its finish", c.id)
		}
		var claimedBy int64
		if err := c.pool.QueryRow(t.Context(), `select coalesce(claimed_by, 0) from parked_decisions where issue = 'LEGION-1' and ref = $1`,
			ask).Scan(&claimedBy); err != nil {
			t.Fatalf("read the kept decision %s: %v", ask, err)
		}
		if claimedBy != 0 {
			t.Fatalf("the kept decision %s is claimed by row %d after the catch-up's finish, want it kept and claimed by no row", ask, claimedBy)
		}
	}
	return c
}

// ownerStepTerminalCase is the owner-step of the open run of LEGION-208's acceptance (newEndCase).
// Its finish ends the run's notice at the finish's moment, and marks no session told.
func ownerStepTerminalCase(t *testing.T) *terminalCase {
	t.Helper()
	listener := streamRefusingStandIn(t)
	owner := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	id := enqueueNoticeRow(t, owner.pool, owner.records, owner.key, ownerStepOf("default", 1, 0), owner.at.Add(-time.Minute))
	c := standInCase(t, listener, ownerRunner(owner.pool, owner.records, listener.publisher, owner.sup, owner.clock.Now), id, owner.clock)
	rest := c.rest(t)
	c.committed = func(t *testing.T) {
		t.Helper()
		c.restIs(t, rest)
		if !noticeEnded(t, c.pool, c.id) {
			t.Fatalf("the logical notice of row %d did not end with its finish", c.id)
		}
		if ended, at := noticeEndedOf(t, c.pool, owner.key, 1), c.clock.Now().Truncate(time.Microsecond); !ended.Equal(at) {
			t.Fatalf("owner_notice_ended_at of the run = %s, want %s, the moment of the finish that ended the owner-step", ended, at)
		}
		var launch int64
		var session string
		if err := c.pool.QueryRow(t.Context(), `select owner_told_launch, owner_told_session from step_starts
			where issue = $1 and kind = 'step' and place = 5 and starts = 1`, owner.key).Scan(&launch, &session); err != nil {
			t.Fatalf("read the owner's told mark: %v", err)
		}
		if launch != 0 || session != "" {
			t.Fatalf("the run's owner is marked told (launch %d, session %q), want no mark: the owner-step reached no session", launch, session)
		}
	}
	return c
}

// terminalState is what a finish may commit beside its row's delete: the kept settlement, the
// record of a read of a pod no path can read (noticeReportSettlementState) and every pull
// request's record.
func terminalState(t *testing.T, pool *store.Pool) string {
	t.Helper()
	return noticeReportSettlementState(t, pool) + "\n" + pullRequestsState(t, pool)
}

// pullRequestsState is every pull request's record, one line each.
func pullRequestsState(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var pulls string
	if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(to_jsonb(p)::text, E'\n' order by p.issue), '') from pull_requests p`).Scan(&pulls); err != nil {
		t.Fatalf("read the pull requests' records: %v", err)
	}
	return pulls
}

// leaseOf is the lease that holds outbox row id, "" for a row gone or unleased.
func leaseOf(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var lease string
	if err := pool.QueryRow(t.Context(), `select coalesce((select lease_token from outbox where id = $1), '')`, id).Scan(&lease); err != nil {
		t.Fatalf("read the lease of outbox row %d: %v", id, err)
	}
	return lease
}

// dueAt is when outbox row id is due.
func dueAt(t *testing.T, pool *store.Pool, id int64) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&at); err != nil {
		t.Fatalf("read when outbox row %d is due: %v", id, err)
	}
	return at
}

// logicalNotice is the row of the logical notice outbox row id tells: the row a copy names
// (record.Notice.ResendOf), else id.
func logicalNotice(t *testing.T, pool *store.Pool, id int64) int64 {
	t.Helper()
	var logical int64
	if err := pool.QueryRow(t.Context(), `select coalesce((payload->>'resend_of')::bigint, id) from outbox where id = $1`, id).Scan(&logical); err != nil {
		t.Fatalf("read the logical notice of outbox row %d: %v", id, err)
	}
	return logical
}

// noticeEnded is whether the logical notice of row logical has ended (record.NoticeSendState).
func noticeEnded(t *testing.T, pool *store.Pool, logical int64) bool {
	t.Helper()
	var ended bool
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		state, err := record.NoticeSendState(ctx, tx, logical)
		ended = state.Ended
		return err
	}); err != nil {
		t.Fatalf("read the end of the logical notice of row %d: %v", logical, err)
	}
	return ended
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
	key := rig.keyOf(t, id)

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
			key := rig.keyOf(t, id)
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
