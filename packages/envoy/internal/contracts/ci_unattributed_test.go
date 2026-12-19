package contracts

import "testing"

// unattributedRun is a completed check_run delivery of acme/widgets, from the App appID as GitHub
// writes an App's id, whose check suite's head branch is branch and whose pull_requests list is
// pulls.
func unattributedRun(appID float64, branch string, pulls []any) map[string]any {
	return map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id":            float64(500),
			"name":          "unit",
			"status":        "completed",
			"conclusion":    "success",
			"head_sha":      "abcdef1234567890abcdef1234567890abcdef12",
			"completed_at":  "2026-12-17T03:01:00Z",
			"app":           map[string]any{"id": appID},
			"check_suite":   map[string]any{"id": float64(900), "head_branch": branch},
			"pull_requests": pulls,
		},
		"repository": map[string]any{
			"name":  "widgets",
			"owner": map[string]any{"login": "acme"},
		},
	}
}

// unattributedSuite is a check_suite delivery of acme/widgets in action, from the App appID, whose
// pull_requests list is pulls.
func unattributedSuite(action string, appID float64, pulls []any) map[string]any {
	return map[string]any{
		"action": action,
		"check_suite": map[string]any{
			"id":            float64(900),
			"status":        "completed",
			"conclusion":    "success",
			"head_sha":      "abcdef1234567890abcdef1234567890abcdef12",
			"head_branch":   "feature/x",
			"app":           map[string]any{"id": appID},
			"updated_at":    "2026-12-17T03:01:00Z",
			"pull_requests": pulls,
		},
		"repository": map[string]any{
			"name":  "widgets",
			"owner": map[string]any{"login": "acme"},
		},
	}
}

// GithubCIUnattributed maps a CI delivery that names no pull request to the observation
// GithubCIObservations would map it to for one, with Number empty, under the same verdict and
// suite rules; and it maps nothing where GithubCIObservations takes the delivery itself, which is
// every delivery that names a pull request, through its pull_requests list or through a
// refs/pull/<n>/head head branch.
func TestGithubCIUnattributedMapsADeliveryThatNamesNoPullRequest(t *testing.T) {
	t.Parallel()
	// The verdict App's id, as the handler's setting writes it and as GitHub writes it in a body;
	// actionsApp is GitHub Actions' App, whose suite can hold a head, and otherApp one whose
	// cannot (GithubSuiteCanHold).
	const verdictApp, verdictAppID = "77", float64(77)
	const actionsApp, otherApp = float64(15368), float64(99)
	listed := []any{map[string]any{"number": float64(7)}}
	// attributed is what GithubCIObservations maps body to for the one pull request it names.
	attributed := func(t *testing.T, event string, body map[string]any) CIObservation {
		t.Helper()
		observations := GithubCIObservations(event, testGithubEvent(event, body), verdictApp)
		if len(observations) != 1 {
			t.Fatalf("GithubCIObservations of the same delivery naming #7 = %+v, want one observation", observations)
		}
		return observations[0]
	}
	t.Run("a run that names no pull request", func(t *testing.T) {
		t.Parallel()
		want := attributed(t, "check_run", unattributedRun(actionsApp, "feature/x", listed))
		want.Number = ""
		got, ok := GithubCIUnattributed("check_run", testGithubEvent("check_run", unattributedRun(actionsApp, "feature/x", []any{})), verdictApp)
		if !ok || got != want {
			t.Fatalf("GithubCIUnattributed = %+v, %t, want %+v, true", got, ok, want)
		}
	})
	t.Run("a run of another App", func(t *testing.T) {
		t.Parallel()
		want := attributed(t, "check_run", unattributedRun(otherApp, "feature/x", listed))
		want.Number = ""
		got, ok := GithubCIUnattributed("check_run", testGithubEvent("check_run", unattributedRun(otherApp, "feature/x", []any{})), verdictApp)
		if !ok || got != want {
			t.Fatalf("GithubCIUnattributed = %+v, %t, want %+v, true", got, ok, want)
		}
	})
	t.Run("a completed suite that lists no pull request", func(t *testing.T) {
		t.Parallel()
		want := attributed(t, "check_suite", unattributedSuite("completed", actionsApp, listed))
		want.Number = ""
		want.SuiteListsNoPullRequest = true
		got, ok := GithubCIUnattributed("check_suite", testGithubEvent("check_suite", unattributedSuite("completed", actionsApp, []any{})), verdictApp)
		if !ok || got != want {
			t.Fatalf("GithubCIUnattributed = %+v, %t, want %+v, true", got, ok, want)
		}
		if !got.SuiteListsNoPullRequest {
			t.Fatalf("the suite's empty pull_requests list is not kept: %+v", got)
		}
	})
	none := []struct {
		name  string
		event string
		body  map[string]any
	}{
		{"a requested suite", "check_suite", unattributedSuite("requested", actionsApp, []any{})},
		{"a rerequested suite", "check_suite", unattributedSuite("rerequested", actionsApp, []any{})},
		{"a suite of an App that cannot hold a head", "check_suite", unattributedSuite("completed", otherApp, []any{})},
		{"the verdict App's own suite", "check_suite", unattributedSuite("completed", verdictAppID, []any{})},
		{"a run that lists a pull request", "check_run", unattributedRun(actionsApp, "feature/x", listed)},
		{"a run whose suite's head branch names a pull request", "check_run", unattributedRun(actionsApp, "refs/pull/7/head", []any{})},
		{"a commit status", "status", map[string]any{
			"sha":   "abcdef1234567890abcdef1234567890abcdef12",
			"state": "success",
			"repository": map[string]any{
				"name":  "widgets",
				"owner": map[string]any{"login": "acme"},
			},
		}},
	}
	for _, row := range none {
		t.Run(row.name+" maps to nothing", func(t *testing.T) {
			t.Parallel()
			if got, ok := GithubCIUnattributed(row.event, testGithubEvent(row.event, row.body), verdictApp); ok {
				t.Fatalf("GithubCIUnattributed = %+v, true, want no observation", got)
			}
		})
	}
	t.Run("a run with no head_sha maps to nothing", func(t *testing.T) {
		t.Parallel()
		body := unattributedRun(actionsApp, "feature/x", []any{})
		delete(body["check_run"].(map[string]any), "head_sha")
		if got, ok := GithubCIUnattributed("check_run", testGithubEvent("check_run", body), verdictApp); ok {
			t.Fatalf("GithubCIUnattributed = %+v, true, want no observation", got)
		}
	})
}
