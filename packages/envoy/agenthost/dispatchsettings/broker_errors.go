package dispatchsettings

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	invalidDPoPProof   = "invalid_dpop_proof"
	useDPoPNonce       = "use_dpop_nonce"
	invalidGrant       = "invalid_grant"
	membershipHeld     = "membership_held"
	tokenNotValid      = "Token is not valid or has expired."
	machineLoginEnded  = "The machine login the subject token belongs to has ended."
	podSessionPending  = "pod_session_not_registered"
	signInCommand      = "agent-secrets login"
	deviceLoginCommand = "dispatch login --device"
)

type brokerRefusedError struct {
	message                string
	status                 int
	code                   string
	shownCode              string
	said                   string
	podSessionUnregistered bool
	subjectNotHonoured     bool
}

type refusalContext struct {
	person  *string
	session *string
}

func newBrokerRefusedError(status int, code, description, refused string, context refusalContext, held *hookkit.Held) *brokerRefusedError {
	shown := shownOAuthCode(code)
	said := ""
	if description != "" {
		said = refusalTextWithheld
		if isKnownBrokerRefusal(description, context) {
			said = scrubbed(held, description)
		}
	}
	message := "the secrets broker refused " + refused + ": HTTP " + itoa(status)
	if shown != "" {
		message += " " + shown
	}
	if said != "" {
		message += ": " + said
	}
	known := ""
	if knownOAuthErrorCodes[code] {
		known = code
	}
	return &brokerRefusedError{
		message:                message,
		status:                 status,
		code:                   known,
		shownCode:              shown,
		said:                   said,
		podSessionUnregistered: code == invalidGrant && strings.HasPrefix(description, podSessionPending+":"),
		subjectNotHonoured: status == 400 && ((code == "invalid_request" && strings.HasSuffix(description, tokenNotValid)) ||
			(code == invalidGrant && strings.HasSuffix(description, machineLoginEnded))),
	}
}

func (e *brokerRefusedError) Error() string { return e.message }

func (e *brokerRefusedError) jsName() string { return "BrokerRefusedError" }

func (e *brokerRefusedError) permanent() bool {
	return !httpOutage(e.status) && e.code != invalidDPoPProof && e.code != useDPoPNonce && e.code != membershipHeld && !e.podSessionUnregistered
}

func httpOutage(status int) bool { return status >= 500 || status == 408 || status == 429 }

type registrationPendingError struct {
	message string
	refusal *brokerRefusedError
}

func newRegistrationPendingError(session string, refusal *brokerRefusedError) *registrationPendingError {
	message := "the secrets broker has no registration for this pod's session " + session + " yet, and the trade is being retried in the background until it lands"
	if refusal.said != "" {
		message += " (" + refusal.said + ")"
	}
	return &registrationPendingError{message: message, refusal: refusal}
}

func (e *registrationPendingError) Error() string { return e.message }

func (e *registrationPendingError) jsName() string { return "RegistrationPendingError" }

func (e *registrationPendingError) Unwrap() error { return e.refusal }

type tradeRetryingError struct{ message string }

func newTradeRetryingError(said string) *tradeRetryingError {
	return &tradeRetryingError{message: said + ", and the trade is being retried in the background"}
}

func (e *tradeRetryingError) Error() string { return e.message }

func (e *tradeRetryingError) jsName() string { return "TradeRetryingError" }

type tradeUnansweredError struct{ message string }

func newTradeUnansweredError(said string) *tradeUnansweredError {
	return &tradeUnansweredError{message: said + ", and the trade goes on in the background"}
}

func (e *tradeUnansweredError) Error() string { return e.message }

func (e *tradeUnansweredError) jsName() string { return "TradeUnansweredError" }

type brokerTradeFailedError struct {
	message          string
	retryAfterMs     float64
	projectsRequired bool
}

func (e *brokerTradeFailedError) Error() string { return e.message }

func (e *brokerTradeFailedError) jsName() string {
	if e.projectsRequired {
		return "ProjectsRequiredError"
	}
	return "BrokerTradeFailedError"
}

func newProjectsRequiredError(who string) *brokerTradeFailedError {
	return &brokerTradeFailedError{
		message:          "the secrets broker answered " + who + " a token that has already ended: the sign-in names no project, and its person is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on",
		projectsRequired: true,
	}
}

type tokenClientClosedError struct{}

func (tokenClientClosedError) Error() string {
	return "the secrets broker client was closed, and trades no more"
}

func (tokenClientClosedError) jsName() string { return "TokenClientClosedError" }

