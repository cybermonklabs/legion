package fault

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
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
// class or the cause, and the caller may pass it separately in err.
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
	if code != CyberPolicy {
		switch {
		case status >= http.StatusInternalServerError, status == http.StatusRequestTimeout, status == http.StatusTooManyRequests,
			status == http.StatusUnauthorized, status == http.StatusForbidden:
			if recorded == UnknownCode {
				recorded = strconv.Itoa(status)
			}
		case status >= 400 && status <= 499:
			class = Permanent
			if recorded == UnknownCode {
				recorded = strconv.Itoa(status)
			}
		}
	}
	if status != 0 && code != CostCap {
		cause += " (HTTP " + strconv.Itoa(status) + ")"
	}
	if err == nil {
		err = errors.New(cause)
	} else {
		err = fmt.Errorf("%s: %w", cause, err)
	}
	return &Error{ProviderBoundary, Turn, class, recorded, err}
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
