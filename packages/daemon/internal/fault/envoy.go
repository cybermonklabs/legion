package fault

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

const EnvoyBoundary Boundary = "envoy"

const (
	EnvoyPublish            Op = "envoy_publish"
	EnvoyPublishKept        Op = "envoy_publish_kept"
	EnvoyStatePublish       Op = "envoy_state_publish"
	EnvoyWorkerPublish      Op = "envoy_worker_publish"
	EnvoyRegistrationGet    Op = "envoy_registration_get"
	EnvoyRegistrationDelete Op = "envoy_registration_delete"
	EnvoyRoleLookup         Op = "envoy_role_lookup"
	EnvoyControllerProbe    Op = "envoy_controller_probe"
	EnvoyBootRoleLookup     Op = "envoy_boot_role_lookup"
	EnvoyMessageSend        Op = "envoy_message_send"
)

// EnvoyAnswer distinguishes successful answers that require different body
// reads, a probe redirect, EnvoyRoleRefusal, a 404 whose body must be read, and
// EnvoyRetryAfter, a publish's 429 whose wait must be read. Zero means none of these.
type EnvoyAnswer uint8

const (
	EnvoyWithBody EnvoyAnswer = iota + 1
	EnvoyKept
	EnvoyNoContent
	EnvoyRedirect
	EnvoyRoleRefusal
	EnvoyRetryAfter
)

// EnvoyStatus sorts the status of the listener's answer before a caller reads
// its body. In a role lookup a 404 selects the role-refusal body, which
// EnvoyRoleRefusalBody reads. EnvoyPublishFailure reads a publish's refusal.
func EnvoyStatus(op Op, status int) (EnvoyAnswer, Error) {
	// A 200 needs a body for every operation; only a kept publish accepts 202.
	if status == http.StatusOK {
		return EnvoyWithBody, Error{Boundary: EnvoyBoundary, Op: op}
	}
	if op == EnvoyPublishKept && status == http.StatusAccepted {
		return EnvoyKept, Error{Boundary: EnvoyBoundary, Op: op}
	}
	// The 429 is the one publish refusal its status alone sorts, and the caller keeps its
	// Retry-After even where the body cannot be read.
	publish := envoyPublishInput{status: status}
	if r := matchRule(op, envoyPublishRows[:], publish); r != nil && r.input == envoyRetryAfterRule {
		return EnvoyRetryAfter, classifyRuleValue(EnvoyBoundary, op, nil, r, publish)
	}

	r := matchRule(op, envoyStatusRows[:], status)
	var answer EnvoyAnswer
	if r != nil {
		switch r.input {
		case envoyNoContentRule:
			answer = EnvoyNoContent
		case envoyRoleRefusalRule:
			answer = EnvoyRoleRefusal
		case envoyRedirectRule:
			answer = EnvoyRedirect
		}
	}
	return answer, classifyRuleValue(EnvoyBoundary, op, nil, r, status)
}

// EnvoyRoleRefusalBody reads a role lookup's 404. A complete JSON object with
// a non-empty error is a readable refusal, even if an older listener omits the
// reason. Any other body tells neither caller whether the role has a holder.
func EnvoyRoleRefusalBody(op Op, body []byte, cut bool, readErr error) (listenerwire.RoleRefusal, Error) {
	if readErr != nil || cut {
		return listenerwire.RoleRefusal{}, *Unknown(EnvoyBoundary, op, readErr)
	}
	var refusal listenerwire.RoleRefusal
	if json.Unmarshal(body, &refusal) != nil || refusal.Error == "" {
		return listenerwire.RoleRefusal{}, *Unknown(EnvoyBoundary, op, nil)
	}
	return refusal, Error{Boundary: EnvoyBoundary, Op: op}
}

// EnvoyBootLookup sorts the status of the boot's failed role lookup, an outage's or a
// refusal's. It answers nil where the status shows the listener took the credential.
func EnvoyBootLookup(status int) *Error {
	return classifyRules(EnvoyBoundary, EnvoyBootRoleLookup, nil, envoyStatusRows[:], status)
}

