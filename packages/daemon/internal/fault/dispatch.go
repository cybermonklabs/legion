package fault

import (
	"cmp"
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
	DispatchStatus          Op = "write_status"
	DispatchStatusAt        Op = "write_status_at_reading"
	DispatchMessage         Op = "post_message"
	DispatchRelease         Op = "release_claim"
	DispatchDesignGates     Op = "publish_design_gates"
	DispatchRoleHolders     Op = "publish_role_holders"
	DispatchRecord          Op = "publish_step_record"
	DispatchPlan            Op = "publish_plan_record"
	DispatchArtifact        Op = "attach_message_artifact"
	DispatchReach           Op = "reach_dispatch"
	DispatchCatchUp         Op = "catch_up_issue"
	DispatchTransport       Op = "dispatch_transport"
	DispatchRead            Op = "read_dispatch"
	DispatchIssueRow        Op = "read_issue_row"
	DispatchListedEvents    Op = "read_listed_issue_events"
	DispatchHandoff         Op = "read_handoff"
	DispatchRoute           Op = "read_dispatch_route"
	DispatchRouteAtV2       Op = "read_dispatch_route_v2"
	DispatchChanges         Op = "read_artifact_changes"
	DispatchReviews         Op = "read_artifact_reviews"
	DispatchArtifactToken   Op = "read_artifact_token"
	DispatchUploadOver      Op = "upload_artifact_over"
	DispatchCloseWait       Op = "publish_close_wait"
	DispatchClaimHeld       Op = "read_claim_holder"
	DispatchClaimContended  Op = "read_claim_contention"
	DispatchAdmissionBlocks Op = "read_admission_blocks"
	DispatchKeyReused       Op = "read_key_reused"
)

const DispatchChildStatusRefusal Op = "read_child_status_refusal"

// dispatchAnswer lets the Dispatch client keep its wire error type. Its
// accessor reports the fields unchanged; only this policy interprets them.
type dispatchAnswer interface {
	DispatchResponse() (status int, code, message string)
}

type dispatchNoAnswer interface {
	DispatchNoAnswer()
}

// dispatchKeyedAnswer names the keyed layer's codes from the client's generated constants
// (DispatchKeyedCodes), so the write rules can read them with no copy of their spellings.
type dispatchKeyedAnswer interface {
	DispatchKeyedCodes() DispatchKeyedCodes
}

// DispatchIssueChanged identifies a conditional status write whose issue
// moved after the read. The caller can reread it before the next write.
const DispatchIssueChanged = "ISSUE_CHANGED"

// DispatchWriteIDTaken is the 409 a marked status write (the Dispatch client's SetStatusMarked)
// answers when an event already carries its UUID, on that issue or another: Dispatch stores a
// given UUID on at most one event, so the write wrote nothing
// (packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_status-writes+post.go, which
// answers apicode.WriteIDTaken). Dispatch judges the request's fence first, so the event that
// carries the UUID stands at or below the request's sequence, or on another issue. Keep the
// spelling in sync with it.
const DispatchWriteIDTaken = "WRITE_ID_TAKEN"

// DispatchIssueNotFound is the 404 from an issue handler, not from the router.
// A design-gates publication ends when its issue is missing but retries when
// an older Dispatch has no route for the write.
const DispatchIssueNotFound = "ISSUE_NOT_FOUND"

// DispatchArtifactNotFound is the 404 from an artifact handler when the
// requested artifact does not exist.
const DispatchArtifactNotFound = "ARTIFACT_NOT_FOUND"

// DispatchPreconditionFailed is the 409 a document write answers when the
// token it names is not the one that stands (preconditionBody in
// packages/envoy's Dispatch api). Keep the spelling in sync with it.
const DispatchPreconditionFailed = "PRECONDITION_FAILED"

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

// DispatchNotFound under /api/v1, or DispatchNoRoute under /api/v2, with DispatchNoRoutePrefix
// identifies a router 404. Dispatch uses it when no handler ran, including during a rollout. A
// handler can also return NOT_FOUND, but with a different message. Keep these spellings in sync
// with the router in packages/envoy (routes/router.go, writeNoRoute).
const (
	DispatchNotFound      = "NOT_FOUND"
	DispatchNoRoute       = "NO_ROUTE"
	DispatchNoRoutePrefix = "no route for "
)

// DispatchInvalidJSON can report a field an older server does not recognize.
const DispatchInvalidJSON = "INVALID_JSON"

