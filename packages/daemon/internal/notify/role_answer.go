package notify

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const callerFix = "the role service does not take this daemon as a caller: its row in ENVOY_ROLE_TRUSTED_SCOPES at the role service is missing, or is not the scope that the daemon states. If the row is right, the releases of the daemon and of the role service do not fit"

func roleOf(topic string) string { return strings.TrimPrefix(topic, RoleTopicPrefix) }

func sendOutcome(topic string, a native.RoleSendAnswer) (Published, error) {
	failed := func(err error) error {
		return fmt.Errorf("publish notice to %s: %s answered %s (%s): %w", topic, RoleService, a.Outcome, a.Reason, err)
	}
	var published Published
	if a.Holder != nil {
		published.Epoch = a.Holder.HolderEpoch
	}
	switch a.Outcome {
	case native.RoleSendOutcomeDelivered:
		if a.Holder != nil {
			published.Holder = a.Holder.Session
		}
		return published, nil
	case native.RoleSendOutcomeStored:
		published.Kept = true
		return published, nil
	case native.RoleSendOutcomeEnded:
		return published, failed(&EndedError{Reason: a.Reason})
	case native.RoleSendOutcomeRefused:
		return published, refusedPublish{failed(refusal(roleOf(topic), a))}
	}
	return published, &UndecidedError{Role: roleOf(topic), Answer: string(a.Outcome), AfterMS: a.RetryAfterMS,
		Err: failed(errors.New("no session is known to have the message"))}
}

func refusal(role string, a native.RoleSendAnswer) error {
	switch a.Reason {
	case native.RoleSendRefusalUnclaimed:
		return ErrNoHolder
	case native.RoleSendRefusalHolderLapsed:
		if a.Holder != nil && a.Holder.HolderState == string(native.HolderUnresponsive) {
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
		return &SetupError{Fault: FaultProject, Role: role, Fix: "a listener refused the project of the role, which is this daemon's own, so the releases of the daemon, the role service and the listener do not fit: read the role service's log line `role send` of this message, and leave the daemon's row there as it is"}
	}
	return errors.New("the message waits, and goes out again as a new one")
}

func unreadableRequest(role string) error {
	return &SetupError{Fault: FaultRequest, Role: role, Fix: "the role service or a listener cannot read a message of this daemon, so the releases of the daemon, the role service and the listener do not fit: read the role service's log line `role send refused` or `role send` of this message, whose reason is `listener_refused` where a listener refused it and `invalid_request` where the service did"}
}

func sendError(topic string, code int, text string) error {
	err := fmt.Errorf("publish notice to %s: %s answered with the error %d: %s", topic, RoleService, code, text)
	switch code {
	case http.StatusBadRequest:
		return refusedPublish{fmt.Errorf("%w: %w", err, unreadableRequest(roleOf(topic)))}
	case http.StatusForbidden, http.StatusConflict:
		return refusedPublish{err}
	}
	return &UndecidedError{Role: roleOf(topic), Answer: errorAnswer(code), Err: err}
}

func errorAnswer(code int) string { return fmt.Sprintf("error_%d", code) }

func notSent(topic string, status int, err error) error {
	return refusedPublish{fmt.Errorf("publish notice to %s: the daemon cannot send it to %s: %w", topic, RoleService,
		ErrMessageRefused{Status: status, Message: err.Error()})}
}

// tooLargeForTheWay is the refusal of a request that the NATS server of the daemon's connection does not take for its
// length. The role service never sees the request, as a listener never sees one that a proxy on the way answers 413
// with no reason of the listener's, so it is ErrRequestTooLarge as that 413 is, and a notice is retried on its own
// (the daemon's noticeFailsForItself). It is also ErrMessageRefused, which ends the other messages that wait for a
// role: a role message refused for its length frees the role messages queued behind it.
func tooLargeForTheWay(topic string, err error) error {
	return refusedPublish{fmt.Errorf("publish notice to %s: the daemon cannot send it to %s: %w: %w", topic, RoleService,
		ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: err.Error()}, ErrRequestTooLarge)}
}

func unsettled(topic, answer string, err error) error {
	return &UndecidedError{Role: roleOf(topic), Answer: answer, Err: fmt.Errorf("publish notice to %s: %s: %w", topic, RoleService, err)}
}
