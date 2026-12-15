package contracts

import (
	"encoding/json"
	"fmt"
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

// A commit status maps from the shape GitHub's REST answer lists it in, and the reconcile maps a
// status its GraphQL query read into the same shape with GraphQL's upper-case state, so both map to
// one observation. The sha and the number are the caller's; a null link or description is empty.
func TestGithubStatusObservationMapsAListedStatus(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	rest := map[string]any{
		"id":          float64(4021),
		"context":     "ci/preview",
		"state":       "failure",
		"created_at":  "2026-11-17T05:00:00Z",
		"updated_at":  "2026-11-17T05:00:00Z",
		"target_url":  "https://ci.example.com/acme/widgets/4021",
		"description": "The preview build failed",
	}
	got, ok := GithubStatusObservation(rest, "acme", "widgets", "7", sha)
	want := StatusObservation{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: sha,
		ID:      "4021",
		Context: "ci/preview", State: "failure", CreatedAt: "2026-11-17T05:00:00Z",
		URL: "https://ci.example.com/acme/widgets/4021", Description: "The preview build failed",
	}
	if !ok || got != want {
		t.Fatalf("GithubStatusObservation(REST) = %+v, %v; want %+v", got, ok, want)
	}
	graphQL := map[string]any{
		"context":     "ci/preview",
		"state":       "FAILURE",
		"created_at":  "2026-11-17T05:00:00Z",
		"target_url":  "https://ci.example.com/acme/widgets/4021",
		"description": "The preview build failed",
	}
	want.ID = "" // The mapped GraphQL shape carries no REST status id.
	if got, ok := GithubStatusObservation(graphQL, "acme", "widgets", "7", sha); !ok || got != want {
		t.Fatalf("GithubStatusObservation(GraphQL's state) = %+v, %v; want %+v", got, ok, want)
	}
	bare := map[string]any{"context": "ci/preview", "state": "success", "created_at": "2026-11-17T05:00:00Z", "target_url": nil, "description": nil}
	if got, ok := GithubStatusObservation(bare, "acme", "widgets", "7", sha); !ok || got.URL != "" || got.Description != "" || got.State != "success" {
		t.Fatalf("GithubStatusObservation(no link, no description) = %+v, %v; want a success with both empty", got, ok)
	}
}

// Every state maps to an observation, including pending and GraphQL's EXPECTED.
// Only a missing context or head prevents mapping. The settled envelope's
// TerminalStatusState rule remains independent of observation mapping.
func TestGithubStatusObservationMapsEveryState(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	status := func(context, state string) map[string]any {
		return map[string]any{"context": context, "state": state, "created_at": "2026-11-17T05:00:00Z"}
	}
	for _, state := range []string{"success", "failure", "error", "SUCCESS", "FAILURE", "ERROR", "pending", "PENDING", "EXPECTED", "expected", "", "cancelled"} {
		if got, ok := GithubStatusObservation(status("ci/build", state), "acme", "widgets", "7", sha); !ok || got.State != strings.ToLower(state) {
			t.Errorf("a status in %s = %+v, %v; want it mapped in %s", state, got, ok, strings.ToLower(state))
		}
	}
	if got, ok := GithubStatusObservation(status("", "success"), "acme", "widgets", "7", sha); ok {
		t.Errorf("a status with no context mapped to %+v; want none", got)
	}
	if got, ok := GithubStatusObservation(status("ci/build", "success"), "acme", "widgets", "7", ""); ok {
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

// A `status` delivery names no creator, and GitHub names its sender as the user who triggered the
// event, or the placeholder account ghost where it can resolve no user
// (docs.github.com/en/webhooks/webhook-events-and-payloads, "The sender property"). A resolved
// sender is taken as the status's creator; the ghost and a missing sender leave the creator empty,
// as a statuses listing leaves a null creator. Each observation says a webhook gave it.
func TestGithubStatusEventObservationTakesNoPlaceholderSenderAsItsCreator(t *testing.T) {
	t.Parallel()
	const sha = "6113728f27ae82c7b1a177c8d03f9e96e0adf246"
	delivery := func(sender map[string]any) map[string]any {
		body := map[string]any{
			"id": float64(6805126730), "sha": sha, "name": "acme/widgets", "context": "default", "state": "success",
			"target_url": nil, "description": nil, "created_at": "2019-05-15T15:20:55+00:00", "updated_at": "2019-05-15T15:20:55+00:00",
			"repository": map[string]any{"name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}},
		}
		if sender != nil {
			body["sender"] = sender
		}
		return body
	}
	unattributed := StatusObservation{Owner: "acme", Repo: "widgets", SHA: sha, ID: "6805126730", Context: "default", State: "success", CreatedAt: "2019-05-15T15:20:55+00:00", Webhook: true}
	attributed := unattributed
	attributed.CreatorLogin, attributed.CreatorID = "preview-bot[bot]", "41"
	for _, row := range []struct {
		name   string
		sender map[string]any
		want   StatusObservation
	}{
		{"a resolved sender", map[string]any{"login": "preview-bot[bot]", "id": float64(41), "type": "Bot"}, attributed},
		{"the ghost placeholder", map[string]any{"login": "ghost", "id": float64(10137), "type": "User"}, unattributed},
		{"no sender", nil, unattributed},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, ok := GithubStatusEventObservation(delivery(row.sender)); !ok || got != row.want {
				t.Fatalf("observation = %+v, %v; want %+v", got, ok, row.want)
			}
		})
	}
}

// A `status` delivery lists the branches that contain its commit, each with its head, at most ten
// (the status event's `branches`, octokit/webhooks payload-schemas/api.github.com/status). A list
// of one to nine branches in which the commit is no branch's head says that no pull request from a
// branch of the repository is at the commit. A list of ten may leave a branch out; an empty list,
// as for a fork's head, which no branch of the repository contains, and a delivery with no list say
// nothing.
func TestAStatusDeliverySaysWhetherABranchIsAtItsCommit(t *testing.T) {
	t.Parallel()
	const sha = "6113728f27ae82c7b1a177c8d03f9e96e0adf246"
	branch := func(name, head string) map[string]any {
		return map[string]any{"name": name, "commit": map[string]any{"sha": head, "url": "https://api.github.com/repos/acme/widgets/commits/" + head}, "protected": false}
	}
	others := func(n int) []any {
		var list []any
		for i := range n {
			list = append(list, branch(fmt.Sprintf("topic-%d", i), fmt.Sprintf("%040d", i+1)))
		}
		return list
	}
	for _, row := range []struct {
		name     string
		branches any
		want     bool
	}{
		{"the commit is a listed branch's head", append(others(2), branch("feature", sha)), false},
		{"the commit is a listed branch's head, in capitals", []any{branch("feature", strings.ToUpper(sha))}, false},
		{"the one listed branch moved past the commit", others(1), true},
		{"every listed branch moved past the commit", others(3), true},
		{"an empty list, as for a fork's head", []any{}, false},
		{"nine branches, none at the commit", others(9), true},
		{"ten branches, which may leave one out", others(10), false},
		{"no list", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{
				"id": float64(6805126730), "sha": sha, "name": "acme/widgets", "context": "default", "state": "success",
				"created_at": "2019-05-15T15:20:55+00:00", "updated_at": "2019-05-15T15:20:55+00:00",
				"repository": map[string]any{"name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}},
			}
			if row.branches != nil {
				body["branches"] = row.branches
			}
			got, ok := GithubStatusEventObservation(body)
			if !ok || got.NoBranchHead != row.want {
				t.Fatalf("NoBranchHead = %t (mapped %t), want %t", got.NoBranchHead, ok, row.want)
			}
		})
	}
}

// What a status observation copies goes to the CI record, which goes to NATS whole, so each text is
// capped as a check run's is. The record is keyed by context, so a context past the cap keeps a
// digest of the whole context after its ellipsis: two contexts that share the kept text stay two
// entries, and one context keys the same entry every time.
func TestAStatusIsCappedAtTheEnvelopeTextCap(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	observe := func(t *testing.T, fields map[string]any) StatusObservation {
		t.Helper()
		object := map[string]any{"context": "ci/build", "state": "success", "created_at": "2026-11-17T05:00:00Z"}
		for key, value := range fields {
			object[key] = value
		}
		got, ok := GithubStatusObservation(object, "acme", "widgets", "7", sha)
		if !ok {
			t.Fatalf("GithubStatusObservation(%.60v) mapped to nothing", object)
		}
		return got
	}
	shared := strings.Repeat("c", 3000)
	first := observe(t, map[string]any{"context": shared + "/lint"}).Context
	second := observe(t, map[string]any{"context": shared + "/test"}).Context
	if first == second {
		t.Fatalf("two contexts sharing their first %d runes capped to one: %.60q", maxEnvelopeTextRunes, first)
	}
	if again := observe(t, map[string]any{"context": shared + "/lint"}).Context; again != first {
		t.Fatalf("one context capped two ways: %.60q and %.60q", first, again)
	}
	if first != checkName(shared+"/lint") {
		t.Fatalf("a capped context is %.60q, want it keyed as a check name is (checkName)", first)
	}
	if !strings.HasPrefix(first, strings.Repeat("c", 2048)+"… ") || len([]rune(first)) != 2048+2+16 {
		t.Fatalf("capped context %.60q (%d runes) does not keep the first 2,048 runes, an ellipsis and a digest", first, len([]rune(first)))
	}
	long := strings.Repeat("u", 600_000)
	got := observe(t, map[string]any{"target_url": long, "description": long, "created_at": long})
	for field, value := range map[string]string{"URL": got.URL, "Description": got.Description, "CreatedAt": got.CreatedAt} {
		if value != strings.Repeat("u", 2048)+"…" {
			t.Fatalf("%s has %d runes, want the first 2,048 and an ellipsis", field, len([]rune(value)))
		}
	}
}

func TestACheckRunKeepsItsSuiteIDAndWorkflowRunEvent(t *testing.T) {
	t.Parallel()
	captured := func(t *testing.T, filename string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("testdata", "ci", filename))
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	for _, filename := range []string{"check_run-requested_action.json", "check_run-completed.json"} {
		t.Run(filename, func(t *testing.T) {
			body := captured(t, filename)
			run := mapValue(body["check_run"])
			observations := GithubCIObservations("check_run", body, "")
			if len(observations) != 1 {
				t.Fatalf("observations = %+v, want one check run", observations)
			}
			got := observations[0]
			if got.CheckSuiteID != "4001" || got.SuiteID != "" || got.CheckRunID != 3001 || got.AppID != GithubActionsAppID {
				t.Errorf("run identity = %+v, want check suite 4001 apart from an empty SuiteID", got)
			}
			if got.AppSlug != nestedString(run, "app", "slug") ||
				got.StartedAt != stringValue(run["started_at"]) ||
				got.CompletedAt != stringValue(run["completed_at"]) ||
				got.OutputTitle != nestedString(run, "output", "title") ||
				got.OutputSummary != nestedString(run, "output", "summary") {
				t.Errorf("run fields = %+v, want its captured App slug, times and whole output", got)
			}
			wantObserved := stringValue(run["completed_at"])
			if wantObserved == "" {
				wantObserved = stringValue(run["started_at"])
			}
			if got.ObservedAt != wantObserved {
				t.Errorf("ObservedAt = %q, want %q", got.ObservedAt, wantObserved)
			}
			if filename == "check_run-requested_action.json" && (got.AppSlug != "electron-cation" || got.OutputTitle != "Pending" || got.OutputSummary == "") {
				t.Fatalf("the captured requested action lost its nonempty slug or output: %+v", got)
			}
			listed, ok := GithubCIObservation("check_run", run, got.Owner, got.Repo, got.Number)
			if !ok || listed != got {
				t.Errorf("REST object = %+v, %v; want the webhook observation %+v", listed, ok, got)
			}
			// Derive output above both the envelope and evidence caps from the captured
			// run: change only output.title and output.summary.
			output := mapValue(run["output"])
			output["title"] = strings.Repeat("界", 3000)
			output["summary"] = strings.Repeat("語", 4000)
			whole, ok := GithubCIObservation("check_run", run, got.Owner, got.Repo, got.Number)
			if !ok || whole.OutputTitle != output["title"] || whole.OutputSummary != output["summary"] {
				t.Error("check run output was cut before the evidence fold")
			}
		})
	}
	for _, filename := range []string{"workflow_run-requested.json", "workflow_run-completed.json"} {
		t.Run(filename, func(t *testing.T) {
			body := captured(t, filename)
			owner, repo, sha, suiteID, event, numbers, ok := GithubWorkflowRunSuiteEvent(body)
			wantNumbers := ""
			if filename == "workflow_run-completed.json" {
				wantNumbers = "2"
			}
			if !ok || owner != "ci-fixture" || repo != "octo-repo" ||
				sha != "3484a3fb816e0859fd6e1cea078d76385ff50625" ||
				suiteID != "4001" || event != "repository_dispatch" ||
				strings.Join(numbers, ",") != wantNumbers {
				t.Fatalf("workflow suite = %q/%q@%q suite %q event %q PRs %v, %v", owner, repo, sha, suiteID, event, numbers, ok)
			}
		})
	}
	for _, missing := range []string{"check_suite_id", "event", "head_sha"} {
		t.Run("workflow without "+missing, func(t *testing.T) {
			body := captured(t, "workflow_run-completed.json")
			delete(mapValue(body["workflow_run"]), missing)
			if _, _, _, _, _, _, ok := GithubWorkflowRunSuiteEvent(body); ok {
				t.Fatalf("a workflow with no %s mapped to a suite event", missing)
			}
		})
	}
}

func TestEachCommitStatusObservationKeepsItsStateCreatedAtAndCreator(t *testing.T) {
	t.Parallel()
	const (
		successCapture = "175d7a859059de58dca3d18822fd5e9d42adcdbf"
		pendingCapture = "72bdb00e47895aee76f61839a701b33db54be9a6"
	)
	// Source files: testdata/github/<successCapture>/statuses.json and
	// testdata/github/<pendingCapture>/statuses.json, unchanged REST captures.
	// No public head holds these three states of one context. Each case changes
	// context, state, created_at, id, creator.login and creator.id only; target_url
	// (including the pending capture's null) and description stay captured.
	for _, row := range []struct {
		state, capture, createdAt, id, login, creatorID string
	}{
		{"pending", pendingCapture, "2026-12-07T12:00:00Z", "6001", "pending-author", "7001"},
		{"success", successCapture, "2026-12-07T12:01:00Z", "6002", "success-author", "7002"},
		{"failure", successCapture, "2026-12-07T12:02:00Z", "6003", "failure-author", "7003"},
	} {
		t.Run(row.state, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "github", row.capture, "statuses.json"))
			if err != nil {
				t.Fatal(err)
			}
			var pages [][]map[string]any
			if err := json.Unmarshal(raw, &pages); err != nil {
				t.Fatal(err)
			}
			if len(pages) == 0 || len(pages[0]) == 0 {
				t.Fatal("the capture holds no status")
			}
			status := pages[0][0]
			status["context"] = "ci/one-context"
			status["state"] = strings.ToUpper(row.state)
			status["created_at"] = row.createdAt
			status["id"] = json.Number(row.id)
			creator := mapValue(status["creator"])
			creator["login"] = row.login
			creator["id"] = json.Number(row.creatorID)
			want := StatusObservation{
				Owner: "acme", Repo: "widgets", Number: "7", SHA: successCapture,
				Context: "ci/one-context", State: row.state, CreatedAt: row.createdAt,
				URL: stringValue(status["target_url"]), Description: stringValue(status["description"]),
				ID: row.id, CreatorLogin: row.login, CreatorID: row.creatorID,
			}
			got, ok := GithubStatusObservation(status, want.Owner, want.Repo, want.Number, want.SHA)
			if !ok || got != want {
				t.Fatalf("status = %+v, %v; want %+v", got, ok, want)
			}
		})
	}
}
