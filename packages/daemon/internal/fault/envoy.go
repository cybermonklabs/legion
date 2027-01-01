package fault

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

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
)

func EnvoyStatus(op Op, status int) (EnvoyAnswer, Error) {
	if status == http.StatusOK {
		return EnvoyWithBody, Error{Boundary: EnvoyBoundary, Op: op}
	}
	if op == EnvoyPublishKept && status == http.StatusAccepted {
		return EnvoyKept, Error{Boundary: EnvoyBoundary, Op: op}
	}

	r := matchRule(op, envoyStatusRows[:], status)
	var answer EnvoyAnswer
	if r != nil {
		switch r.Input {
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
	return ClassifyRules(EnvoyBoundary, EnvoyBootRoleLookup, nil, envoyStatusRows[:], status)
}

const (
	EnvoyReceiptTimeout     = "receipt_timeout"
	EnvoyDeliveryFailed     = "delivery_failed"
	EnvoyUnresponsive       = "unresponsive"
	EnvoyHolderUnresponsive = "holder_unresponsive"
	EnvoyPublishDeniedCode  = "publish_denied"
	EnvoyMessageRefusedCode = "message_refused"
	EnvoyMessageEndedCode   = "message_ended"
	envoyHolderCapability   = "holder_capability"
)

type EnvoyDelivery struct {
	Error
	Holder, EventID, Message string
	Refused                  bool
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
	case EnvoyPublishDeniedCode, EnvoyMessageRefusedCode, EnvoyMessageEndedCode:
		result.Message = input.apiError.Error
	}
	result.Refused = slices.ContainsFunc(envoyPublishRows[:], func(row RuleRow[envoyPublishInput]) bool { return row.Op == op }) &&
		envoyRefusalStatus(status)
	return result
}

func envoyRefusalStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusRequestEntityTooLarge:
		return true
	}
	return false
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
	case http.StatusBadRequest, http.StatusGone, http.StatusRequestEntityTooLarge:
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
	return fmt.Sprintf("the message itself is refused (%d: %s)", e.Status, e.Message)
}

func EnvoyStatePublishFailure(err error) Error {
	return classifyErrorValue(EnvoyBoundary, EnvoyStatePublish, err, envoyStateRows[:], err)
}

func EnvoyWorkerPublishFailure(err error) Error {
	return classifyErrorValue(EnvoyBoundary, EnvoyWorkerPublish, err, envoyStateRows[:], err)
}

var envoyPublishRefusals = []Rule[envoyPublishInput]{
	{Input: "404 holder unresponsive", Class: Transient, Code: EnvoyHolderUnresponsive, Matches: func(in envoyPublishInput) bool {
		return in.roleRefusal != nil && in.roleRefusal.Reason == roleholder.HolderLapsed && in.roleRefusal.HolderState == EnvoyUnresponsive
	}},
	{Input: "404 no holder", Class: Gone, Code: "no_holder", Matches: func(in envoyPublishInput) bool {
		return in.roleRefusal != nil && roleholder.IsNoHolderReason(string(in.roleRefusal.Reason))
	}},
	{Input: "504 receipt_timeout or delivery_failed", Class: Transient, Matches: func(in envoyPublishInput) bool {
		return in.sendFailure != nil && (in.sendFailure.Reason == EnvoyReceiptTimeout || in.sendFailure.Reason == EnvoyDeliveryFailed)
	}, CodeFrom: func(in envoyPublishInput) string { return in.sendFailure.Reason }},
	{Input: "403 holder capability", Class: CallerFault, Code: envoyHolderCapability, Matches: envoyCapabilityRefused},
	{Input: "403 listener publish denied", Class: Permanent, Code: EnvoyPublishDeniedCode, Matches: func(in envoyPublishInput) bool {
		return in.status == http.StatusForbidden && in.apiError != nil && strings.HasPrefix(in.apiError.Error, listenerwire.PublishDeniedPrefix)
	}},
	{Input: "400 or 413 listener message refused", Class: Permanent, Code: EnvoyMessageRefusedCode, Matches: func(in envoyPublishInput) bool {
		return (in.status == http.StatusBadRequest || in.status == http.StatusRequestEntityTooLarge) && in.apiError != nil && in.apiError.Error != ""
	}},
	{Input: "410 message ended unread", Class: Gone, Code: EnvoyMessageEndedCode, Matches: func(in envoyPublishInput) bool {
		return in.status == http.StatusGone && in.apiError != nil && in.apiError.Error != ""
	}},
}

