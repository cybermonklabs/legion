package fault_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

// Test status labels only match text owned by the policy, never provider prose.
func TestTheProviderPolicySortsEachTurnStatus(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status      int
		input       string
		class       fault.Class
		code, cause string
	}{
		{0, "", fault.Transient, "unknown", "a provider error"},
		{400, "", fault.Permanent, "400", "a provider error (HTTP 400)"},
		{401, "", fault.Transient, "401", "a provider error (HTTP 401)"},
		{403, "", fault.Transient, "403", "a provider error (HTTP 403)"},
		{404, "", fault.Permanent, "404", "a provider error (HTTP 404)"},
		{408, "", fault.Transient, "408", "a provider error (HTTP 408)"},
		{422, "", fault.Permanent, "422", "a provider error (HTTP 422)"},
		{429, "", fault.Transient, "429", "a provider error (HTTP 429)"},
		{499, "", fault.Permanent, "499", "a provider error (HTTP 499)"},
		{500, "", fault.Transient, "500", "a provider error (HTTP 500)"},
		{503, "", fault.Transient, "503", "a provider error (HTTP 503)"},
		{529, "", fault.Transient, "529", "a provider error (HTTP 529)"},
		{600, "", fault.Transient, "600", "a provider error (HTTP 600)"},
		{0, fault.CyberPolicy, fault.Transient, "cyber_policy", "OpenAI's cyber_policy refusal of this session's content"},
		{400, fault.CyberPolicy, fault.Transient, "cyber_policy", "OpenAI's cyber_policy refusal of this session's content (HTTP 400)"},
		{503, fault.CyberPolicy, fault.Transient, "cyber_policy", "OpenAI's cyber_policy refusal of this session's content (HTTP 503)"},
		{0, fault.CostCap, fault.Transient, "cost_cap", "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)"},
		{400, fault.CostCap, fault.Permanent, "cost_cap", "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)"},
		{429, fault.CostCap, fault.Transient, "cost_cap", "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)"},
		{0, fault.NoRoute, fault.Transient, "no_route", "no model this session may use can serve its turn (no_route)"},
		{400, fault.NoRoute, fault.Permanent, "no_route", "no model this session may use can serve its turn (no_route)"},
		{429, fault.NoRoute, fault.Transient, "no_route", "no model this session may use can serve its turn (no_route)"},
		{0, "unrecognized", fault.Transient, "unknown", "a provider error"},
	} {
		cause := errors.New("untrusted provider prose")
		got := fault.ProviderTurn(row.status, row.input, cause)
		checkFault(t, got, fault.ProviderBoundary, fault.Turn, row.class, row.code, cause)
		if got := fault.ProviderTurn(row.status, row.input, nil).Unwrap().Error(); got != row.cause {
			t.Errorf("ProviderTurn(%d, %q) cause = %q, want %q", row.status, row.input, got, row.cause)
		}
		if !strings.HasPrefix(got.Unwrap().Error(), row.cause+": ") {
			t.Errorf("ProviderTurn(%d, %q) did not retain the cause and original error: %v", row.status, row.input, got)
		}
	}
}

func TestAnOutOfRangeProviderReportStatusIsTakenAsAbsent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input, want int
		valid       bool
	}{
		{-1, 0, false},
		{0, 0, true},
		{99, 0, false},
		{100, 100, true},
		{400, 400, true},
		{599, 599, true},
		{600, 0, false},
	} {
		if got, valid := fault.ProviderReportStatus(row.input); got != row.want || valid != row.valid {
			t.Errorf("ProviderReportStatus(%d) = %d, %t, want %d, %t", row.input, got, valid, row.want, row.valid)
		}
	}
}
