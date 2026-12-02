package fault

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	EnvoyRegistrationGet    Op = "envoy_registration_get"
	EnvoyRegistrationDelete Op = "envoy_registration_delete"
	EnvoyRoleLookup         Op = "envoy_role_lookup"
	EnvoyControllerProbe    Op = "envoy_controller_probe"
)

// EnvoyAnswer distinguishes successful answers that require different body
// reads, a probe redirect, and EnvoyRoleRefusal, a 404 whose body must be read.
// Zero means none of these.
type EnvoyAnswer uint8

const (
	EnvoyWithBody EnvoyAnswer = iota + 1
	EnvoyKept
	EnvoyNoContent
	EnvoyRedirect
	EnvoyRoleRefusal
)

// EnvoyStatus sorts the status of the listener's answer before a caller reads
// its body. In a role lookup a 404 selects the role-refusal body, which
// EnvoyRoleRefusalBody reads. EnvoyPublishFailure reads a publish's refusal.
func EnvoyStatus(op Op, status int) (EnvoyAnswer, Error) {
	f := Error{Boundary: EnvoyBoundary, Op: op}
	if status == http.StatusOK {
		return EnvoyWithBody, f
	}
	switch op {
	case EnvoyPublishKept:
		if status == http.StatusAccepted {
			return EnvoyKept, f
		}
	case EnvoyRegistrationGet, EnvoyRegistrationDelete:
		if op == EnvoyRegistrationDelete && status == http.StatusNoContent {
			return EnvoyNoContent, f
		}
		if status == http.StatusNotFound {
			f.Class, f.Code = Gone, strconv.Itoa(status)
			return 0, f
		}
	case EnvoyRoleLookup, EnvoyControllerProbe:
		if status == http.StatusNotFound {
			// The caller must still check its body. In particular a lapsed
			// holder may be stalled rather than gone.
			f.Class, f.Code = Transient, strconv.Itoa(status)
			return EnvoyRoleRefusal, f
		}
		if op == EnvoyRoleLookup {
			// FaultStatus is the listener's lasting answer (a claim record it
			// cannot decode), not an outage. Outage excludes it.
			f.Class, f.Code = Permanent, strconv.Itoa(status)
			if listenerwire.Outage(status) {
				f.Class = Transient
			}
			return 0, f
		}
		if status >= 300 && status < 400 {
			// The liveness client follows no redirects. It reports this
			// separately from a refusal, but neither is a death verdict.
			f.Class, f.Code = Transient, strconv.Itoa(status)
			return EnvoyRedirect, f
		}
	}
	return 0, *Unknown(EnvoyBoundary, op, nil)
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

const (
	EnvoyReceiptTimeout     = "receipt_timeout"
	EnvoyDeliveryFailed     = "delivery_failed"
	EnvoyUnresponsive       = "unresponsive"
	EnvoyHolderUnresponsive = "holder_unresponsive"
	EnvoyPublishDeniedCode  = "publish_denied"
	EnvoyMessageRefusedCode = "message_refused"
)

// EnvoyPublishDeniedPrefix is the listener's error text the policy matches
// when the listener's own NATS grant denies a publish.
const EnvoyPublishDeniedPrefix = "envoy: the message bus denied the publish under this listener's own permissions"

// EnvoyDelivery carries the fields the listener returned about a failed role
// delivery. Class and Code distinguish the cases the caller acts on.
type EnvoyDelivery struct {
	Error
	Holder, EventID, Message string
}

// EnvoyPublishFailure sorts the listener's own refusals. A proxy's 404, 403,
// 400, 413 or 504 without the listener's expected body is a plain failure.
// Capability takes precedence over a grant denial on the same 403.
func EnvoyPublishFailure(op Op, status int, body []byte, err error) EnvoyDelivery {
	result := EnvoyDelivery{Error: *Unknown(EnvoyBoundary, op, err)}
	switch status {
	case http.StatusNotFound:
		var answer listenerwire.RoleRefusal
		if json.Unmarshal(body, &answer) == nil {
			switch {
			case answer.Reason == roleholder.HolderLapsed && answer.HolderState == EnvoyUnresponsive:
				result.Code = EnvoyHolderUnresponsive
			case roleholder.IsNoHolderReason(string(answer.Reason)):
				result.Class, result.Code = Gone, "no_holder"
			}
		}
	case http.StatusGatewayTimeout:
		var answer listenerwire.RoleSendFailure
		if json.Unmarshal(body, &answer) == nil && (answer.Reason == EnvoyReceiptTimeout || answer.Reason == EnvoyDeliveryFailed) {
			result.Code, result.Holder, result.EventID = answer.Reason, answer.Holder, answer.EventID
		}
	case http.StatusForbidden:
		var capability listenerwire.CapabilityRefusal
		if json.Unmarshal(body, &capability) == nil && capability.Reason == "capability" {
			result.Class, result.Code, result.Holder = CallerFault, "holder_capability", capability.Holder
			break
		}
		var denied listenerwire.APIError
		if json.Unmarshal(body, &denied) == nil && strings.HasPrefix(denied.Error, EnvoyPublishDeniedPrefix) {
			result.Class, result.Code, result.Message = Permanent, EnvoyPublishDeniedCode, denied.Error
		}
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		var refused listenerwire.APIError
		if json.Unmarshal(body, &refused) == nil && refused.Error != "" {
			result.Class, result.Code, result.Message = Permanent, EnvoyMessageRefusedCode, refused.Error
		}
	}
	return result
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
	if err != nil {
		if failure := classifyRules(EnvoyBoundary, EnvoyStatePublish, err, envoyRows[:], err); failure != nil {
			return *failure
		}
	}
	return Error{Boundary: EnvoyBoundary, Op: EnvoyStatePublish}
}

var envoyPublishRefusals = []rule[error]{
	{input: "404 holder unresponsive", class: Transient},
	{input: "404 no holder", class: Gone},
	{input: "504 receipt_timeout or delivery_failed", class: Transient},
	{input: "403 holder capability", class: CallerFault},
	{input: "403 listener publish denied", class: Permanent},
	{input: "400 or 413 listener message refused", class: Permanent},
}

var envoyRegistrationRefusals = []rule[error]{{input: "404", class: Gone}}

// Only state publishes classify an error alone. The other rows document
// decisions that need the HTTP status or response body.
var envoyRows = [...]ruleRow[error]{
	{EnvoyPublish, Architect, envoyPublishRefusals},
	{EnvoyPublishKept, Architect, envoyPublishRefusals},
	{EnvoyStatePublish, Controller, []rule[error]{
		{input: EnvoyPublishDeniedCode, class: Permanent, matches: func(err error) bool {
			var denied EnvoyPublishDenied
			return errors.As(err, &denied)
		}},
		{input: EnvoyMessageRefusedCode, class: Permanent, matches: func(err error) bool {
			var refused EnvoyMessageRefused
			return errors.As(err, &refused)
		}},
	}},
	{EnvoyRegistrationGet, Architect, envoyRegistrationRefusals},
	{EnvoyRegistrationDelete, Architect, envoyRegistrationRefusals},
	{EnvoyRoleLookup, Architect, []rule[error]{
		{input: "404 still needs its body", class: Transient},
		{input: "listener outage", class: Transient},
		{input: "other refusal", class: Permanent},
	}},
	{EnvoyControllerProbe, Controller, []rule[error]{
		{input: "404 still needs its body", class: Transient},
		{input: "3xx not followed", class: Transient},
	}},
}

func envoyOperations() []Operation {
	return ruleOperations(EnvoyBoundary, envoyRows[:])
}
