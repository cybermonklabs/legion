package notify

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// RoleAnswer is the role service's answer to a send, in the words of its contract. RetryAfter is the time that an
// unavailable service asks its caller to wait.
type RoleAnswer struct {
	Outcome     string
	Reason      string
	Holder      string
	HolderState string
	Epoch       uint64
	RetryAfter  time.Duration
}

// Published is the outcome of a send that the role service answered with a: what a sender does with each answer
// is what it does with the listener's answer of the same meaning. A refusal hands on the epoch of the holder it names,
// so that a later answer about an earlier holder counts as one.
func (a RoleAnswer) Published(topic string) (Published, error) {
	switch a.Outcome {
	case "delivered":
		return Published{Holder: a.Holder, Epoch: a.Epoch}, nil
	case "stored":
		return Published{Kept: true}, nil
	case "ended":
		return Published{}, a.failed(topic, &EndedError{Reason: a.Reason})
	case "refused":
		return Published{Epoch: a.Epoch}, refusedPublish{a.failed(topic, a.refusal(strings.TrimPrefix(topic, RoleTopicPrefix)))}
	}
	return Published{}, &UndecidedError{Role: strings.TrimPrefix(topic, RoleTopicPrefix), Answer: a.Outcome, After: a.RetryAfter,
		Err: a.failed(topic, errors.New("no session is known to have the message"))}
}

func (a RoleAnswer) failed(topic string, err error) error {
	return fmt.Errorf("publish notice to %s: %s answered %s (%s): %w", topic, RoleService, a.Outcome, a.Reason, err)
}

func (a RoleAnswer) refusal(role string) error {
	switch a.Reason {
	case "unclaimed":
		return ErrNoHolder
	case "holder_lapsed":
		if a.HolderState == StateUnresponsive {
			return ErrHolderUnresponsive
		}
		return ErrNoHolder
	case "forbidden_mode":
		return ErrRefusedByHolder{Holder: a.Holder}
	case "too_large":
		return ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: a.Reason}
	case FaultCaller:
		return &SetupError{Fault: FaultCaller, Role: role, Fix: "the role service does not take this daemon as a caller: its row in ENVOY_ROLE_TRUSTED_SCOPES at the role service is missing, or is not the scope that the daemon states. If the row is right, the releases of the daemon and of the role service do not fit"}
	case FaultProject:
		return &SetupError{Fault: FaultProject, Role: role, Fix: "a listener refused the project of the role, which is this daemon's own, so the releases of the daemon, the role service and the listener do not fit: read the role service's log line `role send` of this message, and leave the daemon's row there as it is"}
	}
	return errors.New("the message waits, and goes out again as a new one")
}

// RoleServiceError is the outcome of a send that the role service answered with an error in place of an answer.
func RoleServiceError(topic string, code int, text string) error {
	err := fmt.Errorf("publish notice to %s: %s answered with the error %d: %s", topic, RoleService, code, text)
	switch code {
	case http.StatusBadRequest:
		return refusedPublish{fmt.Errorf("%w: %w", err, &SetupError{Fault: FaultRequest, Role: strings.TrimPrefix(topic, RoleTopicPrefix),
			Fix: "the role service or a listener cannot read a message of this daemon, so the releases of the daemon, the role service and the listener do not fit: read the role service's log line `role send refused` or `role send` of this message, whose reason is `listener_refused` where a listener refused it and `invalid_request` where the service did"})}
	case http.StatusForbidden, http.StatusConflict:
		return refusedPublish{err}
	}
	return &UndecidedError{Role: strings.TrimPrefix(topic, RoleTopicPrefix), Answer: fmt.Sprintf("error_%d", code), Err: err}
}