const (
	EnvoyReceiptTimeout     = "receipt_timeout"
	EnvoyDeliveryFailed     = "delivery_failed"
	EnvoyUnresponsive       = "unresponsive"
	EnvoyHolderUnresponsive = "holder_unresponsive"
	EnvoyPublishDeniedCode  = "publish_denied"
	EnvoyMessageRefusedCode = "message_refused"
	EnvoyStreamRefusedCode  = listenerwire.CodeStreamRefused
	envoyHolderCapability   = "holder_capability"
)

// EnvoyDelivery carries the fields the listener returned about a failed role
// delivery. Class and Code distinguish the cases the caller acts on.
type EnvoyDelivery struct {
	Error
	Holder, EventID, Message string
}

// EnvoyPublishFailure sorts the listener's own refusals. A proxy's 404, 403,
// 400, 409, 413 or 504 without the listener's expected body is a plain failure.
// Capability takes precedence over a grant denial on the same 403. An op with
// no row of envoyPublishRows is Unknown.
func EnvoyPublishFailure(op Op, status int, body []byte, err error) EnvoyDelivery {
	input := parseEnvoyPublishInput(status, body)
	r := matchRule(op, envoyPublishRows[:], input)
	result := EnvoyDelivery{Error: classifyRuleValue(EnvoyBoundary, op, err, r, input)}
	switch result.Code {
	case EnvoyReceiptTimeout, EnvoyDeliveryFailed:
		result.Holder, result.EventID = input.sendFailure.Holder, input.sendFailure.EventID
	case envoyHolderCapability:
		result.Holder = input.capability.Holder
	case EnvoyPublishDeniedCode, EnvoyMessageRefusedCode, EnvoyStreamRefusedCode:
		result.Message = input.apiError.Error
	}
	return result
}

// EnvoyPublishFinal reports whether a publish refused with status is refused again however often
// it is sent: a 4xx that is no outage (httpoutage.Is names the 408 and the 429). It reads the
// status alone, so the refusals whose body or transport says another send can succeed are the
// caller's to except.
func EnvoyPublishFinal(status int) bool {
	return status >= http.StatusBadRequest && !httpoutage.Is(status)
}

type envoyPublishInput struct {
	status      int
	roleRefusal *listenerwire.RoleRefusal
	sendFailure *listenerwire.RoleSendFailure
	capability  *listenerwire.CapabilityRefusal
	apiError    *listenerwire.APIError
}

func parseEnvoyPublishInput(status int, body []byte) envoyPublishInput {
	input := envoyPublishInput{status: status}
	switch status {
	case http.StatusNotFound:
		input.roleRefusal = decodeEnvoyPublishAnswer[listenerwire.RoleRefusal](body)
	case http.StatusGatewayTimeout:
		input.sendFailure = decodeEnvoyPublishAnswer[listenerwire.RoleSendFailure](body)
	case http.StatusForbidden:
		input.capability = decodeEnvoyPublishAnswer[listenerwire.CapabilityRefusal](body)
		// The decodes are independent: a malformed capability field need not
		// invalidate an APIError, and a valid capability refusal wins.
		if !envoyCapabilityRefused(input) {
			input.apiError = decodeEnvoyPublishAnswer[listenerwire.APIError](body)
		}
	case http.StatusBadRequest, http.StatusConflict, http.StatusRequestEntityTooLarge:
		input.apiError = decodeEnvoyPublishAnswer[listenerwire.APIError](body)
	}
	return input
}

func decodeEnvoyPublishAnswer[T any](body []byte) *T {
	var answer T
	if json.Unmarshal(body, &answer) != nil {
		return nil
	}
	return &answer
}

func envoyCapabilityRefused(input envoyPublishInput) bool {
	return input.capability != nil && input.capability.Reason == "capability"
}

// EnvoyPublishDenied is the listener's own NATS grant denial, not a refusal
// of the caller's bearer or of the holder's delivery capability.
type EnvoyPublishDenied struct{ Message string }

func (e EnvoyPublishDenied) Error() string {
	return fmt.Sprintf("the listener's NATS grant denied the forward (%s)", e.Message)
}

