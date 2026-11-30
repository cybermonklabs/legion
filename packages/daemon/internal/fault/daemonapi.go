package fault

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/httpoutage"
)

const DaemonAPIBoundary Boundary = "daemon_api"

const (
	DaemonSuccess          Op = "call_daemon_api"
	DaemonRead             Op = "read_daemon_api"
	DaemonSuspend          Op = "suspend_claim"
	DaemonControllerSecret Op = "read_controller_secret"
	DaemonOperatorToken    Op = "authenticate_daemon_operator"
)

// DaemonAPI sorts an HTTP answer for its caller. The CLI and bridge report a
// failure without replaying the request, even if the server may recover.
func DaemonAPI(op Op, status int, message string) Class {
	switch op {
	case DaemonRead:
		if status == http.StatusOK {
			return NoFault
		}
		return Permanent
	case DaemonSuspend:
		// Accepted starts the follow-up reads; OK is already settled.
		if status == http.StatusAccepted {
			return Transient
		}
		return NoFault
	case DaemonControllerSecret:
		if status == http.StatusBadRequest && strings.Contains(message, `unknown field "pluginContract"`) {
			return CallerFault
		}
	case DaemonOperatorToken:
		if status == http.StatusForbidden {
			return CallerFault
		}
		return NoFault
	}
	if accepted(status) {
		return NoFault
	}
	if httpoutage.Is(status) {
		return Transient
	}
	return Permanent
}

func daemonAPIOperations() []Operation {
	return []Operation{
		{DaemonAPIBoundary, DaemonSuccess, Log, []KnownError{{"outage", Transient}, {"other refusal", Permanent}}},
		{DaemonAPIBoundary, DaemonRead, Log, []KnownError{{"non-200 answer", Permanent}}},
		{DaemonAPIBoundary, DaemonSuspend, Log, []KnownError{{"202, still settling", Transient}}},
		{DaemonAPIBoundary, DaemonControllerSecret, Log, []KnownError{{"400 unknown pluginContract", CallerFault}, {"other refusal", Permanent}}},
		{DaemonAPIBoundary, DaemonOperatorToken, Log, []KnownError{{"403", CallerFault}}},
	}
}
