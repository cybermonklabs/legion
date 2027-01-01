package fault

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/httpoutage"
)

const ProviderBoundary Boundary = "provider"

const Turn Op = "turn"

const (
	CyberPolicy = "cyber_policy"
	CostCap     = "cost_cap"
	NoRoute     = "no_route"
)

func ProviderTurn(status int, code string, err error) *Error {
	in := providerInput{status: status, code: code}
	if status != 0 && code != CostCap && code != NoRoute {
		in.statusText = strconv.Itoa(status)
	}
	f := ClassifyRules(ProviderBoundary, Turn, err, providerRows[:], in)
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

var providerRows = [...]RuleRow[providerInput]{
	{Turn, Architect, []Rule[providerInput]{
		{
			Input: "cyber_policy, any status", Class: Transient, Code: CyberPolicy,
			Matches: func(in providerInput) bool { return in.code == CyberPolicy },
		},
		{
			Input: "401, 403, 408, 429, 500 and above (including 529)", Class: Transient, CodeFrom: providerHTTPCode,
			Matches: func(in providerInput) bool {
				return httpoutage.Is(in.status) || in.status == http.StatusUnauthorized || in.status == http.StatusForbidden
			},
		},
		{
			Input: "other 4xx, including cost_cap and no_route", Class: Permanent, CodeFrom: providerHTTPCode,
			Matches: func(in providerInput) bool { return in.status >= 400 && in.status <= 499 },
		},
		{
			Input: "cost_cap without a permanent HTTP status", Class: Transient, Code: CostCap,
			Matches: func(in providerInput) bool { return in.code == CostCap },
		},
		{
			Input: "no_route without a permanent HTTP status", Class: Transient, Code: NoRoute,
			Matches: func(in providerInput) bool { return in.code == NoRoute },
		},
	}},
}

func providerOperations() []Operation {
	return RuleOperations(ProviderBoundary, providerRows[:])
}
