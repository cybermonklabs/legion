package fault

import (
	"crypto/tls"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/envoy/tlsalert"
)

const DispatchBoundary Boundary = "dispatch"

const (
	DispatchStatus         Op = "write_status"
	DispatchStatusAt       Op = "write_status_at_reading"
	DispatchMessage        Op = "post_message"
	DispatchRelease        Op = "release_claim"
	DispatchDesignGates    Op = "publish_design_gates"
	DispatchRoleHolders    Op = "publish_role_holders"
	DispatchRecord         Op = "publish_step_record"
	DispatchPlan           Op = "publish_plan_record"
	DispatchArtifact       Op = "attach_message_artifact"
	DispatchReach          Op = "reach_dispatch"
	DispatchCatchUp        Op = "catch_up_issue"
	DispatchTransport      Op = "dispatch_transport"
	DispatchRead           Op = "read_dispatch"
	DispatchIssueRow       Op = "read_issue_row"
	DispatchHandoff        Op = "read_handoff"
	DispatchRoute          Op = "read_dispatch_route"
	DispatchChanges        Op = "read_artifact_changes"
	DispatchReviews        Op = "read_artifact_reviews"
	DispatchClaimHeld      Op = "read_claim_holder"
	DispatchClaimContended Op = "read_claim_contention"
)

const (
	DispatchChildStatusRefusal Op = "read_child_status_refusal"
	DispatchKeyedWrite         Op = "write_under_key"
)

// dispatchAnswer lets the Dispatch client keep its wire error type. Its
// accessor reports the fields unchanged; only this policy interprets them.
type dispatchAnswer interface {
	DispatchResponse() (status int, code, message string)
}

type dispatchNoAnswer interface {
	DispatchNoAnswer()
}

// DispatchIssueChanged identifies a conditional status write whose issue
// moved after the read. The caller can reread it before the next write.
const DispatchIssueChanged = "ISSUE_CHANGED"

// DispatchIssueNotFound is the 404 from an issue handler, not from the router.
// A design-gates publication ends when its issue is missing but retries when
// an older Dispatch has no route for the write.
const DispatchIssueNotFound = "ISSUE_NOT_FOUND"

// DispatchArtifactNotFound is the 404 from an artifact handler when the
// requested artifact does not exist.
const DispatchArtifactNotFound = "ARTIFACT_NOT_FOUND"

// DispatchIssueClaimed and DispatchClaimContendedCode are the two 409s a
// claim release can retry. The first means the holder still holds the claim.
// The second means the holder changed twice while the request ran, and
// Dispatch applied nothing.
const (
	DispatchIssueClaimed       = "ISSUE_CLAIMED"
	DispatchClaimContendedCode = "CLAIM_CONTENDED"
)

// DispatchParentContended means a concurrent reparent moved the parent at
// every attempt to lock it. The issue PATCH applied nothing.
const DispatchParentContended = "PARENT_CONTENDED"

const (
	DispatchForeignChildOpen     = "FOREIGN_CHILD_OPEN"
	DispatchParentStatusConflict = "PARENT_STATUS_CONFLICT"
)

// DispatchNotFound with DispatchNoRoutePrefix identifies a router 404.
// Dispatch uses it when no handler ran, including during a rollout. A
// handler can also return NOT_FOUND, but with a different message. Keep
// these spellings in sync with the router in packages/envoy.
const (
	DispatchNotFound      = "NOT_FOUND"
	DispatchNoRoutePrefix = "no route for "
)

// DispatchInvalidJSON can report a field an older server does not recognize.
const DispatchInvalidJSON = "INVALID_JSON"

const (
	DispatchRouteUnserved        = "route_unserved"
	DispatchClaimHeldCode        = "claim_held"
	DispatchClaimContendedResult = "claim_contended"
)

func DispatchAccepted(status int) bool { return accepted(status) }

// FormatDispatchError keeps the message alone when the wire answer has no code.
func FormatDispatchError(code, message string) string {
	if code == "" {
		return message
	}
	return code + ": " + message
}