const (
	DispatchRouteUnserved        = "route_unserved"
	DispatchClaimHeldCode        = "claim_held"
	DispatchClaimContendedResult = "claim_contended"
	DispatchLeftOutOfListing     = "left_out_of_listing"
	DispatchKeyReusedCode        = "key_reused"
)

func DispatchAccepted(status int) bool { return accepted(status) }

// DispatchAdmissionBlocksAnswer sorts the answer to the admission block read `legion rank-readers`
// makes without the Dispatch client by its status alone. NoFault takes the answer.
func DispatchAdmissionBlocksAnswer(status int) Class {
	return matchRule(DispatchAdmissionBlocks, dispatchRows[:], dispatchInput{status: status}).class
}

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

type dispatchInput struct {
	status        int
	code, message string
	tls, noAnswer bool
	keys          DispatchKeyedCodes
}

func (a dispatchInput) missingIssue() bool {
	return a.status == http.StatusNotFound && a.code == DispatchIssueNotFound
}

func (a dispatchInput) noRoute() bool {
	return a.status == http.StatusNotFound && (a.code == DispatchNotFound || a.code == DispatchNoRoute) &&
		strings.HasPrefix(a.message, DispatchNoRoutePrefix)
}

func (a dispatchInput) noRouteAtV2() bool {
	return a.status == http.StatusNotFound && a.code == DispatchNoRoute
}

func (a dispatchInput) recordedCode(op Op) string {
	if a.code == "" || a.code == UnknownCode {
		if op == DispatchReach || httpoutage.Is(a.status) {
			return strconv.Itoa(a.status)
		}
		return UnknownCode
	}
	return a.code
}

func dispatchConflict(class Class, wire, recorded string) rule[dispatchInput] {
	return rule[dispatchInput]{input: "409 " + wire, class: class, code: recorded, matches: func(a dispatchInput) bool {
		return a.status == http.StatusConflict && a.code == wire
	}}
}

var (
	dispatchTLS = rule[dispatchInput]{input: "TLS configuration", class: Permanent, code: "tls_configuration",
		matches: func(a dispatchInput) bool { return a.tls }}
	dispatchFinalWrite      = rule[dispatchInput]{input: "coded refusal ending the write", class: Permanent, matches: dispatchWriteFinal}
	dispatchOther           = rule[dispatchInput]{input: "other HTTP answer", class: Transient}
	dispatchUnrecognized    = rule[dispatchInput]{input: "unrecognized answer", class: Transient, code: UnknownCode}
	dispatchMissingArtifact = rule[dispatchInput]{input: "404 ARTIFACT_NOT_FOUND", class: Gone, matches: func(a dispatchInput) bool {
		return a.status == http.StatusNotFound && a.code == DispatchArtifactNotFound
	}}
	dispatchWriteRules  = []rule[dispatchInput]{dispatchFinalWrite, dispatchOther}
	dispatchRecordRules = []rule[dispatchInput]{
		// STEP_WRITER means the route and daemon disagree: the daemon always writes as its own session.
		{input: "missing issue, final 400, STEP_WRITER or record of another issue", class: Permanent, matches: func(a dispatchInput) bool {
			return a.missingIssue() || a.status == http.StatusBadRequest && dispatchWriteFinal(a) ||
				a.status == http.StatusForbidden && a.code == steprecord.CodeWriter ||
				a.status == http.StatusConflict && (a.code == steprecord.CodeOtherIssue || a.code == steprecord.CodePlanOtherIssue)
		}},
		dispatchOther,
	}
)

