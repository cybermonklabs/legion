package contracts

import (
	"testing"

	"github.com/sjawhar/envoy/checknames"
)

// The verdict App's id and GitHub Actions' App's, as the text of the numbers GitHub's own JSON
// carries them as.
const (
	verdictApp = "5341240"
	actionsApp = "15368"
)

// The verdict rule decides one check run by its name and the App that created it. A `tester` or
// `architect` run is a verdict only when the verdict App created it, and a `legion-verdict` run is
// recorded from no App: the verdict App's is its own output, and any other App's is untrusted.
// None is judged while the verdict App is unset, and every other run is no verdict at all.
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

// A check run that passes on a head only after a decision it would gate proves no Verification
// check: the merge bot's `merge-bot`, which passes only after the head's group passed while a group
// takes only approved heads, and the merge window's `merge-window`. Any other name is CI's, a CI
// job whose name starts like the bot's included.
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
