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
	// CyberPolicy is the provider code for a content refusal that holds the issue.
	CyberPolicy = "cyber_policy"
	// CostCap is the host code for a session that reached its configured cost limit.
	CostCap = "cost_cap"
)

// ProviderTurn sorts a turn already known to have failed. A zero status means
// the producer could not read one. The provider's prose does not affect the
// class or the cause, and the caller may pass it separately in err. A
// refusal's own explanation can be refused when sent back, so it never
// belongs in a prompt or notice (dispatch://INFRA-956/artifact/cause-evidence-md).
//
// The host's cyber_policy code wins even under a gateway's 503. Retrying
// sends a prompt from outside the session, which ends Oh My Pi's hold and
// sends the refused content again. A different 4xx can mean the request
// itself was malformed, so it is permanent unless it is an outage or a
// credential failure. A provider outage says to retry. A 401 or 403 needs
// a fleet credential fixed, not a failure against every affected claim
// (dispatch://INFRA-956/comment/838bf35d-69dd-4fb2-a1b3-4b474b4525b3).
//
// A statusless content filter can clear after the plugin changes models.
// A statusless credential failure (empty !command output or temporarily
// unavailable stored credentials, as of Oh My Pi 18.18.6-sami.20261119-162325)
// instead retries on the same model. A cost cap can clear when raised.
// Claude Code reports a status only on a result marked api_error; its
// statusless turns also retry.
func ProviderTurn(status int, code string, err error) *Error {
	class, recorded := Transient, UnknownCode
	cause := "a provider error"
	switch code {
	case CyberPolicy:
		class, recorded = Permanent, code
		cause = "OpenAI's cyber_policy refusal of this session's content"
	case CostCap:
		recorded = code
		cause = "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)"
	}
	var statusText string
	if status != 0 && code != CostCap {
		statusText = strconv.Itoa(status)
	}
	if code != CyberPolicy {
		switch {
		case httpoutage.Is(status), status == http.StatusUnauthorized, status == http.StatusForbidden:
			if recorded == UnknownCode {
				recorded = statusText
			}
		case status >= 400 && status <= 499:
			class = Permanent
			if recorded == UnknownCode {
				recorded = statusText
			}
		}
	}
	if statusText != "" {
		cause += " (HTTP " + statusText + ")"
	}
	if err == nil {
		err = errors.New(cause)
	} else {
		err = fmt.Errorf("%s: %w", cause, err)
	}
	return &Error{ProviderBoundary, Turn, class, recorded, err}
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

// providerOperations lists the known turn refusals, including codes that take
// precedence over a gateway's HTTP answer.
func providerOperations() []Operation {
	return []Operation{{ProviderBoundary, Turn, Architect, []KnownError{
		{"cyber_policy, any status", Permanent},
		{"401, 403, 408, 429, 500 and above (including 529)", Transient},
		{"other 4xx, including cost_cap", Permanent},
		{"cost_cap without a permanent HTTP status", Transient},
	}}}
}
