package contracts

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGithubCIObservationsUsesCheckRunStartedAtBeforeCompletion(t *testing.T) {
	t.Parallel()
	body := map[string]any{
		"repository": map[string]any{
			"name":  "example-repo",
			"owner": map[string]any{"login": "example-org"},
		},
		"check_run": map[string]any{
			"id":            float64(987654321),
			"name":          "unit-tests",
			"status":        "in_progress",
			"head_sha":      "abcdef1234567",
			"started_at":    "2026-09-07T02:00:00Z",
			"pull_requests": []any{map[string]any{"number": float64(42)}},
		},
	}

	observations := GithubCIObservations("check_run", body, "")
	if len(observations) != 1 {
		t.Fatalf("observations = %d, want 1", len(observations))
	}
	if observations[0].ObservedAt != "2026-09-07T02:00:00Z" {
		t.Errorf("check run started timestamp = %q", observations[0].ObservedAt)
	}
}

func TestGithubCIObservationsExtractCheckSuite(t *testing.T) {
	t.Parallel()
	body := map[string]any{
		"repository": map[string]any{
			"name":  "example-repo",
			"owner": map[string]any{"login": "example-org"},
		},
		"check_suite": map[string]any{
			"id":            float64(123456789),
			"status":        "in_progress",
			"conclusion":    nil,
			"head_sha":      "abcdef1234567890abcdef1234567890abcdef12",
			"app":           map[string]any{"id": float64(15368)},
			"pull_requests": []any{map[string]any{"number": float64(42)}},
			"updated_at":    "2026-09-07T03:01:00Z",
		},
	}

	observations := GithubCIObservations("check_suite", body, "")
	if len(observations) != 1 {
		t.Fatalf("observations = %d, want 1", len(observations))
	}
	observation := observations[0]
	if observation.SuiteID != "123456789" || observation.AppID != "15368" {
		t.Fatalf("suite identity = %+v", observation)
	}
	if observation.Status != "in_progress" || observation.Conclusion != "" {
		t.Fatalf("suite state = %+v", observation)
	}
	if observation.ObservedAt != "2026-09-07T03:01:00Z" {
		t.Errorf("check suite observation timestamp = %q", observation.ObservedAt)
	}
}

func TestGithubCIObservationsLeavesOutASuiteRequestToItsApp(t *testing.T) {
	t.Parallel()
	const sha = "4198cda5fd0ae76e055089846f40f7be0d10dcf4"
	captured := func(t *testing.T, file string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		suite := map[string]any{}
		if err := json.Unmarshal(raw, &suite); err != nil {
			t.Fatalf("decode fixture: %v", err)
		}
		return suite
	}
	webhook := func(action string, suite map[string]any) map[string]any {
		suite["pull_requests"] = []any{map[string]any{"number": float64(4464)}}
		return map[string]any{
			"action":      action,
			"check_suite": suite,
			"repository": map[string]any{
				"full_name": "cybermonklabs/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "cybermonklabs"},
			},
		}
	}
	for _, action := range []string{"requested", "rerequested"} {
		t.Run("a "+action+" delivery maps to nothing", func(t *testing.T) {
			if observations := GithubCIObservations("check_suite", webhook(action, captured(t, "check_suite_queued_no_runs.json")), ""); len(observations) != 0 {
				t.Fatalf("observations = %+v, want none", observations)
			}
		})
	}
	t.Run("a completed delivery maps to its suite", func(t *testing.T) {
		observations := GithubCIObservations("check_suite", webhook("completed", captured(t, "check_suite_completed.json")), "")
		want := CIObservation{
			Owner: "cybermonklabs", Repo: "legion", Number: "4464", SHA: sha,
			AppID: "15368", SuiteID: "120620605808", Status: "completed", Conclusion: "success",
			ObservedAt: "2026-11-19T16:20:04Z",
		}
		if len(observations) != 1 || observations[0] != want {
			t.Fatalf("observations = %+v, want only %+v", observations, want)
		}
	})
}

