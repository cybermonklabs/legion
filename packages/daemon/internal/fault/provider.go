package fault

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/httpoutage"
)

// ProviderBoundary identifies the model provider as reported by a turn.
const ProviderBoundary Boundary = "provider"

// Turn carries supervise.classifyProviderError's outcome for a refused turn.
const Turn Op = "turn"

const (
	// CyberPolicy is the provider code for OpenAI's refusal of a session's content for cyber policy.
	CyberPolicy = "cyber_policy"
	// CostCap is the host code for a session that reached its configured cost limit.
	CostCap = "cost_cap"
	// NoRoute is Oh My Pi's route stop for a turn that no model the session may use can serve,
	// with none of them cooling: each is above the session's effort cap, or the turn holds it back
	// (spent usage, a usage reserve that the `fail-closed` policy keeps). The run ends before its
	// first request, with retryable false and no status. Only the result of the daemon's own prompt
	// carries the code: the pinned Oh My Pi gives an extension no route stop, so pi-legion reports
	// such a run as refused with no code (packages/pi-legion/src/turn-outcome.ts), and a turn that
	// ran no prompt of the daemon's is named as a provider error.
	NoRoute = "no_route"
)

// ProviderTurn sorts a turn already known to have failed. A zero status means
// the producer could not read one. The provider's prose does not affect the
// class or the cause, and the caller may pass it separately in err. A
// refusal's own explanation can be refused when sent back, so it never
// belongs in a prompt or notice.
//
// The host's cyber_policy code wins over any status, a gateway's 503 or 400
// among them, and clears: the plugin has already moved the session to the next
// model of its chain, and the refused model's cooldown ends by its time alone.
// A different 4xx can mean the request itself was malformed, so it is
// permanent unless it is an outage or a credential failure. A provider outage
// says to retry. A 401 or 403 needs a fleet credential fixed, not a failure
// against every affected claim.
//
// A statusless content filter can clear after the plugin changes models.
// A statusless credential failure (empty !command output or temporarily
// unavailable stored credentials, as of Oh My Pi 18.18.6-sami.20261119-162325)
// instead retries on the same model. A cost cap can clear when raised. A turn
// that no model the session may use can serve (NoRoute) sent no request, and
// clears when the usage that held its models back resets or a person raises
// the effort cap; it is named by its class, so the notice at a run of six says
// that no model may serve the session.
// Claude Code reports a status only on a result marked api_error; its
// statusless turns also retry.
func ProviderTurn(status int, code string, err error) *Error {
	in := providerInput{status: status, code: code}
	if status != 0 && code != CostCap && code != NoRoute {
		in.statusText = strconv.Itoa(status)
	}
	f := classifyRules(ProviderBoundary, Turn, err, providerRows[:], in)
	cause := "a provider error"
	switch f.Code {
	case CyberPolicy:
		cause = "OpenAI's cyber_policy refusal of this session's content"
	case CostCap:
		cause = "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)"
	case NoRoute:
		cause = "no model this session may use can serve its turn (no_route)"
	}
	if in.statusText != "" {
		cause += " (HTTP " + in.statusText + ")"
	}
	if err == nil {
		f.Err = errors.New(cause)
	} else {
		f.Err = fmt.Errorf("%s: %w", cause, err)
	}
	return f
}

// ProviderReportStatus normalizes a turn report before it counts toward the
// claim's provider-error run. An invalid HTTP status is treated as absent:
// the caller logs it without rejecting or losing the turn. This is a rule
// for reports, not for statuses passed directly to ProviderTurn.
func ProviderReportStatus(status int) (normalized int, valid bool) {
	if status != 0 && (status < 100 || status > 599) {
		return 0, false
	}
	return status, true
}

type providerInput struct {
	status     int
	code       string
	statusText string
}

func providerHTTPCode(in providerInput) string {
	if in.code == CostCap || in.code == NoRoute {
		return in.code
	}
	return in.statusText
}

var providerRows = [...]ruleRow[providerInput]{
	{Turn, Architect, []rule[providerInput]{
		// A gateway relays a cyber_policy refusal as a 503 or a 400, and a 400
		// alone would fail the claim; the plugin has already moved its model.
		{
			input: "cyber_policy, any status", class: Transient, code: CyberPolicy,
			matches: func(in providerInput) bool { return in.code == CyberPolicy },
		},
		// An outage can clear; a credential failure needs a fleet credential
		// fixed, not a failure against each affected claim.
		{
			input: "401, 403, 408, 429, 500 and above (including 529)", class: Transient, codeFrom: providerHTTPCode,
			matches: func(in providerInput) bool {
				return httpoutage.Is(in.status) || in.status == http.StatusUnauthorized || in.status == http.StatusForbidden
			},
		},
		{
			input: "other 4xx, including cost_cap and no_route", class: Permanent, codeFrom: providerHTTPCode,
			matches: func(in providerInput) bool { return in.status >= 400 && in.status <= 499 },
		},
		// A cost cap can clear when raised.
		{
			input: "cost_cap without a permanent HTTP status", class: Transient, code: CostCap,
			matches: func(in providerInput) bool { return in.code == CostCap },
		},
		// A usage limit or reserve that held the session's models back clears with time.
		{
			input: "no_route without a permanent HTTP status", class: Transient, code: NoRoute,
			matches: func(in providerInput) bool { return in.code == NoRoute },
		},
	}},
}

func providerOperations() []Operation {
	return ruleOperations(ProviderBoundary, providerRows[:])
}