// A rule without code or codeFrom records Dispatch's code, not rule.input;
// if Dispatch names none, it uses the HTTP status for reach or outage answers and UnknownCode otherwise.
var dispatchRows = [...]ruleRow[dispatchInput]{
	{DispatchStatus, Architect, dispatchWriteRules},
	{DispatchStatusAt, Log, []rule[dispatchInput]{
		dispatchConflict(CallerFault, DispatchIssueChanged, DispatchIssueChanged),
		{input: "other Dispatch answer", class: Permanent},
	}},
	{DispatchChildStatusRefusal, Architect, []rule[dispatchInput]{
		dispatchConflict(Permanent, DispatchForeignChildOpen, DispatchForeignChildOpen),
		dispatchConflict(Permanent, DispatchParentStatusConflict, DispatchParentStatusConflict),
		dispatchUnrecognized,
	}},
	{DispatchMessage, Architect, dispatchWriteRules},
	{DispatchRelease, Architect, dispatchWriteRules},
	{DispatchArtifact, Architect, dispatchWriteRules},
	{DispatchDesignGates, Architect, []rule[dispatchInput]{
		{input: "404 ISSUE_NOT_FOUND", class: Permanent, matches: dispatchInput.missingIssue},
		dispatchOther,
	}},
	{DispatchRoleHolders, Architect, []rule[dispatchInput]{
		// A coded 400 is the daemon's set, not a codeless proxy answer.
		{input: "404 ISSUE_NOT_FOUND or a coded 400", class: Permanent, matches: func(a dispatchInput) bool {
			return a.missingIssue() || a.status == http.StatusBadRequest && a.code != ""
		}},
		dispatchOther,
	}},
	{DispatchRecord, Architect, dispatchRecordRules},
	{DispatchPlan, Architect, dispatchRecordRules},
	{DispatchReach, Controller, []rule[dispatchInput]{
		dispatchTLS,
		{input: "no answer", class: Transient, code: "no_answer", matches: func(a dispatchInput) bool { return a.noAnswer }},
		dispatchFinalWrite, dispatchOther,
	}},
	{DispatchCatchUp, Architect, []rule[dispatchInput]{
		// A root gets bounded attempts on a server outage, not on a credential refusal.
		{input: "outage", class: Transient, matches: func(a dispatchInput) bool { return httpoutage.Is(a.status) }},
		{input: "other HTTP refusal", class: Permanent},
	}},
	{DispatchTransport, Controller, []rule[dispatchInput]{dispatchTLS}},
	{DispatchRead, Architect, []rule[dispatchInput]{
		{input: "404", class: Gone, matches: func(a dispatchInput) bool { return a.status == http.StatusNotFound }},
		dispatchOther,
	}},
	{DispatchHandoff, Architect, []rule[dispatchInput]{
		// A final refusal or a 404 means no handoff record can be used.
		{input: "404 or final refusal", class: Gone, matches: func(a dispatchInput) bool {
			return a.status == http.StatusNotFound || dispatchWriteFinal(a)
		}},
		dispatchOther,
	}},
	{DispatchRoute, Architect, []rule[dispatchInput]{
		{input: "router 404", class: Gone, matches: dispatchInput.noRoute},
		dispatchOther,
	}},
	// Only the router answers NO_ROUTE, so its 404 under /api/v2 needs no reading of the message.
	{DispatchRouteAtV2, Architect, []rule[dispatchInput]{
		{input: "router 404 NO_ROUTE", class: Gone, matches: dispatchInput.noRouteAtV2},
		dispatchOther,
	}},
	{DispatchChanges, Architect, []rule[dispatchInput]{
		dispatchMissingArtifact,
		{input: "router 404 or 405", class: Transient, code: DispatchRouteUnserved, matches: func(a dispatchInput) bool {
			return a.noRoute() || a.status == http.StatusMethodNotAllowed
		}},
		dispatchOther,
	}},
	{DispatchReviews, Architect, []rule[dispatchInput]{dispatchMissingArtifact, dispatchOther}},
	// Only the slug's own 404 is a document never written; a router 404 is not.
	{DispatchArtifactToken, Architect, []rule[dispatchInput]{dispatchMissingArtifact, dispatchOther}},
	// The caller writes again over the token the refusal names.
	{DispatchUploadOver, Architect, []rule[dispatchInput]{
		dispatchConflict(CallerFault, DispatchPreconditionFailed, DispatchPreconditionFailed),
		dispatchUnrecognized,
	}},
	// A refused close-wait.md is logged, and the issue's record keeps its wait. A stale token is no
	// such refusal: the caller writes again on a stale token, over the token the refusal names, and
	// a token refused twice runs the row again, which reads the token afresh.
	{DispatchCloseWait, Log, []rule[dispatchInput]{
		dispatchConflict(Transient, DispatchPreconditionFailed, DispatchPreconditionFailed),
		dispatchFinalWrite, dispatchOther,
	}},
	{DispatchClaimHeld, Architect, []rule[dispatchInput]{
		dispatchConflict(Transient, DispatchIssueClaimed, DispatchClaimHeldCode),
		dispatchUnrecognized,
	}},
	{DispatchClaimContended, Architect, []rule[dispatchInput]{
		dispatchConflict(Transient, DispatchClaimContendedCode, DispatchClaimContendedResult),
		dispatchUnrecognized,
	}},
	{DispatchIssueRow, Architect, []rule[dispatchInput]{
		{input: "404 ISSUE_NOT_FOUND", class: Gone, matches: dispatchInput.missingIssue, code: DispatchIssueNotFound},
		{input: "status under 400 or outage", class: Transient, matches: func(a dispatchInput) bool {
			return a.status < http.StatusBadRequest || httpoutage.Is(a.status)
		}, codeFrom: func(a dispatchInput) string {
			if a.code == "" && httpoutage.Is(a.status) {
				return strconv.Itoa(a.status)
			}
			return cmp.Or(a.code, UnknownCode)
		}},
		{input: "other refusal", class: Permanent, codeFrom: func(a dispatchInput) string { return cmp.Or(a.code, UnknownCode) }},
	}},
	// A listing's read of one recorded issue's event log. A 5xx, coded or not, can be about that
	// one log, so the listing leaves the issue out of its admission and reads it again after the
	// boot. Every other answer fails the listing.
	{DispatchListedEvents, Log, []rule[dispatchInput]{
		{input: "5xx", class: Transient, code: DispatchLeftOutOfListing, matches: func(a dispatchInput) bool {
			return a.status >= http.StatusInternalServerError
		}},
		dispatchOther,
	}},
	// `legion rank-readers` reads the admission blocks once, and reads the body of a 200 alone
	// (DispatchAdmissionBlocksAnswer).
	{DispatchAdmissionBlocks, Log, []rule[dispatchInput]{
		{input: "200", matches: func(a dispatchInput) bool { return a.status == http.StatusOK }},
		dispatchOther,
	}},
	// A keyed message post Dispatch refused under KEY_REUSED: an earlier attempt under the key may
	// have posted before the body changed, so the caller reads its marker again rather than drop it.
	{DispatchKeyReused, Log, []rule[dispatchInput]{
		{input: "KEY_REUSED", class: Transient, code: DispatchKeyReusedCode, matches: func(a dispatchInput) bool {
			return a.code != "" && a.code == a.keys.Reused
		}},
		dispatchUnrecognized,
	}},
}

