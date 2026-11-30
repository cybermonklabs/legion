package contracts

import "testing"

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
		{name: LegionVerdictCheck, appID: verdictApp, verdictAppID: verdictApp, want: VerdictAppsOwnRun},
		{name: "tester", appID: actionsApp, verdictAppID: verdictApp, want: VerdictUntrusted},
		{name: "architect", appID: "", verdictAppID: verdictApp, want: VerdictUntrusted},
		{name: LegionVerdictCheck, appID: actionsApp, verdictAppID: verdictApp, want: VerdictUntrusted},
		{name: "tester", appID: verdictApp, verdictAppID: "", want: VerdictNoVerdictApp},
		{name: LegionVerdictCheck, appID: verdictApp, verdictAppID: "", want: VerdictNoVerdictApp},
		{name: "unit-tests", appID: actionsApp, verdictAppID: verdictApp, want: VerdictNotAVerdict},
		{name: "unit-tests", appID: actionsApp, verdictAppID: "", want: VerdictNotAVerdict},
	} {
		if got := ReviewerVerdictDecision(c.name, c.appID, c.verdictAppID); got != c.want {
			t.Errorf("ReviewerVerdictDecision(%q, %q, %q) = %d, want %d", c.name, c.appID, c.verdictAppID, got, c.want)
		}
	}
}

// The verdict App's own `legion-verdict` run, in any state, maps to the observation the rule
// reads, its name and its App as the webhook carries them, and the rule leaves it out
// (VerdictAppsOwnRun): it is the Legion daemon's output, not a CI result. The same run of another
// App is untrusted, and the verdict App's `tester` run is a verdict.
func TestLegionVerdictRunOfTheVerdictAppIsLeftOutOfTheCIRecord(t *testing.T) {
	t.Parallel()
	run := func(name, app, action, status string) map[string]any {
		return map[string]any{
			"action": action,
			"check_run": map[string]any{
				"id": float64(700), "name": name, "status": status, "conclusion": "failure",
				"completed_at": "2026-11-20T03:00:00Z", "app": map[string]any{"id": app},
				"head_sha":      "abcdef1234567890abcdef1234567890abcdef12",
				"pull_requests": []any{map[string]any{"number": float64(42)}},
			},
			"repository": map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}},
		}
	}
	decided := func(t *testing.T, body map[string]any) ReviewerVerdict {
		t.Helper()
		observations := GithubCIObservations("check_run", body, verdictApp)
		if len(observations) != 1 {
			t.Fatalf("the run maps to %+v, want one observation", observations)
		}
		return ReviewerVerdictDecision(observations[0].CheckName, observations[0].AppID, verdictApp)
	}
	for _, c := range []struct{ action, status string }{
		{action: "created", status: "queued"},
		{action: "created", status: "in_progress"},
		{action: "completed", status: "completed"},
	} {
		if got := decided(t, run(LegionVerdictCheck, verdictApp, c.action, c.status)); got != VerdictAppsOwnRun {
			t.Errorf("the verdict App's %s legion-verdict run is decided %d, want it left out as the App's own", c.status, got)
		}
	}
	if got := decided(t, run(LegionVerdictCheck, actionsApp, "completed", "completed")); got != VerdictUntrusted {
		t.Errorf("another App's legion-verdict run is decided %d, want untrusted", got)
	}
	if got := decided(t, run("tester", verdictApp, "completed", "completed")); got != VerdictTrusted {
		t.Errorf("the verdict App's tester run is decided %d, want a verdict", got)
	}
}
