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

	observations := githubTestObservations("check_run", body, "")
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

	observations := githubTestObservations("check_suite", body, "")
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

// A check_suite delivery whose action is requested or rerequested is GitHub asking the suite's App
// to run its checks, sent to that App alone: it maps to no observation, so the CI record never
// takes the queued suite it carries. A completed delivery maps to its suite. The two suites are
// this repository's, each captured with
//
//	gh api repos/cybermonklabs/legion/check-suites/<id> --jq '{id, status, conclusion, latest_check_runs_count, head_sha, head_branch, updated_at, app: {id: .app.id}, pull_requests: [.pull_requests[] | {number}]}'
//
// for 120620537894 (testdata/check_suite_queued_no_runs.json: an App's suite queued with no check
// run) and 120620605808 (testdata/check_suite_completed.json: GitHub Actions' suite completed with
// 48 runs). The API answers each with no pull request and the branch's name as head_branch, so the
// test wraps each in a check_suite webhook body whose suite names pull request 4464, as GitHub's
// event names an open pull request at that head.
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
			if observations := githubTestObservations("check_suite", webhook(action, captured(t, "check_suite_queued_no_runs.json")), ""); len(observations) != 0 {
				t.Fatalf("observations = %+v, want none", observations)
			}
		})
	}
	t.Run("a completed delivery maps to its suite", func(t *testing.T) {
		observations := githubTestObservations("check_suite", webhook("completed", captured(t, "check_suite_completed.json")), "")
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

// A commit status keeps the fields it is given, its state lower-cased: a status whose state is
// written in upper case, such as FAILURE, maps to the observation of the same status in lower
// case. A status with no link and no description maps with both empty.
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

// The record keeps a status in success, failure or error alone, whatever the case of its state.
// Every other state maps to no observation in either case: pending, which GitHub's REST listing
// gives a context that has not finished, and any other word. Neither does a status with no
// context or a head with no sha.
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

// What a status observation copies goes to the CI record, which goes to NATS whole, so each text is
// capped as a check run's is. The record is keyed by context, so a context past the cap keeps a
// digest of the whole context after its ellipsis: two contexts that share the kept text stay two
// entries, and one context keys the same entry every time.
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