// FormatDispatchRefusal names the wire status and, when present, its code.
func FormatDispatchRefusal(status int, code string) string {
	label := strconv.Itoa(status)
	if code == "" {
		return label
	}
	return label + " " + code
}

type DispatchKeyedVerdict uint8

const (
	DispatchKeyUnsettled DispatchKeyedVerdict = iota
	DispatchKeyLanded
	DispatchKeyRefused
	DispatchKeyCommitted
)

// DispatchKeyedCodes comes from the generated client constants so the policy
// does not have to keep its own copy of the wire spellings.
type DispatchKeyedCodes struct {
	Reused, InFlight, Committed string
}

func DispatchKeyedAnswer(status int, code string, echoed, replayed bool, keys DispatchKeyedCodes) DispatchKeyedVerdict {
	switch {
	case status == 0 || !echoed:
		return DispatchKeyUnsettled
	case accepted(status):
		return DispatchKeyLanded
	case status/100 == 3:
		return DispatchKeyUnsettled
	// The keyed layer releases the key on a 401, which can follow a commit.
	case status == http.StatusUnauthorized, httpoutage.Is(status),
		status == http.StatusConflict && code == keys.InFlight:
		return DispatchKeyUnsettled
	case code == keys.Committed:
		return DispatchKeyCommitted
	case replayed:
		return DispatchKeyRefused
	case status < http.StatusBadRequest:
		return DispatchKeyUnsettled
	case code == keys.Reused:
		return DispatchKeyRefused
	// A fresh in-flight answer is not a handler's stored refusal.
	case code == keys.InFlight:
		return DispatchKeyUnsettled
	default:
		return DispatchKeyRefused
	}
}

type dispatchIssueRowAnswer struct {
	status int
	code   string
}

var dispatchIssueRowRules = []ruleRow[dispatchIssueRowAnswer]{
	{DispatchIssueRow, Architect, []rule[dispatchIssueRowAnswer]{
		{input: "404 ISSUE_NOT_FOUND", class: Gone, matches: func(a dispatchIssueRowAnswer) bool {
			return a.status == http.StatusNotFound && a.code == DispatchIssueNotFound
		}, code: DispatchIssueNotFound},
		{input: "status under 400 or outage", class: Transient, matches: func(a dispatchIssueRowAnswer) bool {
			return a.status < http.StatusBadRequest || httpoutage.Is(a.status)
		}, codeFrom: func(a dispatchIssueRowAnswer) string {
			if a.code == "" && httpoutage.Is(a.status) {
				return strconv.Itoa(a.status)
			}
			return a.code
		}},
		{input: "other 4xx", class: Permanent, codeFrom: func(a dispatchIssueRowAnswer) string { return a.code }},
	}},
}

