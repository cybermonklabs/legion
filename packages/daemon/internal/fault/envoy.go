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

type EnvoyAnswer uint8

const (
	EnvoyWithBody EnvoyAnswer = iota + 1
	EnvoyKept
	EnvoyNoContent
	EnvoyRedirect
	EnvoyRoleRefusal
	EnvoyRetryAfter
)

func EnvoyStatus(op Op, status int) (EnvoyAnswer, Error) {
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

type EnvoyDelivery struct {
	Error
	Holder, EventID, Message string
}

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

type EnvoyPublishDenied struct{ Message string }

func (e EnvoyPublishDenied) Error() string {
	return fmt.Sprintf("the listener's NATS grant denied the forward (%s)", e.Message)
}

type EnvoyMessageRefused struct {
	Status  int
	Message string
}

func (e EnvoyMessageRefused) Error() string {
	return fmt.Sprintf("the listener refused the message itself (%d: %s)", e.Status, e.Message)
}

func EnvoyStatePublishFailure(err error) Error {
	return classifyErrorValue(EnvoyBoundary, EnvoyStatePublish, err, envoyStateRows[:], err)
}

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
		{input: "listener outage", class: Transient, matches: listenerwire.Outage, codeFrom: strconv.Itoa},
		{input: "other refusal", class: Permanent, codeFrom: strconv.Itoa},
	}},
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
		{input: envoyRedirectRule, class: Transient, matches: func(status int) bool {
			return status >= 300 && status < 400
		}, codeFrom: strconv.Itoa},
	}},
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
