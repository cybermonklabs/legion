//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type rulesCLIRun struct {
	code           int
	stdout, stderr string
}

func (r rulesCLIRun) said() string { return strings.TrimSpace(r.stdout + "\n" + r.stderr) }

func (s *rulesServer) dispatch(t *testing.T, args ...string) rulesCLIRun {
	t.Helper()
	return s.dispatchAt(t, s.process, args...)
}

func (s *rulesServer) dispatchAt(t *testing.T, process *dispatchProcess, args ...string) rulesCLIRun {
	t.Helper()
	run, err := s.runDispatch(testwait.Context(t), t.TempDir(), process, args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("dispatch %s: exit %d:\n%s", strings.Join(args, " "), run.code, run.said())
	return run
}

func (s *rulesServer) runDispatch(ctx context.Context, home string, process *dispatchProcess, args ...string) (rulesCLIRun, error) {
	cmd := exec.CommandContext(ctx, s.bun, append([]string{s.cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + rulesSession,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return rulesCLIRun{}, fmt.Errorf("dispatch %s did not run: %w", strings.Join(args, " "), err)
	}
	return rulesCLIRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}, nil
}

func (s *rulesServer) sync(t *testing.T, project, commit string) {
	t.Helper()
	s.syncRepo(t, project, rulesRepo, "main", commit)
}

func (s *rulesServer) syncRepo(t *testing.T, project, repo, branch, commit string) {
	t.Helper()
	run := s.dispatch(t, "architecture-sync", "--project", project)
	if want := fmt.Sprintf("Synced %s architecture from %s@%s: commit %s", project, repo, branch, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
		t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
	}
}

func (s *rulesServer) importFrom(t *testing.T, project string) {
	t.Helper()
	s.importRepo(t, project, rulesRepo, "main")
}

func (s *rulesServer) importRepo(t *testing.T, project, repo, branch string) {
	t.Helper()
	s.process.call(t, http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/"+repo, `{"branch":"`+branch+`"}`, http.StatusOK)
}

type rulesResult struct {
	ID              string `json:"id"`
	IssueKey        string `json:"issue_key"`
	Verdict         string `json:"verdict"`
	NegativeControl string `json:"negative_control"`
	Actor           struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

type rulesCheck struct {
	BlockID    string         `json:"block_id"`
	Repo       *string        `json:"repo"`
	CI         *model.CheckCI `json:"ci"`
	Results    []rulesResult  `json:"results"`
	PassStands struct {
		Subjects []model.PassStandsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

type rulesCheckState struct {
	Answer, Reason, CICase string
	Roles                  []string
}

func (s rulesCheckState) equal(other rulesCheckState) bool {
	sorted := func(roles []string) []string { return slices.Sorted(slices.Values(roles)) }
	return s.Answer == other.Answer && s.Reason == other.Reason && s.CICase == other.CICase &&
		slices.Equal(sorted(s.Roles), sorted(other.Roles))
}

func rulesSubjectState(check rulesCheck, head string) (rulesCheckState, bool) {
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.Commit != head {
			continue
		}
		state := rulesCheckState{Answer: subject.Answer, Reason: subject.Reason, Roles: subject.Roles}
		if subject.CI != nil {
			state.CICase = subject.CI.Case
		}
		return state, true
	}
	return rulesCheckState{}, false
}

func (s *rulesServer) storedState(t *testing.T, issue, repo, head, check string) (rulesCheckState, bool) {
	t.Helper()
	var state rulesCheckState
	err := s.database.Pool.QueryRow(t.Context(), `select state, reason, ci_case, roles from check_states
		where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&state.Answer, &state.Reason, &state.CICase, &state.Roles)
	if errors.Is(err, pgx.ErrNoRows) {
		return rulesCheckState{}, false
	}
	if err != nil {
		t.Fatalf("read the stored state of %s of %s at %s: %v", check, issue, head, err)
	}
	return state, true
}

type rulesStateWant struct {
	Issue, Repo, Head, Check string
	Want                     rulesCheckState
}

func (s *rulesServer) requireStoredStates(t *testing.T, wants ...rulesStateWant) {
	t.Helper()
	unmet := testwait.Until(t, "the check states settler to store each state the test wants", func() ([]string, bool) {
		var unmet []string
		for _, want := range wants {
			stored, found := s.storedState(t, want.Issue, want.Repo, want.Head, want.Check)
			if !found || !stored.equal(want.Want) {
				unmet = append(unmet, fmt.Sprintf("%s of %s at %s: stored %+v (found %t), want %+v", want.Check, want.Issue, want.Head, stored, found, want.Want))
			}
		}
		return unmet, len(unmet) == 0
	})
	for _, line := range unmet {
		t.Errorf("the stored state of %s", line)
	}
}

func rulesReadWant(t *testing.T, issue, repo, head string, read rulesCheck) rulesStateWant {
	t.Helper()
	state, found := rulesSubjectState(read, head)
	if !found {
		t.Errorf("check %s of %s names no pass_stands subject at %s: %+v", read.BlockID, issue, head, read.PassStands.Subjects)
	}
	return rulesStateWant{Issue: issue, Repo: repo, Head: head, Check: read.BlockID, Want: state}
}

func (s *rulesServer) requireStoredAsRead(t *testing.T, issue, repo, head, check string) {
	t.Helper()
	s.requireStoredStates(t, rulesReadWant(t, issue, repo, head, s.results(t, issue, check, "")))
}

func rulesChecks(t *testing.T, body, list, id string) rulesCheck {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the results answer: %v:\n%s", err, body)
	}
	var checks []rulesCheck
	if err := json.Unmarshal(answer[list], &checks); err != nil {
		t.Fatalf("decode the %s of the results answer: %v:\n%s", list, err, body)
	}
	for _, check := range checks {
		if check.BlockID == id {
			return check
		}
	}
	t.Fatalf("the results answer holds no check %s:\n%s", id, body)
	return rulesCheck{}
}

func (s *rulesServer) results(t *testing.T, issue, id, at string) rulesCheck {
	t.Helper()
	args := []string{"results", "--issue", issue, "--json"}
	if at != "" {
		args = append(args, "--at", at)
	}
	run := s.dispatch(t, args...)
	if run.code != 0 {
		t.Fatalf("dispatch %s exited %d:\n%s", strings.Join(args, " "), run.code, run.said())
	}
	return rulesChecks(t, run.stdout, "checks", id)
}

func (s *rulesServer) storedResults(t *testing.T, issue, id string) rulesCheck {
	t.Helper()
	return rulesChecks(t, string(s.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.StatusOK)), "checks", id)
}

func (s *rulesServer) project(t *testing.T, key, repo string) {
	t.Helper()
	s.process.createProject(t, key, "Results rules "+key)
	if repo != "" {
		s.process.call(t, http.MethodPut, "/api/v1/projects/"+key+"/default-repository", encodedBody(t, map[string]string{"repo": repo}), http.StatusOK)
	}
}

func (s *rulesServer) issue(t *testing.T, project, title, repo, verification string) string {
	t.Helper()
	return s.issueUnder(t, project, title, repo, "", verification)
}

func (s *rulesServer) issueUnder(t *testing.T, project, title, repo, parent, verification string) string {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": "A spec of " + title + ".\n", "force": true}
	if repo != "" {
		fields["repo"] = repo
	}
	if parent != "" {
		fields["parent"] = parent
	}
	var created struct {
		Key string `json:"key"`
	}
	answer := s.process.call(t, http.MethodPost, "/api/v1/issues", encodedBody(t, fields), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" {
		t.Fatalf("create issue %q: %v: %s", title, err, answer)
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": verification}), http.StatusCreated)
	return created.Key
}

func rulesCheckBlock(id, attributes, words string) string {
	return fmt.Sprintf(":::check{#%s %snegative_control=%q}\n%s\n:::\n\n", id, attributes, rulesNegativeControl, words)
}

func (s *rulesServer) openPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	s.openPullRequestAt(t, issue, repo, number, head, time.Now())
}

func (s *rulesServer) openPullRequestAt(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time) {
	t.Helper()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{"action": "opened", "merged": "false", "state": "open"})
	s.waitForHead(t, issue, repo, number, head, "open", updatedAt)
}

func (s *rulesServer) mergedPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	updatedAt := time.Now()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{
		"action": "closed", "merged": "true", "state": "closed", "merge_commit_sha": rulesObjectID("merge of " + head),
	})
	s.waitForHead(t, issue, repo, number, head, "merged", updatedAt)
}

func (s *rulesServer) publishPullRequest(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time, fields map[string]string) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's delivery intake to hold its durable", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	owner, name, _ := strings.Cut(repo, "/")
	payload := map[string]string{
		"kind": "pr", "repo": repo,
		"number": strconv.Itoa(number), "title": issue + " the results rules e2e run", "body": "",
		"head_ref": "legion/" + strings.ToLower(issue), "head_repo": repo, "head_sha": head, "base_ref": "main",
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "updated_at": updatedAt.UTC().Format(time.RFC3339),
	}
	maps.Copy(payload, fields)
	publishGitHubEvent(t, s.publisher, contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(number)), payload)
}

func (s *rulesServer) waitForHead(t *testing.T, issue, repo string, number int, head, state string, eventAt time.Time) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the %s head row of %s#%d at %s, attributed to %s", state, repo, number, head, issue), func() bool {
		var held bool
		err := s.database.Pool.QueryRow(t.Context(),
			`select exists (select 1 from pull_request_heads where repo = $1 and number = $2 and issue_key = $3 and state = $4
				and head_sha = $5 and event_at = $6)`,
			repo, number, issue, state, head, eventAt.UTC().Truncate(time.Second)).Scan(&held)
		return err == nil && held
	})
}

func requireCI(t *testing.T, check rulesCheck, state, ciCase, commit, result string) {
	t.Helper()
	if check.CI == nil {
		t.Fatalf("check %s carries no ci member, want %s (%s) at %s", check.BlockID, state, ciCase, commit)
	}
	t.Logf("check %s: ci %s (%s) at %s, result %q: %s", check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, check.CI.Detail)
	if check.CI.State != state || check.CI.Case != ciCase || check.CI.Commit != commit || check.CI.Result != result {
		t.Errorf("check %s reads ci %s (%s) at %s with result %q, want %s (%s) at %s with result %q",
			check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, state, ciCase, commit, result)
	}
}

func requireDetail(t *testing.T, check rulesCheck, parts ...string) {
	t.Helper()
	if check.CI == nil {
		return
	}
	for _, part := range parts {
		if !strings.Contains(check.CI.Detail, part) {
			t.Errorf("check %s's detail %q does not name %q", check.BlockID, check.CI.Detail, part)
		}
	}
}

func requireDerived(t *testing.T, check rulesCheck, id, verdict, app string) {
	t.Helper()
	for _, result := range check.Results {
		if result.ID != id {
			continue
		}
		if result.Verdict != verdict || result.Actor.ID != app {
			t.Errorf("check %s's result %s is a %s by %s %s, want a %s by %s", check.BlockID, id, result.Verdict,
				result.Actor.Kind, result.Actor.ID, verdict, app)
		}
		return
	}
	t.Errorf("check %s holds %+v, want among them the result %s", check.BlockID, check.Results, id)
}

func ambiguousResultOf(run map[string]any) string {
	return "ci-run:" + fmt.Sprint(run["id"])
}

func ambiguousID(run map[string]any) string {
	return fmt.Sprint(run["id"])
}

func ambiguousURLs(runs ...map[string]any) []string {
	urls := make([]string, len(runs))
	for index, run := range runs {
		urls[index] = fmt.Sprint(run["html_url"])
	}
	return urls
}

func ambiguousRequireOffer(t *testing.T, check rulesCheck, offered bool) {
	t.Helper()
	if check.CI == nil {
		return
	}
	if holds := strings.Contains(check.CI.Detail, "ci-checks.yaml"); holds != offered {
		t.Errorf("check %s's detail %q offers a workflows entry of ci-checks.yaml: %t, want %t", check.BlockID, check.CI.Detail, holds, offered)
	}
}

func ambiguousRequireTwoJobs(t *testing.T, check rulesCheck, head string, attempts []int, runs ...map[string]any) {
	t.Helper()
	requireCI(t, check, "no_result", "ambiguous", head, "")
	requireDetail(t, check, ambiguousURLs(runs...)...)
	for _, attempt := range attempts {
		requireDetail(t, check, fmt.Sprintf("attempt %d", attempt))
	}
	requireDetail(t, check, "distinct names", "new head")
	ambiguousRequireOffer(t, check, false)
}

func ambiguousRequireNone(t *testing.T, check rulesCheck) {
	t.Helper()
	if len(check.Results) != 0 {
		t.Errorf("check %s holds %+v, want no result", check.BlockID, check.Results)
	}
}

func ambiguousRequireGap(t *testing.T, check rulesCheck, head string, suite int64, words string) {
	t.Helper()
	requireCI(t, check, "unread", "read_failed", head, "")
	requireDetail(t, check, strconv.FormatInt(suite, 10), words)
	ambiguousRequireNone(t, check)
}

const (
	ambiguousSuiteRunning = "has not completed"
	ambiguousNoWorkflow   = "no workflow run"
	ambiguousAttemptHole  = "lacks an attempt"
	ambiguousSuiteShort   = "counts more runs"
)