var envoyPublishRows = [...]RuleRow[envoyPublishInput]{
	{EnvoyPublish, Architect, envoyPublishRefusals},
	{EnvoyPublishKept, Architect, envoyPublishRefusals},
}

var envoyLaneRefusals = []Rule[error]{
	{Input: EnvoyPublishDeniedCode, Class: Permanent, Matches: func(err error) bool {
		var denied EnvoyPublishDenied
		return errors.As(err, &denied)
	}},
	{Input: EnvoyMessageRefusedCode, Class: Permanent, Matches: func(err error) bool {
		var refused EnvoyMessageRefused
		return errors.As(err, &refused)
	}},
}

var envoyStateRows = [...]RuleRow[error]{
	{EnvoyStatePublish, Controller, envoyLaneRefusals},
	{EnvoyWorkerPublish, Controller, envoyLaneRefusals},
}

const (
	envoyNoContentRule   = "204"
	envoyRoleRefusalRule = "404 still needs its body"
	envoyRedirectRule    = "3xx not followed"
)

var envoyRegistrationGone = Rule[int]{Input: "404", Class: Gone, Matches: envoyStatusIs(http.StatusNotFound)}

var envoyRoleRefusalStatus = Rule[int]{
	Input: envoyRoleRefusalRule, Class: Transient, Code: "404", Matches: envoyStatusIs(http.StatusNotFound),
}

var envoyStatusRows = [...]RuleRow[int]{
	{EnvoyRegistrationGet, Architect, []Rule[int]{envoyRegistrationGone}},
	{EnvoyRegistrationDelete, Architect, []Rule[int]{
		{Input: envoyNoContentRule, Matches: envoyStatusIs(http.StatusNoContent)},
		envoyRegistrationGone,
	}},
	{EnvoyRoleLookup, Architect, []Rule[int]{
		envoyRoleRefusalStatus,
		{Input: "listener outage", Class: Transient, Matches: listenerwire.Outage, CodeFrom: strconv.Itoa},
		{Input: "other refusal", Class: Permanent, CodeFrom: strconv.Itoa},
	}},
	{EnvoyBootRoleLookup, Log, []Rule[int]{
		{Input: "500, the listener's own fault after its credential check", Matches: envoyStatusIs(listenerwire.FaultStatus)},
		{Input: "429, 502, 503 or 504", Class: Transient, Matches: func(status int) bool {
			switch status {
			case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				return true
			}
			return false
		}, CodeFrom: strconv.Itoa},
		{Input: "other listener outage", Class: Permanent, Matches: listenerwire.Outage, CodeFrom: strconv.Itoa},
		{Input: "other refusal", Class: Permanent, CodeFrom: strconv.Itoa},
	}},
	{EnvoyControllerProbe, Controller, []Rule[int]{
		envoyRoleRefusalStatus,
		{Input: envoyRedirectRule, Class: Transient, Matches: func(status int) bool {
			return status >= 300 && status < 400
		}, CodeFrom: strconv.Itoa},
	}},
	{EnvoyMessageSend, Architect, []Rule[int]{
		{Input: "listener outage", Class: Transient, Matches: listenerwire.Outage, CodeFrom: strconv.Itoa},
		{Input: "other 4xx refusal", Class: Permanent, Matches: func(status int) bool {
			return status >= 400 && status < 500
		}, CodeFrom: strconv.Itoa},
		{Input: "other answer", Class: Transient, CodeFrom: strconv.Itoa},
	}},
}

func envoyStatusIs(want int) func(int) bool {
	return func(status int) bool { return status == want }
}

func envoyOperations() []Operation {
	return slices.Concat(
		RuleOperations(EnvoyBoundary, envoyPublishRows[:]),
		RuleOperations(EnvoyBoundary, envoyStateRows[:]),
		RuleOperations(EnvoyBoundary, envoyStatusRows[:]),
	)
}
