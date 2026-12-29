package contracts

import (
	"testing"

	"github.com/sjawhar/envoy/checknames"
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
