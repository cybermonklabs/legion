package agentdef

import (
	"math"
	"strings"
	"testing"
)

// TestBudgetLimits holds harness.budgets to its rules: the longest prefix that starts a key names
// its limit, a key no prefix starts has none, and a budget with no prefix, a daily_usd that is not
// a positive finite number, or a prefix listed twice is refused. Control budget-first-prefix: a
// limit taken from the first matching prefix gives answers:P the broader budget's 100.
func TestBudgetLimits(t *testing.T) {
	t.Parallel()
	budgets := Budgets{{KeyPrefix: "answers:", DailyUSD: 100}, {KeyPrefix: "answers:P", DailyUSD: 50}}
	if err := budgets.Validate(); err != nil {
		t.Fatalf("Validate of a valid list: %v", err)
	}
	for key, want := range map[string]float64{"answers:P": 50, "answers:Q": 100, "other:P": 0, "": 0} {
		if got := budgets.Limit(key); got != want {
			t.Errorf("the longest prefix did not name the limit of %q: got %v, want %v", key, got, want)
		}
	}
	for name, bad := range map[string]Budgets{
		"no prefix":      {{DailyUSD: 1}},
		"zero":           {{KeyPrefix: "a", DailyUSD: 0}},
		"negative":       {{KeyPrefix: "a", DailyUSD: -1}},
		"not a number":   {{KeyPrefix: "a", DailyUSD: math.NaN()}},
		"infinite":       {{KeyPrefix: "a", DailyUSD: math.Inf(1)}},
		"a prefix twice": {{KeyPrefix: "a", DailyUSD: 1}, {KeyPrefix: "a", DailyUSD: 2}},
	} {
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "harness.budgets") {
			t.Errorf("Validate with %s = %v; want a refusal naming harness.budgets", name, err)
		}
	}
}
