package contracts

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

// A check run or check suite, from a webhook body or a REST listing, goes through one normaliser.
// It keeps a run with a head, an id and a name, with or without a suite, and a suite with a head
// and an id; it refuses a run or a suite missing any of those. Each text is capped as an
// envelope's, and a run's name past the cap keeps a digest of the whole name (checkName), since
// the CI store keys a run by its name.
func TestNormalizeCIObservationRefusesAnIncompleteCheckAndCapsEachText(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	run := CIObservation{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: sha, AppID: "15368",
		CheckName: "unit", CheckRunID: 41, SuiteID: "900", Status: "completed", Conclusion: "success",
		URL: "https://github.com/acme/widgets/runs/41", ObservedAt: "2026-11-17T05:00:00Z",
	}
	suite := CIObservation{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: sha, AppID: "15368",
		SuiteID: "900", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-17T05:00:00Z",
	}
	if got, ok := NormalizeCIObservation(run, true); !ok || got != run {
		t.Fatalf("NormalizeCIObservation(run) = %+v, %v; want %+v", got, ok, run)
	}
	unsuited := run
	unsuited.SuiteID = ""
	if got, ok := NormalizeCIObservation(unsuited, true); !ok || got != unsuited {
		t.Fatalf("NormalizeCIObservation(a run naming no suite) = %+v, %v; want %+v", got, ok, unsuited)
	}
	if got, ok := NormalizeCIObservation(suite, false); !ok || got != suite {
		t.Fatalf("NormalizeCIObservation(suite) = %+v, %v; want %+v", got, ok, suite)
	}
	for name, edit := range map[string]func(*CIObservation){
		"no head": func(o *CIObservation) { o.SHA = "" },
		"no id":   func(o *CIObservation) { o.CheckRunID = 0 },
		"no name": func(o *CIObservation) { o.CheckName = "" },
	} {
		incomplete := run
		edit(&incomplete)
		if got, ok := NormalizeCIObservation(incomplete, true); ok {
			t.Errorf("a run with %s mapped to %+v; want none", name, got)
		}
	}
	for name, edit := range map[string]func(*CIObservation){
		"no head":     func(o *CIObservation) { o.SHA = "" },
		"no suite id": func(o *CIObservation) { o.SuiteID = "" },
	} {
		incomplete := suite
		edit(&incomplete)
		if got, ok := NormalizeCIObservation(incomplete, false); ok {
			t.Errorf("a suite with %s mapped to %+v; want none", name, got)
		}
	}
	long := strings.Repeat("u", 600_000)
	name := strings.Repeat("c", 3000)
	wordy := run
	wordy.CheckName, wordy.Status, wordy.Conclusion, wordy.URL, wordy.ObservedAt = name, long, long, long, long
	got, ok := NormalizeCIObservation(wordy, true)
	if !ok {
		t.Fatalf("NormalizeCIObservation(a run with long texts) mapped to nothing")
	}
	if got.CheckName != checkName(name) || got.CheckName == name {
		t.Fatalf("a long name is %.60q, want it keyed as the CI store keys a name (checkName)", got.CheckName)
	}
	for field, value := range map[string]string{"Status": got.Status, "Conclusion": got.Conclusion, "URL": got.URL, "ObservedAt": got.ObservedAt} {
		if value != strings.Repeat("u", maxEnvelopeTextRunes)+"…" {
			t.Errorf("%s has %d runes, want the first %d and an ellipsis", field, len([]rune(value)), maxEnvelopeTextRunes)
		}
	}
}