func TestACheckRunObservationKeepsItsSuiteStartAndEnd(t *testing.T) {
	t.Parallel()
	body := map[string]any{
		"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
		"check_run": map[string]any{
			"id":            float64(149587544943),
			"name":          "unit-tests-2 / test",
			"status":        "completed",
			"conclusion":    "success",
			"head_sha":      "3c49b5c038a1488fa186b1f9cf2982f0a272b697",
			"started_at":    "2026-12-10T23:05:01Z",
			"completed_at":  "2026-12-10T23:09:44Z",
			"app":           map[string]any{"id": float64(15368)},
			"check_suite":   map[string]any{"id": float64(131569176232)},
			"pull_requests": []any{map[string]any{"number": float64(42)}},
		},
	}
	observations := GithubCIObservations("check_run", body, "")
	if len(observations) != 1 {
		t.Fatalf("observations = %+v, want one", observations)
	}
	got := observations[0]
	if got.SuiteID != "131569176232" || got.StartedAt != "2026-12-10T23:05:01Z" || got.CompletedAt != "2026-12-10T23:09:44Z" {
		t.Fatalf("observation = %+v, want suite 131569176232, start 23:05:01Z and end 23:09:44Z", got)
	}
}

func TestAWorkflowRunMapsToItsSuitesFactsForEachPullRequestItLists(t *testing.T) {
	t.Parallel()
	body := func(edit func(run map[string]any)) map[string]any {
		run := map[string]any{
			"id":             float64(48668129440),
			"check_suite_id": float64(131569172323),
			"head_sha":       "3c49b5c038a1488fa186b1f9cf2982f0a272b697",
			"path":           ".github/workflows/pull-request.yaml",
			"event":          "pull_request",
			"run_attempt":    float64(2),
			"run_started_at": "2026-12-10T23:21:56Z",
			"pull_requests":  []any{map[string]any{"number": float64(11155)}, map[string]any{"number": float64(11160)}},
		}
		if edit != nil {
			edit(run)
		}
		return map[string]any{
			"action":       "requested",
			"repository":   map[string]any{"name": "infra", "owner": map[string]any{"login": "acme"}},
			"workflow_run": run,
		}
	}
	want := SuiteEventObservation{
		Owner: "acme", Repo: "infra", SHA: "3c49b5c038a1488fa186b1f9cf2982f0a272b697",
		SuiteID: "131569172323", Event: "pull_request", Path: ".github/workflows/pull-request.yaml",
		RunID: "48668129440", Attempt: 2, RunStartedAt: "2026-12-10T23:21:56Z",
	}
	got := GithubSuiteEventObservations("workflow_run", body(nil))
	if len(got) != 2 {
		t.Fatalf("observations = %+v, want one for each of the two pull requests", got)
	}
	for i, number := range []string{"11155", "11160"} {
		expected := want
		expected.Number = number
		if got[i] != expected {
			t.Errorf("observation %d = %+v, want %+v", i, got[i], expected)
		}
	}
	for name, refused := range map[string]map[string]any{
		"no pull request": body(func(run map[string]any) { run["pull_requests"] = []any{} }),
		"no suite":        body(func(run map[string]any) { delete(run, "check_suite_id") }),
		"no event":        body(func(run map[string]any) { delete(run, "event") }),
	} {
		if got := GithubSuiteEventObservations("workflow_run", refused); got != nil {
			t.Errorf("a delivery with %s maps to %+v, want none", name, got)
		}
	}
	if got := GithubSuiteEventObservations("workflow_job", body(nil)); got != nil {
		t.Errorf("a workflow_job delivery maps to %+v, want none", got)
	}
}

func TestNormalizeStatusObservationKeepsAStatusAndLowerCasesItsState(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	listed := StatusObservation{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: sha,
		Context: "ci/preview", State: "failure", CreatedAt: "2026-11-17T05:00:00Z",
		URL: "https://ci.example.com/acme/widgets/4021", Description: "The preview build failed",
	}
	want := listed
	if got, ok := NormalizeStatusObservation(listed); !ok || got != want {
		t.Fatalf("NormalizeStatusObservation(failure) = %+v, %v; want %+v", got, ok, want)
	}
	upper := listed
	upper.State = "FAILURE"
	if got, ok := NormalizeStatusObservation(upper); !ok || got != want {
		t.Fatalf("NormalizeStatusObservation(FAILURE) = %+v, %v; want %+v", got, ok, want)
	}
	bare := StatusObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: sha, Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T05:00:00Z"}
	if got, ok := NormalizeStatusObservation(bare); !ok || got.URL != "" || got.Description != "" || got.State != "success" {
		t.Fatalf("NormalizeStatusObservation(no link, no description) = %+v, %v; want a success with both empty", got, ok)
	}
}

