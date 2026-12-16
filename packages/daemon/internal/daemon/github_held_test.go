package daemon

import (
	"cmp"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldGitHub is the GitHub a booted daemon of this package's tests reads each delivered GitHub fact
// back from (githubReadBack): what the GitHub envelopes its test publishes say GitHub holds, as
// GitHub holds a merge, a review, a commit's checks or a workflow run before it sends their
// webhooks. It keeps each merged pull request, submitted review, settled commit and completed run
// attempt as the payload of its newest envelope names it. A test whose subject is not the
// read-back so sees each GitHub fact it publishes apply as its envelope says. An envelope a test
// publishes through no holding publisher (liveProof's putEnvelope, loadRig's publish) is held by
// nobody, and its daemon reads the test's own fake GitHub alone.
type heldGitHub struct {
	mu   sync.Mutex
	held map[string]map[string]json.RawMessage
}

// heldGitHubs is each test project's heldGitHub (heldGitHubOf).
var heldGitHubs sync.Map

// newHeldGitHub is a heldGitHub that holds nothing yet, for a test whose fake GitHub answers from
// it (answer) and whose project another test may share, so it is held in no registry.
func newHeldGitHub() *heldGitHub {
	return &heldGitHub{held: map[string]map[string]json.RawMessage{}}
}

// heldGitHubOf is project's heldGitHub, made the first time a test asks for it and forgotten when
// that test ends: a test's project is its own (testConfig), and a daemon booted again reads what
// GitHub held for the boot before it.
func heldGitHubOf(t testing.TB, project string) *heldGitHub {
	t.Helper()
	held, loaded := heldGitHubs.LoadOrStore(project, newHeldGitHub())
	if !loaded {
		t.Cleanup(func() { heldGitHubs.Delete(project) })
	}
	return held.(*heldGitHub)
}

// holdFact has h hold fact, a GitHub merge, review or checks settlement a test applies as intake
// delivers it, as GitHub holds the fact its webhook named: a merge as merged at its head, a review
// by its id, and a settlement's runs, concluded runs and statuses with their conclusions. Any other
// fact holds nothing.
func (h *heldGitHub) holdFact(fact intake.Fact) {
	var payload map[string]any
	switch f := fact.(type) {
	case intake.PullRequestMerged:
		payload = map[string]any{"kind": "pr", "repo": f.Repo, "number": strconv.Itoa(f.Number), "merged": "true",
			"merge_commit_sha": f.MergeSHA, "head_sha": f.HeadSHA, "base_ref": f.Base}
		if !f.MergedAt.IsZero() {
			payload["merged_at"] = f.MergedAt.UTC().Format(time.RFC3339)
		}
	case intake.PullRequestReview:
		payload = map[string]any{"kind": "review", "repo": f.Repo, "number": strconv.Itoa(f.Number), "review_id": strconv.FormatInt(f.ID, 10),
			"state": f.State, "commit_id": f.CommitID, "author": f.Author, "body": f.Body, "submitted_at": f.SubmittedAt.UTC().Format(time.RFC3339)}
	case intake.PullRequestChecks:
		runs, concluded, statuses := []map[string]any{}, []map[string]any{}, []map[string]any{}
		skipped := []string{}
		for _, run := range f.CheckRuns {
			runs = append(runs, map[string]any{"name": run.Name, "id": run.ID, "conclusion": run.GitHubConclusion})
			if run.Conclusion == record.RunSkipped {
				skipped = append(skipped, run.Name)
			}
		}
		groups := map[record.RunConclusion]string{record.RunFailed: "failed", record.RunCancelled: "cancelled", record.RunSkipped: "skipped"}
		for _, run := range f.Concluded {
			concluded = append(concluded, map[string]any{"name": run.Name, "id": run.ID, "conclusion": run.GitHubConclusion,
				"group": cmp.Or(groups[run.Conclusion], "passed")})
		}
		for _, status := range f.Statuses {
			statuses = append(statuses, map[string]any{"context": status.Context, "state": string(status.State)})
		}
		payload = map[string]any{"kind": "checks", "repo": f.Repo, "number": strconv.Itoa(f.Number), "sha": f.HeadSHA,
			"check_runs": runs, "concluded_runs": concluded, "statuses": statuses, "failed": map[string]any{"checks": f.Failing},
			"cancelled": map[string]any{"checks": f.Cancelled}, "skipped": map[string]any{"checks": skipped}}
	default:
		return
	}
	if encoded, err := json.Marshal(payload); err == nil {
		h.hold(string(encoded))
	}
}

// hold has h hold what payload, a GitHub envelope's payload as Envoy relays it, says GitHub holds:
// a pull request closed merged, a review that names its id, a checks settlement of its commit, or
// a workflow run attempt (attempt 1 where the payload names none). A payload of any other kind,
// or one that does not read, holds nothing.
func (h *heldGitHub) hold(payload string) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(payload), &fields) != nil || fields == nil {
		return
	}
	repo, number := heldText(fields, "repo"), heldText(fields, "number")
	var key string
	switch heldText(fields, "kind") {
	case "pr":
		if heldText(fields, "merged") == "true" {
			key = heldKey("pull", repo, number)
		}
	case "review":
		if id := heldText(fields, "review_id"); id != "" {
			key = heldKey("review", repo, number, id)
		}
	case "checks":
		key = heldKey("checks", repo, heldText(fields, "sha"))
	case "workflow":
		attempt := heldText(fields, "run_attempt")
		if attempt == "" || attempt == "0" {
			attempt = "1"
		}
		key = heldKey("run", repo, heldText(fields, "run_id"), attempt)
	}
	if key == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held[key] = fields
}

