package fault

import (
	"crypto/tls"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/steprecord"
)

const DispatchBoundary Boundary = "dispatch"

const (
	DispatchWrite          Op = "write"
	DispatchStatus         Op = "write_status"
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
	DispatchHandoff        Op = "read_handoff"
	DispatchRoute          Op = "read_dispatch_route"
	DispatchChanges        Op = "read_artifact_changes"
	DispatchReviews        Op = "read_artifact_reviews"
	DispatchClaimHeld      Op = "read_claim_holder"
	DispatchClaimContended Op = "read_claim_contention"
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

func DispatchAccepted(status int) bool { return status/100 == 2 }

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
		if errors.As(err, &cert) || errors.As(err, &record) || TLSAlert(err) || errors.Is(err, http.ErrSchemeMismatch) {
			return &Error{DispatchBoundary, op, Permanent, "tls_configuration", err}
		}
		if op == DispatchTransport {
			return Unknown(DispatchBoundary, op, err)
		}
	}
	var noAnswer dispatchNoAnswer
	if (op == DispatchReach || op == DispatchCatchUp) && errors.As(err, &noAnswer) {
		return &Error{DispatchBoundary, op, Transient, "no_answer", err}
	}
	var answer dispatchAnswer
	if !errors.As(err, &answer) {
		return Unknown(DispatchBoundary, op, err)
	}
	status, code, message := answer.DispatchResponse()
	noRoute := status == http.StatusNotFound && code == "NOT_FOUND" && strings.HasPrefix(message, "no route for ")
	missingIssue := status == http.StatusNotFound && code == "ISSUE_NOT_FOUND"
	class := Transient
	recorded := code
	if recorded == "" {
		recorded = UnknownCode
	}
	if recorded == UnknownCode && (op == DispatchReach || httpoutage.Is(status)) {
		recorded = strconv.Itoa(status)
	}
	switch op {
	case DispatchWrite, DispatchStatus, DispatchMessage, DispatchRelease, DispatchArtifact, DispatchReach:
		class = dispatchWriteClass(status, code, message)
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
		if status == http.StatusNotFound && code == "ARTIFACT_NOT_FOUND" {
			class = Gone
		}
		if op == DispatchChanges && (noRoute || status == http.StatusMethodNotAllowed) {
			recorded = "route_unserved"
		}
	case DispatchClaimHeld:
		if status == http.StatusConflict && code == "ISSUE_CLAIMED" {
			recorded = "claim_held"
		} else {
			recorded = UnknownCode
		}
	case DispatchClaimContended:
		if status == http.StatusConflict && code == "CLAIM_CONTENDED" {
			recorded = "claim_contended"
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
// concurrent reparents stop. A Dispatch from before labels_add and
// expected_sequence refused those names, while current builds ignore unknown
// body members; the field names in that refusal let either side deploy first.
func dispatchWriteClass(status int, code, message string) Class {
	switch {
	case code == DispatchIssueChanged, code == "", status < 400, httpoutage.Is(status),
		status == http.StatusUnauthorized, status == http.StatusForbidden,
		status == http.StatusConflict && code == "PARENT_CONTENDED",
		status == http.StatusBadRequest && code == "INVALID_JSON" &&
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
	return []Operation{
		{DispatchBoundary, DispatchWrite, Architect, write},
		{DispatchBoundary, DispatchStatus, Architect, write},
		{DispatchBoundary, DispatchMessage, Architect, write},
		{DispatchBoundary, DispatchRelease, Architect, write},
		{DispatchBoundary, DispatchArtifact, Architect, write},
		{DispatchBoundary, DispatchDesignGates, Architect, []KnownError{{"404 ISSUE_NOT_FOUND", Permanent}, {"router 404", Transient}}},
		{DispatchBoundary, DispatchRoleHolders, Architect, []KnownError{{"404 ISSUE_NOT_FOUND or a coded 400", Permanent}, {"codeless 400 or router 404", Transient}}},
		{DispatchBoundary, DispatchRecord, Architect, record},
		{DispatchBoundary, DispatchPlan, Architect, record},
		{DispatchBoundary, DispatchReach, Log, append([]KnownError{{"TLS configuration", Permanent}, {"no answer", Transient}}, write...)},
		{DispatchBoundary, DispatchCatchUp, Log, []KnownError{{"outage", Transient}, {"other HTTP refusal", Permanent}}},
		{DispatchBoundary, DispatchTransport, Log, []KnownError{{"TLS configuration", Permanent}}},
		{DispatchBoundary, DispatchRead, Architect, []KnownError{{"404", Gone}}},
		{DispatchBoundary, DispatchHandoff, Architect, []KnownError{{"404 or final refusal", Gone}}},
		{DispatchBoundary, DispatchRoute, Architect, []KnownError{{"router 404", Gone}}},
		{DispatchBoundary, DispatchChanges, Architect, []KnownError{{"404 ARTIFACT_NOT_FOUND", Gone}, {"router 404 or 405", Transient}}},
		{DispatchBoundary, DispatchReviews, Architect, []KnownError{{"404 ARTIFACT_NOT_FOUND", Gone}}},
		{DispatchBoundary, DispatchClaimHeld, Architect, []KnownError{{"409 ISSUE_CLAIMED", Transient}}},
		{DispatchBoundary, DispatchClaimContended, Architect, []KnownError{{"409 CLAIM_CONTENDED", Transient}}},
	}
}