func TestNormalizeStatusObservationKeepsOnlyATerminalStatus(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	status := func(context, state string) StatusObservation {
		return StatusObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: sha, Context: context, State: state, CreatedAt: "2026-11-17T05:00:00Z"}
	}
	for _, state := range []string{"success", "failure", "error", "SUCCESS", "FAILURE", "ERROR"} {
		if got, ok := NormalizeStatusObservation(status("ci/build", state)); !ok || got.State != strings.ToLower(state) {
			t.Errorf("a status in %s = %+v, %v; want it mapped in %s", state, got, ok, strings.ToLower(state))
		}
	}
	for _, state := range []string{"pending", "PENDING", "EXPECTED", "expected", "", "cancelled"} {
		if got, ok := NormalizeStatusObservation(status("ci/build", state)); ok {
			t.Errorf("a status in %q mapped to %+v; want none", state, got)
		}
	}
	if got, ok := NormalizeStatusObservation(status("", "success")); ok {
		t.Errorf("a status with no context mapped to %+v; want none", got)
	}
	noHead := status("ci/build", "success")
	noHead.SHA = ""
	if got, ok := NormalizeStatusObservation(noHead); ok {
		t.Errorf("a status of no head mapped to %+v; want none", got)
	}
	for _, state := range []string{"success", "failure", "error"} {
		if !TerminalStatusState(state) {
			t.Errorf("TerminalStatusState(%q) = false, want true", state)
		}
	}
	for _, state := range []string{"pending", "expected", "SUCCESS", ""} {
		if TerminalStatusState(state) {
			t.Errorf("TerminalStatusState(%q) = true, want false", state)
		}
	}
}

func TestAStatusIsCappedAtTheEnvelopeTextCap(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	observe := func(t *testing.T, status StatusObservation) StatusObservation {
		t.Helper()
		status.Owner, status.Repo, status.Number, status.SHA, status.State = "acme", "widgets", "7", sha, "success"
		status.Context = cmp.Or(status.Context, "ci/build")
		status.CreatedAt = cmp.Or(status.CreatedAt, "2026-11-17T05:00:00Z")
		got, ok := NormalizeStatusObservation(status)
		if !ok {
			t.Fatalf("NormalizeStatusObservation(%.60v) mapped to nothing", status)
		}
		return got
	}
	shared := strings.Repeat("c", 3000)
	first := observe(t, StatusObservation{Context: shared + "/lint"}).Context
	second := observe(t, StatusObservation{Context: shared + "/test"}).Context
	if first == second {
		t.Fatalf("two contexts sharing their first %d runes capped to one: %.60q", maxEnvelopeTextRunes, first)
	}
	if again := observe(t, StatusObservation{Context: shared + "/lint"}).Context; again != first {
		t.Fatalf("one context capped two ways: %.60q and %.60q", first, again)
	}
	if first != checkName(shared+"/lint") {
		t.Fatalf("a capped context is %.60q, want it keyed as a check name is (checkName)", first)
	}
	if !strings.HasPrefix(first, strings.Repeat("c", 2048)+"… ") || len([]rune(first)) != 2048+2+16 {
		t.Fatalf("capped context %.60q (%d runes) does not keep the first 2,048 runes, an ellipsis and a digest", first, len([]rune(first)))
	}
	long := strings.Repeat("u", 600_000)
	got := observe(t, StatusObservation{URL: long, Description: long, CreatedAt: long})
	for field, value := range map[string]string{"URL": got.URL, "Description": got.Description, "CreatedAt": got.CreatedAt} {
		if value != strings.Repeat("u", 2048)+"…" {
			t.Fatalf("%s has %d runes, want the first 2,048 and an ellipsis", field, len([]rune(value)))
		}
	}
}