// Dispatch sorts the same refusal differently for each operation. In
// particular, a route missing during rollout must not discard a publication
// that will succeed once the new Dispatch starts answering.
func Dispatch(op Op, err error) *Error {
	if err == nil {
		return &Error{Boundary: DispatchBoundary, Op: op}
	}
	if op == DispatchTransport || op == DispatchReach {
		// A certificate failure, TLS alert, wrong TLS record, or HTTPS to a
		// plain HTTP port wins over an outage of a joined read at boot.
		var cert *tls.CertificateVerificationError
		var record tls.RecordHeaderError
		if errors.As(err, &cert) || errors.As(err, &record) || tlsalert.In(err) || errors.Is(err, http.ErrSchemeMismatch) {
			return &Error{DispatchBoundary, op, Permanent, "tls_configuration", err}
		}
		if op == DispatchTransport {
			return Unknown(DispatchBoundary, op, err)
		}
	}
	var noAnswer dispatchNoAnswer
	if op == DispatchReach && errors.As(err, &noAnswer) {
		return &Error{DispatchBoundary, op, Transient, "no_answer", err}
	}
	var answer dispatchAnswer
	if !errors.As(err, &answer) {
		return Unknown(DispatchBoundary, op, err)
	}
	status, code, message := answer.DispatchResponse()
	if op == DispatchIssueRow {
		return classifyRules(DispatchBoundary, op, err, dispatchIssueRowRules, dispatchIssueRowAnswer{status, code})
	}
	noRoute := status == http.StatusNotFound && code == DispatchNotFound && strings.HasPrefix(message, DispatchNoRoutePrefix)
	missingIssue := status == http.StatusNotFound && code == DispatchIssueNotFound
	class := Transient
	recorded := code
	if recorded == "" {
		recorded = UnknownCode
	}
	if recorded == UnknownCode && (op == DispatchReach || httpoutage.Is(status)) {
		recorded = strconv.Itoa(status)
	}
	switch op {
	case DispatchStatus, DispatchMessage, DispatchRelease, DispatchArtifact, DispatchReach:
		class = dispatchWriteClass(status, code, message)
	case DispatchStatusAt:
		class = Permanent
		if status == http.StatusConflict && code == DispatchIssueChanged {
			class = CallerFault
		}
	case DispatchChildStatusRefusal:
		if status == http.StatusConflict && (code == DispatchForeignChildOpen || code == DispatchParentStatusConflict) {
			class = Permanent
		} else {
			recorded = UnknownCode
		}
	case DispatchHandoff:
		// Handoff completion calls both a coded final refusal and any 404
		// a missing record. Other failures ask the worker to try again.
		if status == http.StatusNotFound || dispatchWriteClass(status, code, message) == Permanent {
			class = Gone
		}
	case DispatchDesignGates:
		if missingIssue {
			class = Permanent
		}
	case DispatchRoleHolders:
		// A coded 400 is the daemon's set, not a codeless proxy answer.
		if missingIssue || status == http.StatusBadRequest && code != "" {
			class = Permanent
		}
	case DispatchRecord, DispatchPlan:
		// The daemon always writes as its own session. STEP_WRITER means the
		// route and daemon disagree, not a token an operator can restore.
		if missingIssue || status == http.StatusBadRequest && dispatchWriteClass(status, code, message) == Permanent ||
			status == http.StatusForbidden && code == steprecord.CodeWriter ||
			status == http.StatusConflict && (code == steprecord.CodeOtherIssue || code == steprecord.CodePlanOtherIssue) {
			class = Permanent
		}
	case DispatchRead:
		if status == http.StatusNotFound {
			class = Gone
		}
	case DispatchRoute:
		if noRoute {
			class = Gone
		}
	case DispatchChanges, DispatchReviews:
		if status == http.StatusNotFound && code == DispatchArtifactNotFound {
			class = Gone
		}
		if op == DispatchChanges && (noRoute || status == http.StatusMethodNotAllowed) {
			recorded = DispatchRouteUnserved
		}
	case DispatchClaimHeld:
		if status == http.StatusConflict && code == DispatchIssueClaimed {
			recorded = DispatchClaimHeldCode
		} else {
			recorded = UnknownCode
		}
	case DispatchClaimContended:
		if status == http.StatusConflict && code == DispatchClaimContendedCode {
			recorded = DispatchClaimContendedResult
		} else {
			recorded = UnknownCode
		}
	case DispatchCatchUp:
		// A root gets bounded attempts on a server outage, not on a
		// credential refusal. Keep the latter as Dispatch's answer.
		if !httpoutage.Is(status) {
			class = Permanent
		}
	}
	return &Error{DispatchBoundary, op, class, recorded, err}
}