// EnvoyMessageRefused is a message, subject or size the listener will not take.
type EnvoyMessageRefused struct {
	Status  int
	Message string
}

func (e EnvoyMessageRefused) Error() string {
	return fmt.Sprintf("the listener refused the message itself (%d: %s)", e.Status, e.Message)
}

// EnvoyStatePublishFailure reads the typed refusals of a publish. State
// events are published in sequence, so a row that can never be stored cannot
// hold the rest of that project's events. Retry everything else, including
// a bad bearer and a listener, bus or stream that is down or full.
func EnvoyStatePublishFailure(err error) Error {
	return classifyErrorValue(EnvoyBoundary, EnvoyStatePublish, err, envoyStateRows[:], err)
}

// EnvoyWorkerPublishFailure reads the typed refusals of a worker event's publish as
// EnvoyStatePublishFailure reads a state event's: the worker lane publishes a project's rows in
// their order (internal/record's outboxInOrder), so a row that can never be stored cannot hold
// the project's later worker events either.
func EnvoyWorkerPublishFailure(err error) Error {
	return classifyErrorValue(EnvoyBoundary, EnvoyWorkerPublish, err, envoyStateRows[:], err)
}

var envoyPublishRefusals = []rule[envoyPublishInput]{
	{input: "404 holder unresponsive", class: Transient, code: EnvoyHolderUnresponsive, matches: func(in envoyPublishInput) bool {
		return in.roleRefusal != nil && in.roleRefusal.Reason == roleholder.HolderLapsed && in.roleRefusal.HolderState == EnvoyUnresponsive
	}},
	{input: "404 no holder", class: Gone, code: "no_holder", matches: func(in envoyPublishInput) bool {
		return in.roleRefusal != nil && roleholder.IsNoHolderReason(string(in.roleRefusal.Reason))
	}},
	{input: "504 receipt_timeout or delivery_failed", class: Transient, matches: func(in envoyPublishInput) bool {
		return in.sendFailure != nil && (in.sendFailure.Reason == EnvoyReceiptTimeout || in.sendFailure.Reason == EnvoyDeliveryFailed)
	}, codeFrom: func(in envoyPublishInput) string { return in.sendFailure.Reason }},
	{input: "403 holder capability", class: CallerFault, code: envoyHolderCapability, matches: envoyCapabilityRefused},
	{input: "403 listener publish denied", class: Permanent, code: EnvoyPublishDeniedCode, matches: func(in envoyPublishInput) bool {
		return in.status == http.StatusForbidden && in.apiError != nil && strings.HasPrefix(in.apiError.Error, listenerwire.PublishDeniedPrefix)
	}},
	{input: "400 or 413 listener message refused", class: Permanent, code: EnvoyMessageRefusedCode, matches: func(in envoyPublishInput) bool {
		return (in.status == http.StatusBadRequest || in.status == http.StatusRequestEntityTooLarge) && in.apiError != nil && in.apiError.Error != ""
	}},
	{input: "409 stream refused", class: Permanent, code: EnvoyStreamRefusedCode, matches: func(in envoyPublishInput) bool {
		return in.status == http.StatusConflict && in.apiError != nil && in.apiError.Code == listenerwire.CodeStreamRefused
	}},
	{input: envoyRetryAfterRule, class: Transient, code: "429", matches: func(in envoyPublishInput) bool {
		return in.status == http.StatusTooManyRequests
	}},
}

var envoyPublishRows = [...]ruleRow[envoyPublishInput]{
	{EnvoyPublish, Architect, envoyPublishRefusals},
	{EnvoyPublishKept, Architect, envoyPublishRefusals},
}

// envoyLaneRefusals are the refusals that end a row of a lane that publishes a project's rows in
// order (EnvoyStatePublishFailure, EnvoyWorkerPublishFailure): the listener answers the same
// message the same way however often it is sent.
var envoyLaneRefusals = []rule[error]{
	{input: EnvoyPublishDeniedCode, class: Permanent, matches: func(err error) bool {
		var denied EnvoyPublishDenied
		return errors.As(err, &denied)
	}},
	{input: EnvoyMessageRefusedCode, class: Permanent, matches: func(err error) bool {
		var refused EnvoyMessageRefused
		return errors.As(err, &refused)
	}},
}

