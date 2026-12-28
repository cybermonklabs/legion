package notify

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const callerFix = "the role service does not take this daemon as a caller: its row in ENVOY_ROLE_TRUSTED_SCOPES at the role service is missing, or is not the scope that the daemon states"

func roleOf(topic string) string { return strings.TrimPrefix(topic, RoleTopicPrefix) }

// sendOutcome is the outcome of a send that the role service answered with a: what a sender does with each answer is
// what it does with the listener's answer of the same meaning.
func sendOutcome(topic string, a native.RoleSendAnswer) (Published, error) {
	failed := func(err error) error {
		return fmt.Errorf("publish notice to %s: %s answered %s (%s): %w", topic, RoleService, a.Outcome, a.Reason, err)
	}
	switch a.Outcome {
	case native.RoleSendOutcomeDelivered:
		if a.Holder == nil {
			return Published{}, nil
		}
		return Published{Holder: a.Holder.Session, Epoch: a.Holder.HolderEpoch}, nil
	case native.RoleSendOutcomeStored:
		return Published{Kept: true}, nil
	case native.RoleSendOutcomeEnded:
		return Published{}, failed(&EndedError{Reason: a.Reason})
	case native.RoleSendOutcomeRefused:
		return Published{}, refusedPublish{failed(refusal(roleOf(topic), a))}
	}
	return Published{}, &UndecidedError{After: time.Duration(a.RetryAfterMS) * time.Millisecond, Err: failed(errors.New("no session is known to have the message"))}
}

func refusal(role string, a native.RoleSendAnswer) error {
	switch a.Reason {
	case native.RoleSendRefusalUnclaimed:
		return ErrNoHolder
	case native.RoleSendRefusalHolderLapsed:
		if a.Holder != nil && a.Holder.HolderState == native.RoleHolderUnresponsive {
			return ErrHolderUnresponsive
		}
		return ErrNoHolder
	case native.RoleSendRefusalForbiddenMode:
		holder := ""
		if a.Holder != nil {
			holder = a.Holder.Session
		}
		return ErrRefusedByHolder{Holder: holder}
	case native.RoleSendRefusalTooLarge:
		return ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: a.Reason}
	case native.RoleSendRefusalForbiddenCaller:
		return &SetupError{Fault: FaultCaller, Role: role, Fix: callerFix}
	case native.RoleSendRefusalTopicNotInProject:
		return &SetupError{Fault: FaultProject, Role: role, Fix: "this daemon's row in ENVOY_ROLE_TRUSTED_SCOPES at the role service does not name the project of the role"}
	}
	return errors.New("the message waits, and goes out again as a new one")
}

func unreadableRequest(role string) error {
	return &SetupError{Fault: FaultRequest, Role: role, Fix: "the role service cannot read what this daemon sends, so the releases of the daemon and of the role service do not fit"}
}

// sendError is the outcome of a send that the role service answered with an error in place of an answer.
func sendError(topic string, code int, text string) error {
	err := fmt.Errorf("publish notice to %s: %s answered with the error %d: %s", topic, RoleService, code, text)
	switch code {
	case http.StatusBadRequest:
		return refusedPublish{fmt.Errorf("%w: %w", err, unreadableRequest(roleOf(topic)))}
	case http.StatusForbidden, http.StatusConflict:
		return refusedPublish{err}
	}
	return &UndecidedError{Err: err}
}

func notSent(topic string, status int, err error) error {
	return refusedPublish{fmt.Errorf("publish notice to %s: the daemon cannot send it to %s: %w", topic, RoleService,
		ErrMessageRefused{Status: status, Message: err.Error()})}
}

func unsettled(topic string, err error) error {
	return &UndecidedError{Err: fmt.Errorf("publish notice to %s: %s: %w", topic, RoleService, err)}
}