// A 401/403 says nothing about the write: an operator can restore the token.
// A codeless 4xx is from whatever stands in front of Dispatch. ISSUE_CHANGED
// and PARENT_CONTENDED applied nothing, and retry after a fresh read or once
// concurrent reparents stop. Unknown-field refusals for labels_add or
// expected_sequence let either side deploy first.
func dispatchWriteClass(status int, code, message string) Class {
	switch {
	case code == DispatchIssueChanged, code == "", status < 400, httpoutage.Is(status),
		status == http.StatusUnauthorized, status == http.StatusForbidden,
		status == http.StatusConflict && code == DispatchParentContended,
		status == http.StatusBadRequest && code == DispatchInvalidJSON &&
			(strings.Contains(message, `unknown field "labels_add"`) || strings.Contains(message, `unknown field "expected_sequence"`)):
		return Transient
	default:
		return Permanent
	}
}

// DispatchRoleHoldersRejection separates a bad set, logged as an error, from
// a missing issue, which is logged as a warning.
func DispatchRoleHoldersRejection(status int) Class {
	if status == http.StatusBadRequest {
		return CallerFault
	}
	return Gone
}

func dispatchOperations() []Operation {
	write := []KnownError{{"coded 4xx refusing the write", Permanent}, {"outage, credentials, contention or newer field", Transient}}
	record := []KnownError{{"missing issue, final 400, STEP_WRITER or record of another issue", Permanent}}
	return append([]Operation{
		{DispatchBoundary, DispatchStatus, Architect, write},
		{DispatchBoundary, DispatchStatusAt, Log, []KnownError{{"409 ISSUE_CHANGED", CallerFault}, {"other Dispatch answer", Permanent}}},
		{DispatchBoundary, DispatchChildStatusRefusal, Architect, []KnownError{{"409 " + DispatchForeignChildOpen, Permanent}, {"409 " + DispatchParentStatusConflict, Permanent}}},
		{DispatchBoundary, DispatchKeyedWrite, Architect, []KnownError{
			{"no matching echo, redirect, 401, outage or key in flight", Transient},
			{"committed transaction with lost answer", Transient},
			{"replayed, stored or key reuse refusal", Permanent},
		}},
		{DispatchBoundary, DispatchMessage, Architect, write},
		{DispatchBoundary, DispatchRelease, Architect, write},
		{DispatchBoundary, DispatchArtifact, Architect, write},
		{DispatchBoundary, DispatchDesignGates, Architect, []KnownError{{"404 ISSUE_NOT_FOUND", Permanent}, {"router 404", Transient}}},
		{DispatchBoundary, DispatchRoleHolders, Architect, []KnownError{{"404 ISSUE_NOT_FOUND or a coded 400", Permanent}, {"codeless 400 or router 404", Transient}}},
		{DispatchBoundary, DispatchRecord, Architect, record},
		{DispatchBoundary, DispatchPlan, Architect, record},
		{DispatchBoundary, DispatchReach, Controller, append([]KnownError{{"TLS configuration", Permanent}, {"no answer", Transient}}, write...)},
		{DispatchBoundary, DispatchCatchUp, Architect, []KnownError{{"outage", Transient}, {"other HTTP refusal", Permanent}}},
		{DispatchBoundary, DispatchTransport, Controller, []KnownError{{"TLS configuration", Permanent}}},
		{DispatchBoundary, DispatchRead, Architect, []KnownError{{"404", Gone}}},
		{DispatchBoundary, DispatchHandoff, Architect, []KnownError{{"404 or final refusal", Gone}}},
		{DispatchBoundary, DispatchRoute, Architect, []KnownError{{"router 404", Gone}}},
		{DispatchBoundary, DispatchChanges, Architect, []KnownError{{"404 ARTIFACT_NOT_FOUND", Gone}, {"router 404 or 405", Transient}}},
		{DispatchBoundary, DispatchReviews, Architect, []KnownError{{"404 ARTIFACT_NOT_FOUND", Gone}}},
		{DispatchBoundary, DispatchClaimHeld, Architect, []KnownError{{"409 ISSUE_CLAIMED", Transient}}},
		{DispatchBoundary, DispatchClaimContended, Architect, []KnownError{{"409 CLAIM_CONTENDED", Transient}}},
	}, ruleOperations(DispatchBoundary, dispatchIssueRowRules)...)
}