// Dispatch sorts the same refusal differently for each operation. In
// particular, a route missing during rollout must not discard a publication
// that will succeed once the new Dispatch starts answering.
func Dispatch(op Op, err error) *Error {
	if err == nil {
		return &Error{Boundary: DispatchBoundary, Op: op}
	}
	input := dispatchInput{tls: (op == DispatchReach || op == DispatchTransport) && dispatchTLSFailure(err)}
	if !input.tls {
		var noAnswer dispatchNoAnswer
		var answer dispatchAnswer
		if op == DispatchReach && errors.As(err, &noAnswer) {
			input.noAnswer = true
		} else if errors.As(err, &answer) {
			input.status, input.code, input.message = answer.DispatchResponse()
			if keyed, ok := answer.(dispatchKeyedAnswer); ok {
				input.keys = keyed.DispatchKeyedCodes()
			}
		} else {
			return Unknown(DispatchBoundary, op, err)
		}
	}
	r := matchRule(op, dispatchRows[:], input)
	if r == nil {
		return Unknown(DispatchBoundary, op, err)
	}
	code := r.code
	if r.codeFrom != nil {
		code = r.codeFrom(input)
	} else if code == "" {
		code = input.recordedCode(op)
	}
	return &Error{DispatchBoundary, op, r.class, code, err}
}

func dispatchTLSFailure(err error) bool {
	// TLS configuration wins over an outage of a joined read at boot.
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	return errors.As(err, &cert) || errors.As(err, &record) || tlsalert.In(err) || errors.Is(err, http.ErrSchemeMismatch)
}

// A 401/403 says nothing about the write: an operator can restore the token.
// A codeless 4xx is from whatever stands in front of Dispatch. ISSUE_CHANGED
// and PARENT_CONTENDED applied nothing, and retry after a fresh read or once
// concurrent reparents stop. KEY_IN_FLIGHT is the key's first request still
// running, and KEY_COMMITTED an outcome the write's own contract reads, not a
// refusal. Unknown-field refusals for labels_add or expected_sequence let
// either side deploy first.
func dispatchWriteFinal(a dispatchInput) bool {
	return !(a.code == DispatchIssueChanged || a.code == "" || a.status < http.StatusBadRequest || httpoutage.Is(a.status) ||
		a.status == http.StatusUnauthorized || a.status == http.StatusForbidden ||
		a.status == http.StatusConflict && a.code == DispatchParentContended ||
		a.status == http.StatusConflict && (a.code == a.keys.InFlight || a.code == a.keys.Committed) ||
		a.status == http.StatusBadRequest && a.code == DispatchInvalidJSON &&
			(strings.Contains(a.message, `unknown field "labels_add"`) || strings.Contains(a.message, `unknown field "expected_sequence"`)))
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
	return ruleOperations(DispatchBoundary, dispatchRows[:])
}
