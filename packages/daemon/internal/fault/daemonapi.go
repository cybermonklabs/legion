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
	input := daemonAPIInput{status, message}
	if r := matchRule(op, daemonAPIRows[:], input); r != nil {
		return r.class
	}
	return matchRule(DaemonSuccess, daemonAPIRows[:], input).class
}

type daemonAPIInput struct {
	status  int
	message string
}

var (
	daemonAPIAccepted = rule[daemonAPIInput]{matches: func(a daemonAPIInput) bool { return accepted(a.status) }}
	daemonAPIOutage   = rule[daemonAPIInput]{input: "outage", class: Transient, matches: func(a daemonAPIInput) bool {
		return httpoutage.Is(a.status)
	}}
	daemonAPIRefusal = rule[daemonAPIInput]{input: "other refusal", class: Permanent}
)

var daemonAPIRows = [...]ruleRow[daemonAPIInput]{
	{DaemonSuccess, Log, []rule[daemonAPIInput]{daemonAPIAccepted, daemonAPIOutage, daemonAPIRefusal}},
	{DaemonRead, Log, []rule[daemonAPIInput]{
		{matches: func(a daemonAPIInput) bool { return a.status == http.StatusOK }},
		{input: "non-200 answer", class: Permanent},
	}},
	{DaemonSuspend, Log, []rule[daemonAPIInput]{
		// Accepted starts the follow-up reads; OK is already settled.
		{input: "202, still settling", class: Transient, matches: func(a daemonAPIInput) bool {
			return a.status == http.StatusAccepted
		}},
		{class: NoFault},
	}},
	{DaemonControllerSecret, Log, []rule[daemonAPIInput]{
		{input: "400 unknown pluginContract", class: CallerFault, matches: func(a daemonAPIInput) bool {
			return a.status == http.StatusBadRequest && strings.Contains(a.message, `unknown field "pluginContract"`)
		}},
		daemonAPIAccepted, daemonAPIOutage, daemonAPIRefusal,
	}},
	{DaemonOperatorToken, Log, []rule[daemonAPIInput]{
		{input: "403", class: CallerFault, matches: func(a daemonAPIInput) bool { return a.status == http.StatusForbidden }},
		{class: NoFault},
	}},
}

func daemonAPIOperations() []Operation {
	return ruleOperations(DaemonAPIBoundary, daemonAPIRows[:])
}