// A commit status keeps the fields it is given and its creator, its state lower-cased: GraphQL's
// StatusState is upper case (FAILURE) where REST's is lower case, and both map to one observation.
// A status with no link and no description maps with both empty, and one whose creator GitHub
// named none maps with no creator.
func TestNormalizeStatusObservationKeepsAStatusAndItsCreator(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	listed := StatusObservation{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: sha,
		Context: "ci/preview", State: "failure", CreatedAt: "2026-11-17T05:00:00Z",
		URL: "https://ci.example.com/acme/widgets/4021", Description: "The preview build failed",
		CreatorLogin: "ci-bot", CreatorID: 9001,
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
	if got, ok := NormalizeStatusObservation(bare); !ok || got != bare {
		t.Fatalf("NormalizeStatusObservation(no link, description or creator) = %+v, %v; want %+v", got, ok, bare)
	}
}

// The record keeps the newest status of a context in success, failure, error or pending, whatever
// the case of its state, so a newer pending status replaces an earlier success there. GraphQL's
// EXPECTED, which names a context no status was posted for, and any other word map to no
// observation, and neither does a status with no context or a head with no sha.
func TestNormalizeStatusObservationKeepsEachStateTheRecordKeeps(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	status := func(context, state string) StatusObservation {
		return StatusObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: sha, Context: context, State: state, CreatedAt: "2026-11-17T05:00:00Z",
			CreatorLogin: "ci-bot", CreatorID: 9001}
	}
	for _, state := range []string{"success", "failure", "error", "pending", "SUCCESS", "FAILURE", "ERROR", "PENDING"} {
		got, ok := NormalizeStatusObservation(status("ci/build", state))
		if !ok || got.State != strings.ToLower(state) || got.CreatorLogin != "ci-bot" || got.CreatorID != 9001 {
			t.Errorf("a status in %s = %+v, %v; want it mapped in %s with its creator", state, got, ok, strings.ToLower(state))
		}
	}
	for _, state := range []string{"EXPECTED", "expected", "", "cancelled"} {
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
	for _, state := range []string{"success", "failure", "error", "pending"} {
		if !CommitStatusState(state) {
			t.Errorf("CommitStatusState(%q) = false, want true", state)
		}
	}
	for _, state := range []string{"expected", "SUCCESS", "PENDING", ""} {
		if CommitStatusState(state) {
			t.Errorf("CommitStatusState(%q) = true, want false", state)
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
	got := observe(t, StatusObservation{URL: long, Description: long, CreatedAt: long, CreatorLogin: long})
	for field, value := range map[string]string{"URL": got.URL, "Description": got.Description, "CreatedAt": got.CreatedAt, "CreatorLogin": got.CreatorLogin} {
		if value != strings.Repeat("u", 2048)+"…" {
			t.Fatalf("%s has %d runes, want the first 2,048 and an ellipsis", field, len([]rune(value)))
		}
	}
}

// workflowRunBody is a workflow_run delivery of acme/widgets whose run, check suite 136000000001,
// was started by event at sha and lists pullRequests.
func workflowRunBody(event, sha string, pullRequests ...float64) map[string]any {
	listed := make([]any, 0, len(pullRequests))
	for _, number := range pullRequests {
		listed = append(listed, map[string]any{"number": number})
	}
	return map[string]any{
		"action": "completed",
		"workflow_run": map[string]any{
			"id": float64(44860519340), "check_suite_id": float64(136000000001), "event": event,
			"head_sha": sha, "path": ".github/workflows/ci.yaml", "pull_requests": listed,
		},
		"repository": map[string]any{"name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}},
	}
}

// A workflow_run names its check suite and the event that started it: it maps to one observation
// for each pull request it lists, and to none where it lists no pull request, for another event's
// body, or for a body that names no suite, no event or no head.
func TestGithubSuiteEventObservationsMapsAWorkflowRun(t *testing.T) {
	t.Parallel()
	const sha = "a368687e0000000000000000000000000000beef"
	got := GithubSuiteEventObservations("workflow_run", workflowRunBody("workflow_dispatch", sha, 3513, 3514))
	want := []SuiteEventObservation{
		{Owner: "acme", Repo: "widgets", Number: "3513", SHA: sha, SuiteID: "136000000001", Event: "workflow_dispatch"},
		{Owner: "acme", Repo: "widgets", Number: "3514", SHA: sha, SuiteID: "136000000001", Event: "workflow_dispatch"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("GithubSuiteEventObservations = %+v, want %+v", got, want)
	}
	for name, body := range map[string]map[string]any{
		"no pull request": workflowRunBody("pull_request", sha),
		"no suite": func() map[string]any {
			body := workflowRunBody("pull_request", sha, 3513)
			delete(body["workflow_run"].(map[string]any), "check_suite_id")
			return body
		}(),
		"no event": workflowRunBody("", sha, 3513),
		"no head":  workflowRunBody("pull_request", "", 3513),
	} {
		if got := GithubSuiteEventObservations("workflow_run", body); got != nil {
			t.Errorf("a workflow run with %s mapped to %+v, want none", name, got)
		}
	}
	if got := GithubSuiteEventObservations("check_suite", workflowRunBody("pull_request", sha, 3513)); got != nil {
		t.Errorf("a check_suite body mapped to suite events %+v, want none", got)
	}
}

// GitHub counts a GitHub Actions run for a pull request only where one of six events started its
// workflow run ("Troubleshooting required status checks", docs.github.com, "Checks from some
// workflow jobs are not evaluated"); every other event, a workflow_dispatch run of the branch among
// them, and an empty event are not counted.
func TestCountedWorkflowEventHoldsTheSixEventsGitHubEvaluates(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"push", "pull_request", "pull_request_review", "pull_request_target", "deployment", "deployment_status"} {
		if !CountedWorkflowEvent(event) {
			t.Errorf("CountedWorkflowEvent(%q) = false, want true", event)
		}
	}
	for _, event := range []string{"workflow_dispatch", "merge_group", "dynamic", "repository_dispatch", "schedule", "", "PUSH"} {
		if CountedWorkflowEvent(event) {
			t.Errorf("CountedWorkflowEvent(%q) = true, want false", event)
		}
	}
}