// lookup is the payload h holds under key, false for none.
func (h *heldGitHub) lookup(key string) (map[string]json.RawMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fields, held := h.held[key]
	return fields, held
}

// front is the URL of a server in front of githubAPI, a test's fake GitHub, that answers each read
// of a thing h holds itself (answer) and passes every other request on to githubAPI as it came. A
// githubAPI that is no plain http URL is returned as it is.
func (h *heldGitHub) front(t *testing.T, githubAPI string) string {
	t.Helper()
	target, err := url.Parse(githubAPI)
	if err != nil || target.Scheme != "http" {
		return githubAPI
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.answer(w, r) {
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// answer answers r where it reads a thing h holds, with GitHub's answer of it on the route the
// daemon reads it by (githubReader): GET /repos/{repo}/pulls/{number}, …/pulls/{number}/reviews/{id},
// …/commits/{sha}/check-runs, …/check-suites and …/statuses, and
// …/actions/runs/{id}/attempts/{attempt} (…/actions/runs/{id} for attempt 1). It says whether it
// answered. A held answer carries no ETag, so no conditional read is answered from what the client
// kept of the fake's answer before.
func (h *heldGitHub) answer(w http.ResponseWriter, r *http.Request) bool {
	rest, ofRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.Split(rest, "/")
	if r.Method != http.MethodGet || !ofRepository || len(parts) < 4 {
		return false
	}
	repo, route := parts[0]+"/"+parts[1], parts[2:]
	var answer any
	switch {
	case len(route) == 2 && route[0] == "pulls":
		fields, held := h.lookup(heldKey("pull", repo, route[1]))
		if !held {
			return false
		}
		answer = heldPull(repo, route[1], fields)
	case len(route) == 4 && route[0] == "pulls" && route[2] == "reviews":
		fields, held := h.lookup(heldKey("review", repo, route[1], route[3]))
		if !held {
			return false
		}
		answer = heldReview(repo, route[1], route[3], fields)
	case len(route) == 3 && route[0] == "commits":
		fields, held := h.lookup(heldKey("checks", repo, route[1]))
		if !held {
			return false
		}
		switch route[2] {
		case "check-runs":
			answer = heldCheckRuns(fields)
		case "check-suites":
			answer = map[string]any{"total_count": 0, "check_suites": []any{}}
		case "statuses":
			answer = heldStatuses(fields)
		default:
			return false
		}
	case len(route) == 3 && route[0] == "actions" && route[1] == "runs",
		len(route) == 5 && route[0] == "actions" && route[1] == "runs" && route[3] == "attempts":
		attempt := "1"
		if len(route) == 5 {
			attempt = route[4]
		}
		fields, held := h.lookup(heldKey("run", repo, route[2], attempt))
		if !held {
			return false
		}
		answer = heldRun(repo, route[2], attempt, fields)
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
	return true
}

// heldKey is the key a heldGitHub holds one thing under: its kind and its parts, the repository
// without case, as GitHub compares a repository's name.
func heldKey(kind, repo string, parts ...string) string {
	return kind + " " + strings.ToLower(repo) + " " + strings.Join(parts, " ")
}

// heldText is a payload's field name as text: a JSON string unquoted, any other value as it is
// written, "" for none or null.
func heldText(fields map[string]json.RawMessage, name string) string {
	raw := fields[name]
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	if string(raw) == "null" {
		return ""
	}
	return string(raw)
}

// heldTime is a payload's field name as GitHub's RFC 3339 text, nil where it holds none that parses,
// which GitHub's null stands for.
func heldTime(fields map[string]json.RawMessage, name string) any {
	text := heldText(fields, name)
	if _, err := time.Parse(time.RFC3339, text); err != nil {
		return nil
	}
	return text
}

// heldPull is GitHub's answer of pull request number of repo, which fields, its merge's payload,
// says GitHub closed merged: its merge commit, head, base and merged_at as the payload names them,
// none where it names none.
func heldPull(repo, number string, fields map[string]json.RawMessage) map[string]any {
	n, _ := strconv.Atoi(number)
	return map[string]any{
		"number": n, "state": "closed", "merged": true, "title": heldText(fields, "title"), "body": "",
		"html_url":         "https://github.com/" + repo + "/pull/" + number,
		"merge_commit_sha": heldText(fields, "merge_commit_sha"), "merged_at": heldTime(fields, "merged_at"),
		"updated_at": heldTime(fields, "updated_at"),
		"head": map[string]any{"ref": heldText(fields, "head_ref"), "sha": heldText(fields, "head_sha"),
			"repo": map[string]any{"full_name": cmp.Or(heldText(fields, "head_repo"), repo)}},
		"base":      map[string]any{"ref": heldText(fields, "base_ref"), "repo": map[string]any{"full_name": repo}},
		"mergeable": nil, "mergeable_state": "unknown", "requested_reviewers": []any{}, "requested_teams": []any{},
	}
}

// heldReview is GitHub's answer of review id of pull request number of repo as fields, its
// envelope's payload, names it, in GitHub's spelling of its state.
func heldReview(repo, number, id string, fields map[string]json.RawMessage) map[string]any {
	reviewID, _ := strconv.ParseInt(id, 10, 64)
	return map[string]any{
		"id": reviewID, "state": strings.ToUpper(heldText(fields, "state")), "commit_id": heldText(fields, "commit_id"),
		"user": map[string]any{"login": heldText(fields, "author")}, "body": heldText(fields, "body"),
		"submitted_at":     heldTime(fields, "submitted_at"),
		"pull_request_url": "https://api.github.com/repos/" + repo + "/pulls/" + number,
	}
}

// heldCheckRuns is GitHub's list of the check runs of the commit fields, a checks settlement's
// payload, settles: each run it names completed, with GitHub's conclusion word for it where the
// payload carries one, else the word its group comes to (failed failure, cancelled cancelled,
// skipped skipped, any other success); each concluded run, an older run of its name; and a run of
// each name a group lists that no run of the payload carries, so the settlement GitHub's answer
// comes to is the one the payload names.
func heldCheckRuns(fields map[string]json.RawMessage) map[string]any {
	groups := map[string][]string{}
	for _, group := range []string{"failed", "cancelled", "skipped", "passed"} {
		var listed struct {
			Checks []string `json:"checks"`
		}
		_ = json.Unmarshal(fields[group], &listed)
		groups[group] = listed.Checks
	}
	word := func(name, given string) string {
		switch {
		case given != "":
			return given
		case slices.Contains(groups["failed"], name):
			return "failure"
		case slices.Contains(groups["cancelled"], name):
			return "cancelled"
		case slices.Contains(groups["skipped"], name):
			return "skipped"
		}
		return "success"
	}
	runs := []map[string]any{}
	named := map[string]bool{}
	var listed []map[string]json.RawMessage
	_ = json.Unmarshal(fields["check_runs"], &listed)
	for _, run := range listed {
		name := heldText(run, "name")
		id, _ := strconv.ParseInt(heldText(run, "id"), 10, 64)
		named[name] = true
		runs = append(runs, map[string]any{"id": id, "name": name, "status": "completed", "conclusion": word(name, heldText(run, "conclusion"))})
	}
	groupWords := map[string]string{"passed": "success", "failed": "failure", "cancelled": "cancelled", "skipped": "neutral"}
	var concluded []map[string]json.RawMessage
	_ = json.Unmarshal(fields["concluded_runs"], &concluded)
	for _, run := range concluded {
		id, _ := strconv.ParseInt(heldText(run, "id"), 10, 64)
		runs = append(runs, map[string]any{"id": id, "name": heldText(run, "name"), "status": "completed",
			"conclusion": cmp.Or(heldText(run, "conclusion"), groupWords[heldText(run, "group")])})
	}
	for _, group := range []string{"failed", "cancelled", "skipped", "passed"} {
		for _, name := range groups[group] {
			if named[name] {
				continue
			}
			named[name] = true
			runs = append(runs, map[string]any{"id": int64(900000 + len(runs)), "name": name, "status": "completed", "conclusion": word(name, "")})
		}
	}
	return map[string]any{"total_count": len(runs), "check_runs": runs}
}

// heldStatuses is GitHub's list of the commit statuses of the commit fields, a checks settlement's
// payload, names.
func heldStatuses(fields map[string]json.RawMessage) []map[string]any {
	statuses := []map[string]any{}
	var listed []map[string]json.RawMessage
	_ = json.Unmarshal(fields["statuses"], &listed)
	for _, status := range listed {
		statuses = append(statuses, map[string]any{"context": heldText(status, "context"), "state": heldText(status, "state"),
			"created_at": heldTime(status, "created_at")})
	}
	return statuses
}

// heldRun is GitHub's answer of attempt of workflow run id of repo as fields, its envelope's
// payload, names it: a run of repo's own branch, completed where the payload's action says so.
func heldRun(repo, id, attempt string, fields map[string]json.RawMessage) map[string]any {
	runID, _ := strconv.ParseInt(id, 10, 64)
	runAttempt, _ := strconv.Atoi(attempt)
	status := heldText(fields, "status")
	if status == "" && heldText(fields, "action") == "completed" {
		status = "completed"
	}
	return map[string]any{
		"id": runID, "run_attempt": runAttempt, "path": heldText(fields, "path"), "event": heldText(fields, "event"),
		"status": status, "conclusion": heldText(fields, "conclusion"), "head_branch": heldText(fields, "head_branch"),
		"updated_at": heldTime(fields, "updated_at"),
		"repository": map[string]any{"full_name": repo}, "head_repository": map[string]any{"full_name": repo},
	}
}