var envoyStateRows = [...]ruleRow[error]{
	{EnvoyStatePublish, Controller, envoyLaneRefusals},
	{EnvoyWorkerPublish, Controller, envoyLaneRefusals},
}

const (
	envoyNoContentRule   = "204"
	envoyRoleRefusalRule = "404 still needs its body"
	envoyRedirectRule    = "3xx not followed"
	envoyRetryAfterRule  = "429 names its wait"
)

var envoyRegistrationGone = rule[int]{input: "404", class: Gone, matches: envoyStatusIs(http.StatusNotFound)}

// The caller must read the body: a lapsed holder may be stalled rather than gone.
var envoyRoleRefusalStatus = rule[int]{
	input: envoyRoleRefusalRule, class: Transient, code: "404", matches: envoyStatusIs(http.StatusNotFound),
}

var envoyStatusRows = [...]ruleRow[int]{
	{EnvoyRegistrationGet, Architect, []rule[int]{envoyRegistrationGone}},
	{EnvoyRegistrationDelete, Architect, []rule[int]{
		{input: envoyNoContentRule, matches: envoyStatusIs(http.StatusNoContent)},
		envoyRegistrationGone,
	}},
	{EnvoyRoleLookup, Architect, []rule[int]{
		envoyRoleRefusalStatus,
		// A claim record the listener cannot decode is a lasting refusal, not an outage.
		{input: "listener outage", class: Transient, matches: listenerwire.Outage, codeFrom: strconv.Itoa},
		{input: "other refusal", class: Permanent, codeFrom: strconv.Itoa},
	}},
	// The boot asks one lookup only to learn whether the listener takes the daemon's credential.
	// FaultStatus is the listener's own lasting fault, which it answers only once that check
	// passed. Of the outages, only the listener's own and a gateway's or a limiter's can clear
	// while the boot waits; the rest come from something in front of the listener that is not it.
	{EnvoyBootRoleLookup, Log, []rule[int]{
		{input: "500, the listener's own fault after its credential check", matches: envoyStatusIs(listenerwire.FaultStatus)},
		{input: "429, 502, 503 or 504", class: Transient, matches: func(status int) bool {
			switch status {
			case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				return true
			}
			return false
		}, codeFrom: strconv.Itoa},
		{input: "other listener outage", class: Permanent, matches: listenerwire.Outage, codeFrom: strconv.Itoa},
		{input: "other refusal", class: Permanent, codeFrom: strconv.Itoa},
	}},
	{EnvoyControllerProbe, Controller, []rule[int]{
		envoyRoleRefusalStatus,
		// The liveness client follows no redirects and does not treat them as a death verdict.
		{input: envoyRedirectRule, class: Transient, matches: func(status int) bool {
			return status >= 300 && status < 400
		}, codeFrom: strconv.Itoa},
	}},
	// A direct message (notify's HTTPPublisher.Send). An outage (listenerwire.Outage, a 408 and a
	// 429 among them) may clear for a later send; any other 4xx, such as the listener's 404, refuses
	// that send again. An answer of neither kind is read as one a later send may outlast.
	{EnvoyMessageSend, Architect, []rule[int]{
		{input: "listener outage", class: Transient, matches: listenerwire.Outage, codeFrom: strconv.Itoa},
		{input: "other 4xx refusal", class: Permanent, matches: func(status int) bool {
			return status >= 400 && status < 500
		}, codeFrom: strconv.Itoa},
		{input: "other answer", class: Transient, codeFrom: strconv.Itoa},
	}},
}

func envoyStatusIs(want int) func(int) bool {
	return func(status int) bool { return status == want }
}

func envoyOperations() []Operation {
	return slices.Concat(
		ruleOperations(EnvoyBoundary, envoyPublishRows[:]),
		ruleOperations(EnvoyBoundary, envoyStateRows[:]),
		ruleOperations(EnvoyBoundary, envoyStatusRows[:]),
	)
}
