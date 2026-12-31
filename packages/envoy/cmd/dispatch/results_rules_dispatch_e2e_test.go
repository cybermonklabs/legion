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

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type rulesCLIRunEvent struct {
	code           int
	stdout, stderr string
}

func (r rulesCLIRunEvent) said() string { return strings.TrimSpace(r.stdout + "\n" + r.stderr) }

func (s *rulesServerEvent) dispatch(t *testing.T, args ...string) rulesCLIRunEvent {
	t.Helper()
	return s.dispatchAt(t, s.process, args...)
}

func (s *rulesServerEvent) dispatchAt(t *testing.T, process *dispatchProcess, args ...string) rulesCLIRunEvent {
	t.Helper()
	run, err := s.runDispatch(testwait.Context(t), t.TempDir(), process, args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("dispatch %s: exit %d:\n%s", strings.Join(args, " "), run.code, run.said())
	return run
}

func (s *rulesServerEvent) runDispatch(ctx context.Context, home string, process *dispatchProcess, args ...string) (rulesCLIRunEvent, error) {
	cmd := exec.CommandContext(ctx, s.bun, append([]string{s.cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + rulesSessionEvent,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return rulesCLIRunEvent{}, fmt.Errorf("dispatch %s did not run: %w", strings.Join(args, " "), err)
	}
	return rulesCLIRunEvent{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}, nil
}

func (s *rulesServerEvent) sync(t *testing.T, project, commit string) {
	t.Helper()
	s.syncRepo(t, project, rulesRepoEvent, "main", commit)
}

func (s *rulesServerEvent) syncRepo(t *testing.T, project, repo, branch, commit string) {
	t.Helper()
	run := s.dispatch(t, "architecture-sync", "--project", project)
	if want := fmt.Sprintf("Synced %s architecture from %s@%s: commit %s", project, repo, branch, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
		t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
	}
	s.process.awaitLinesQueuedSoFar(t)
}

func (s *rulesServerEvent) importFrom(t *testing.T, project string) {
	t.Helper()
	s.importRepo(t, project, rulesRepoEvent, "main")
}

func (s *rulesServerEvent) importRepo(t *testing.T, project, repo, branch string) {
	t.Helper()
	s.process.call(t, http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/"+repo, `{"branch":"`+branch+`"}`, http.StatusOK)
}

type rulesResultEvent struct {
	ID              string `json:"id"`
	IssueKey        string `json:"issue_key"`
	Verdict         string `json:"verdict"`
	NegativeControl string `json:"negative_control"`
	Actor           struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

type rulesCheckEvent struct {
	BlockID    string             `json:"block_id"`
	Repo       *string            `json:"repo"`
	CI         *model.CheckCI     `json:"ci"`
	Results    []rulesResultEvent `json:"results"`
	PassStands struct {
		Subjects []model.PassStandsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

type rulesCheckStateEvent struct {
	Answer, Reason, CICase string
	Roles                  []string
}

func (s rulesCheckStateEvent) equal(other rulesCheckStateEvent) bool {
	sorted := func(roles []string) []string { return slices.Sorted(slices.Values(roles)) }
	return s.Answer == other.Answer && s.Reason == other.Reason && s.CICase == other.CICase &&
		slices.Equal(sorted(s.Roles), sorted(other.Roles))
}

func rulesSubjectStateEvent(check rulesCheckEvent, head string) (rulesCheckStateEvent, bool) {
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.Commit != head {
			continue
		}
		state := rulesCheckStateEvent{Answer: subject.Answer, Reason: subject.Reason, Roles: subject.Roles}
		if subject.CI != nil {
			state.CICase = subject.CI.Case
		}
		return state, true
	}
	return rulesCheckStateEvent{}, false
}

func (s *rulesServerEvent) storedState(t *testing.T, issue, repo, head, check string) (rulesCheckStateEvent, bool) {
	t.Helper()
	var state rulesCheckStateEvent
	err := s.database.Pool.QueryRow(t.Context(), `select state, reason, ci_case, roles from check_states
		where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&state.Answer, &state.Reason, &state.CICase, &state.Roles)
	if errors.Is(err, pgx.ErrNoRows) {
		return rulesCheckStateEvent{}, false
	}
	if err != nil {
		t.Fatalf("read the stored state of %s of %s at %s: %v", check, issue, head, err)
	}
	return state, true
}

type rulesStateWantEvent struct {
	Issue, Repo, Head, Check string
	Want                     rulesCheckStateEvent
}

func (s *rulesServerEvent) makeCheckStateRetriesDue(ctx context.Context, issues []string) ([]string, error) {
	rows, err := s.database.Pool.Query(ctx, `with made_due as (
		update check_states_owed set due_at = now()
		where issue_key = any($1) and failures > 0 and due_at > now()
		returning issue_key
	), wake as (
		select pg_notify('dispatch_check_states_owed', '') where exists (select 1 from made_due)
	)
	select distinct issue_key from made_due cross join wake order by issue_key`, issues)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *rulesServerEvent) checkStateRetryWake(t *testing.T) func(...string) {
	t.Helper()
	covered := false
	ctx := testwait.Context(t)
	return func(issues ...string) {
		if len(issues) == 0 {
			return
		}
		if !covered {
			s.listener.awaitPublishedReceiptCoverage(t)
			covered = true
		}
		woken, err := s.makeCheckStateRetriesDue(ctx, issues)
		if err != nil && ctx.Err() == nil {
			t.Fatalf("make check-state retries due: %v", err)
		}
		if len(woken) != 0 {
			t.Logf("made existing check-state retries due for %v", woken)
		}
	}
}

func (s *rulesServerEvent) requireStoredStates(t *testing.T, wants ...rulesStateWantEvent) {
	t.Helper()
	wake := s.checkStateRetryWake(t)
	unmet := testwait.Until(t, "the check states settler to store each state the test wants", func() ([]string, bool) {
		var unmet []string
		var retryIssues []string
		for _, want := range wants {
			stored, found := s.storedState(t, want.Issue, want.Repo, want.Head, want.Check)
			if !found || !stored.equal(want.Want) {
				unmet = append(unmet, fmt.Sprintf("%s of %s at %s: stored %+v (found %t), want %+v", want.Check, want.Issue, want.Head, stored, found, want.Want))
				retryIssues = append(retryIssues, want.Issue)
			}
		}
		wake(retryIssues...)
		return unmet, len(unmet) == 0
	})
	for _, line := range unmet {
		t.Errorf("the stored state of %s", line)
	}
}

func rulesReadWantEvent(t *testing.T, issue, repo, head string, read rulesCheckEvent) rulesStateWantEvent {
	t.Helper()
	state, found := rulesSubjectStateEvent(read, head)
	if !found {
		t.Errorf("check %s of %s names no pass_stands subject at %s: %+v", read.BlockID, issue, head, read.PassStands.Subjects)
	}
	return rulesStateWantEvent{Issue: issue, Repo: repo, Head: head, Check: read.BlockID, Want: state}
}

func (s *rulesServerEvent) requireStoredAsRead(t *testing.T, issue, repo, head, check string) {
	t.Helper()
	s.requireStoredStates(t, rulesReadWantEvent(t, issue, repo, head, s.results(t, issue, check, "")))
}

func rulesChecksEvent(t *testing.T, body, list, id string) rulesCheckEvent {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the results answer: %v:\n%s", err, body)
	}
	var checks []rulesCheckEvent
	if err := json.Unmarshal(answer[list], &checks); err != nil {
		t.Fatalf("decode the %s of the results answer: %v:\n%s", list, err, body)
	}
	for _, check := range checks {
		if check.BlockID == id {
			return check
		}
	}
	t.Fatalf("the results answer holds no check %s:\n%s", id, body)
	return rulesCheckEvent{}
}

func (s *rulesServerEvent) results(t *testing.T, issue, id, at string) rulesCheckEvent {
	t.Helper()
	args := []string{"results", "--issue", issue, "--json"}
	if at != "" {
		args = append(args, "--at", at)
	}
	var run rulesCLIRunEvent
	s.listener.observeResults(t, func() { run = s.dispatch(t, args...) })
	if run.code != 0 {
		t.Fatalf("dispatch %s exited %d:\n%s", strings.Join(args, " "), run.code, run.said())
	}
	return rulesChecksEvent(t, run.stdout, "checks", id)
}

func (s *rulesServerEvent) storedResults(t *testing.T, issue, id string) rulesCheckEvent {
	t.Helper()
	return rulesChecksEvent(t, string(s.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.StatusOK)), "checks", id)
}

func (s *rulesServerEvent) project(t *testing.T, key, repo string) {
	t.Helper()
	s.process.createProject(t, key, "Results rules "+key)
	if repo != "" {
		s.process.call(t, http.MethodPut, "/api/v1/projects/"+key+"/default-repository", encodedBody(t, map[string]string{"repo": repo}), http.StatusOK)
	}
}

func (s *rulesServerEvent) issue(t *testing.T, project, title, repo, verification string) string {
	t.Helper()
	return s.issueUnder(t, project, title, repo, "", verification)
}

func (s *rulesServerEvent) issueUnder(t *testing.T, project, title, repo, parent, verification string) string {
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
	if repo != "" {
		if _, err := s.database.Pool.Exec(t.Context(), `insert into project_repository_ids (project, repo, repository_id)
			values ($1, $2, $3) on conflict (project, repo) do update set repository_id = excluded.repository_id`,
			project, repo, rulesRepositoryIDsEvent[repo]); err != nil {
			t.Fatalf("record GitHub repository id of %s for project %s: %v", repo, project, err)
		}
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": verification}), http.StatusCreated)
	return created.Key
}

func rulesCheckBlockEvent(id, attributes, words string) string {
	return fmt.Sprintf(":::check{#%s %snegative_control=%q}\n%s\n:::\n\n", id, attributes, rulesNegativeControlEvent, words)
}

func (s *rulesServerEvent) openPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	s.openPullRequestAt(t, issue, repo, number, head, time.Now())
}

func (s *rulesServerEvent) openPullRequestAt(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time) {
	t.Helper()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{"action": "opened", "merged": "false", "state": "open"})
	s.waitForHead(t, issue, repo, number, head, "open", updatedAt)
}

func (s *rulesServerEvent) mergedPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	updatedAt := time.Now()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{
		"action": "closed", "merged": "true", "state": "closed", "merge_commit_sha": rulesObjectIDEvent("merge of " + head),
	})
	s.waitForHead(t, issue, repo, number, head, "merged", updatedAt)
}

func (s *rulesServerEvent) publishPullRequest(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time, fields map[string]string) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's delivery intake to hold its durable", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	owner, name, _ := strings.Cut(repo, "/")
	repositoryID := rulesRepositoryIDsEvent[repo]
	payload := map[string]string{
		"kind": "pr", "repo": repo,
		"number": strconv.Itoa(number), "title": issue + " the results rules e2e run", "body": "",
		"head_ref": "legion/" + strings.ToLower(issue), "head_repo": repo, "head_sha": head, "base_ref": "main",
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "updated_at": updatedAt.UTC().Format(time.RFC3339),
		"pull_repository_id": strconv.FormatInt(repositoryID, 10),
		"pull_request_id":    strconv.FormatInt(repositoryID*1_000_000+int64(number), 10),
	}
	maps.Copy(payload, fields)
	publishGitHubEvent(t, s.publisher, contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(number)), payload)
}

func (s *rulesServerEvent) waitForHead(t *testing.T, issue, repo string, number int, head, state string, eventAt time.Time) {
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

func requireCIEvent(t *testing.T, check rulesCheckEvent, state, ciCase, commit, result string) {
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

func requireDetailEvent(t *testing.T, check rulesCheckEvent, parts ...string) {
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

func requireDerivedEvent(t *testing.T, check rulesCheckEvent, id, verdict, app string) {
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

func ambiguousResultOfEvent(run map[string]any) string {
	return "ci-run:" + fmt.Sprint(run["id"])
}

func ambiguousIDEvent(run map[string]any) string {
	return fmt.Sprint(run["id"])
}

func ambiguousURLsEvent(runs ...map[string]any) []string {
	urls := make([]string, len(runs))
	for index, run := range runs {
		urls[index] = fmt.Sprint(run["html_url"])
	}
	return urls
}

func ambiguousRequireOfferEvent(t *testing.T, check rulesCheckEvent, offered bool) {
	t.Helper()
	if check.CI == nil {
		return
	}
	if holds := strings.Contains(check.CI.Detail, "ci-checks.yaml"); holds != offered {
		t.Errorf("check %s's detail %q offers a workflows entry of ci-checks.yaml: %t, want %t", check.BlockID, check.CI.Detail, holds, offered)
	}
}

func ambiguousRequireTwoJobsEvent(t *testing.T, check rulesCheckEvent, head string, attempts []int, runs ...map[string]any) {
	t.Helper()
	requireCIEvent(t, check, "no_result", "ambiguous", head, "")
	requireDetailEvent(t, check, ambiguousURLsEvent(runs...)...)
	for _, attempt := range attempts {
		requireDetailEvent(t, check, fmt.Sprintf("attempt %d", attempt))
	}
	requireDetailEvent(t, check, "distinct names", "new head")
	ambiguousRequireOfferEvent(t, check, false)
}

func ambiguousRequireNoneEvent(t *testing.T, check rulesCheckEvent) {
	t.Helper()
	if len(check.Results) != 0 {
		t.Errorf("check %s holds %+v, want no result", check.BlockID, check.Results)
	}
}

func ambiguousRequireGap(t *testing.T, check rulesCheckEvent, head string, suite int64, words string) {
	t.Helper()
	requireCIEvent(t, check, "unread", "read_failed", head, "")
	requireDetailEvent(t, check, strconv.FormatInt(suite, 10), words)
	ambiguousRequireNoneEvent(t, check)
}

const (
	ambiguousSuiteRunning = "has not completed"
	ambiguousNoWorkflow   = "no workflow run"
	ambiguousAttemptHole  = "lacks an attempt"
	ambiguousSuiteShort   = "counts more runs"
)