type signInEndedError struct {
	message string
	issuer  string
}

func newSignInEndedError(issuer, person string) *signInEndedError {
	return &signInEndedError{message: issuer + " no longer honours " + signInNamed(person) + " on this machine; run: " + signInCommand, issuer: issuer}
}

func (e *signInEndedError) Error() string { return e.message }

func (e *signInEndedError) jsName() string { return "SignInEndedError" }

func deviceLoginCommandFor(dispatchScopes []string, known bool) string {
	if !known {
		return deviceLoginCommand
	}
	scopes := strings.Join(dispatchScopes, ",")
	if scopes == "" {
		scopes = "none"
	}
	return deviceLoginCommand + " --scope " + scopes
}

type deviceLoginEndedError struct{ message string }

func newDeviceLoginEndedError(login, command string) *deviceLoginEndedError {
	return &deviceLoginEndedError{message: "the secrets broker no longer honours " + login + ": it was revoked or ran out; run: " + command}
}

func (e *deviceLoginEndedError) Error() string { return e.message }

func (e *deviceLoginEndedError) jsName() string { return "DeviceLoginEndedError" }

type deviceLoginReplacedError struct{ message string }

func newDeviceLoginReplacedError(file, command string) *deviceLoginReplacedError {
	return &deviceLoginReplacedError{message: file + " holds another login than the one this process started with, since " + command + " ran again; start a new session to trade the new one: the secrets broker keeps a session's name for the principal that wrote under it, and each Dispatch sign-in is a principal of its own, as is each person's machine login, so this session started again is refused, except where a machine login replaced the same person's machine login, which this process cannot tell, since the login file names no person"}
}

func (e *deviceLoginReplacedError) Error() string { return e.message }

func (e *deviceLoginReplacedError) jsName() string { return "DeviceLoginReplacedError" }

type lockHeldError struct {
	message string
	cause   error
}

func newLockHeldError(lock string, cause error) *lockHeldError {
	return &lockHeldError{message: "another process of this machine held " + lock + " for all of this trade's time, so nothing was sent to the secrets broker", cause: cause}
}

func (e *lockHeldError) Error() string { return e.message }

func (e *lockHeldError) jsName() string { return "LockHeldError" }

func (e *lockHeldError) Unwrap() error { return e.cause }

type loggableError struct{ message string }

func (e *loggableError) Error() string { return e.message }

func (e *loggableError) jsName() string { return "Error" }

func isFinalRefusal(err error) bool {
	switch typed := err.(type) {
	case *brokerRefusedError:
		return typed.permanent()
	case *brokerTradeFailedError:
		return typed.projectsRequired
	case *signInEndedError, *deviceLoginEndedError, *deviceLoginReplacedError:
		return true
	}
	return false
}

func tradeFailureReason(err error, held *hookkit.Held) string {
	switch typed := err.(type) {
	case *brokerRefusedError:
		code, said := "", ""
		if typed.shownCode != "" {
			code = " " + typed.shownCode
		}
		if typed.said != "" {
			said = ": " + scrubbed(held, typed.said)
		}
		return "the secrets broker refused the identity traded: HTTP " + itoa(typed.status) + code + said
	case *registrationPendingError, *tradeRetryingError, *tradeUnansweredError, *brokerTradeFailedError,
		*deviceLoginEndedError, *deviceLoginReplacedError, *loggableError:
		return scrubbed(held, err.Error())
	case tokenClientClosedError:
		return err.Error()
	case *signInEndedError:
		return "the issuer no longer honours the sign-in on this machine; run: " + signInCommand
	}
	if isSettingError(err) {
		return scrubbed(held, err.Error())
	}
	return errorClass(err)
}

func presentableCredentialFailure(err error, held *hookkit.Held) error {
	switch err.(type) {
	case *brokerRefusedError, *registrationPendingError, *tradeRetryingError, *tradeUnansweredError,
		*brokerTradeFailedError, tokenClientClosedError, *signInEndedError, *deviceLoginEndedError,
		*deviceLoginReplacedError, *loggableError, *settingError, *abortError:
		return err
	}
	return &loggableError{message: tradeFailureReason(err, held)}
}

type abortError struct {
	message string
	name    string
}

func (e *abortError) Error() string { return e.message }

func (e *abortError) jsName() string { return e.name }

var errTimedOut = &abortError{message: "The operation timed out.", name: "TimeoutError"}

func isAbort(err error) bool {
	var abort *abortError
	return errors.As(err, &abort)
}
