package contracts

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
)

const (
	verdictApp = "5341240"
	actionsApp = "15368"
)

func TestLegionVerdictRunsCountOnlyFromTheVerdictApp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, appID, verdictAppID string
		want                      ReviewerVerdict
	}{
		{name: "tester", appID: verdictApp, verdictAppID: verdictApp, want: VerdictTrusted},
		{name: "architect", appID: verdictApp, verdictAppID: verdictApp, want: VerdictTrusted},
		{name: checknames.LegionVerdictCheck, appID: verdictApp, verdictAppID: verdictApp, want: VerdictAppsOwnRun},
		{name: "tester", appID: actionsApp, verdictAppID: verdictApp, want: VerdictUntrusted},
		{name: "architect", appID: "", verdictAppID: verdictApp, want: VerdictUntrusted},
		{name: checknames.LegionVerdictCheck, appID: actionsApp, verdictAppID: verdictApp, want: VerdictUntrusted},
		{name: "tester", appID: verdictApp, verdictAppID: "", want: VerdictNoVerdictApp},
		{name: checknames.LegionVerdictCheck, appID: verdictApp, verdictAppID: "", want: VerdictNoVerdictApp},
		{name: "unit-tests", appID: actionsApp, verdictAppID: verdictApp, want: VerdictNotAVerdict},
		{name: "unit-tests", appID: actionsApp, verdictAppID: "", want: VerdictNotAVerdict},
	} {
		if got := ReviewerVerdictDecision(c.name, c.appID, c.verdictAppID); got != c.want {
			t.Errorf("ReviewerVerdictDecision(%q, %q, %q) = %d, want %d", c.name, c.appID, c.verdictAppID, got, c.want)
		}
	}
}

func TestMergeBotRunIsNoCIProof(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		want bool
	}{
		{name: checknames.MergeBotCheck, want: true},
		{name: checknames.MergeWindowCheck, want: true},
		{name: "ci-ok", want: false},
		{name: "merge-bot-check", want: false},
		{name: "", want: false},
	} {
		if got := SelfDependentCheck(c.name); got != c.want {
			t.Errorf("SelfDependentCheck(%q) = %t, want %t", c.name, got, c.want)
		}
	}
}
