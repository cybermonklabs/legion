package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	attemptsProjectEvent  = "RRW"
	attemptsBuildEvent    = "build / test"
	attemptsLintEvent     = "lint / lint"
	attemptsCodeQLEvent   = "CodeQL"
	attemptsCIEvent       = ".github/workflows/ci.yaml"
	attemptsLintFlowEvent = ".github/workflows/lint.yaml"
)

var (
	attemptsUnreadEvent = rulesCheckStateEvent{Answer: "unknown", Reason: "read_failed", CICase: "read_failed"}
	attemptsPassEvent   = rulesCheckStateEvent{Answer: "yes", CICase: "success", Roles: []string{"ci"}}
	attemptsAbsentEvent = rulesCheckStateEvent{Answer: "no", Reason: "no_result", CICase: "absent"}
)

func attemptsHeadEvent(number int) string { return fmt.Sprintf("7388e2e%033d", number) }

func attemptsSuiteEvent(number, k int) int64      { return int64(number*10000 + k) }
func attemptsRunIDEvent(number, k int) int64      { return int64(number*100 + k) }
func attemptsCheckRunIDEvent(number, k int) int64 { return int64(number*1000 + k) }

func attemptsAtEvent(clock string) string { return "2026-12-03T" + clock + "Z" }

func attemptsWorkflowRunEvent(number, k int, path, event string, attempt int, started string) rulesWorkflowRunEvent {
	return rulesWorkflowRunEvent{
		ID: attemptsRunIDEvent(number, k), CheckSuiteID: attemptsSuiteEvent(number, k), Path: path, Event: event,
		RunAttempt: attempt, RunStartedAt: started, Conclusion: "success",
	}
}

func attemptsCheckRunEvent(number, j int, name, conclusion string, k int, started, completed string) map[string]any {
	run := rulesSuiteRunEvent(attemptsCheckRunIDEvent(number, j), name, conclusion, attemptsSuiteEvent(number, k), started)
	if conclusion != "" {
		run["completed_at"] = completed
	}
	return run
}

func attemptsCICheckEvent(id, name string) string {
	return rulesCheckBlockEvent(id, fmt.Sprintf("when=%q ci_check=%q ", "before_merge", name), "The job "+name+" passes at the head.")
}

func (s *rulesServerEvent) attemptsIssue(t *testing.T, title, verification string) string {
	t.Helper()
	return s.issue(t, attemptsProjectEvent, title, rulesRepoEvent, verification)
}

type attemptsAttempt struct {
	Number    int
	StartedAt string
}

type attemptsRow struct {
	RunID       int64
	Attempt     attemptsAttempt
	Repo, Head  string
	Suite       int64
	Path, Event string
	Stub        bool
}

func (s *rulesServerEvent) recordedAttempts(t *testing.T, run rulesWorkflowRunEvent) []attemptsRow {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `select run_id, run_attempt, lower(repo), head_sha, coalesce(check_suite_id, 0),
		coalesce(path, ''), coalesce(event, ''), run_started_at, stub
		from ci_workflow_runs where run_id = $1 or check_suite_id = $2 order by run_attempt, run_id`, run.ID, run.CheckSuiteID)
	if err != nil {
		t.Fatalf("read the attempts of workflow run %d: %v", run.ID, err)
	}
	defer rows.Close()
	var held []attemptsRow
	for rows.Next() {
		var row attemptsRow
		var started *time.Time
		if err := rows.Scan(&row.RunID, &row.Attempt.Number, &row.Repo, &row.Head, &row.Suite, &row.Path, &row.Event, &started, &row.Stub); err != nil {
			t.Fatalf("read an attempt of workflow run %d: %v", run.ID, err)
		}
		if started != nil {
			row.Attempt.StartedAt = started.UTC().Format(time.RFC3339)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempts of workflow run %d: %v", run.ID, err)
	}
	return held
}

func (s *rulesServerEvent) requireAttempts(t *testing.T, head string, run rulesWorkflowRunEvent, attempts ...attemptsAttempt) {
	t.Helper()
	held := s.recordedAttempts(t, run)
	want := make([]attemptsRow, len(attempts))
	for i, attempt := range attempts {
		want[i] = attemptsRow{RunID: run.ID, Attempt: attempt, Repo: rulesRepoEvent, Head: head, Suite: run.CheckSuiteID, Path: run.Path, Event: run.Event}
	}
	t.Logf("Dispatch's record holds of workflow run %d: %+v", run.ID, held)
	if !slices.Equal(held, want) {
		t.Errorf("Dispatch's record holds of workflow run %d at %s %+v, want %+v", run.ID, head, held, want)
	}
}

type attemptsRun struct {
	Name, Repo, Head string
	Suite            int64
	StartedAt        string
}

func (s *rulesServerEvent) recordedRun(t *testing.T, id int64) (attemptsRun, bool) {
	t.Helper()
	var run attemptsRun
	var started *time.Time
	err := s.database.Pool.QueryRow(t.Context(), `select name, lower(repo), head_sha, check_suite_id, started_at from ci_check_runs where check_run_id = $1`, id).
		Scan(&run.Name, &run.Repo, &run.Head, &run.Suite, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return attemptsRun{}, false
	}
	if err != nil {
		t.Fatalf("read check run %d of Dispatch's record: %v", id, err)
	}
	if started != nil {
		run.StartedAt = started.UTC().Format(time.RFC3339)
	}
	return run, true
}

func (s *rulesServerEvent) recordRowsOf(t *testing.T, head string) int {
	t.Helper()
	var rows int
	if err := s.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from ci_check_runs where head_sha = $1) + (select count(*) from ci_check_suites where head_sha = $1) +
		(select count(*) from ci_workflow_runs where head_sha = $1) + (select count(*) from ci_workflow_jobs where head_sha = $1)`,
		head).Scan(&rows); err != nil {
		t.Fatalf("count the rows of Dispatch's record at %s: %v", head, err)
	}
	return rows
}

func attemptsWorkflowJobWebhook(head string, run rulesWorkflowRunEvent, checkRun map[string]any) map[string]any {
	return map[string]any{
		"action": "completed",
		"workflow_job": map[string]any{
			"id": checkRun["id"], "run_id": run.ID, "run_attempt": run.RunAttempt, "head_sha": head, "name": checkRun["name"],
			"status": "completed", "conclusion": checkRun["conclusion"], "started_at": checkRun["started_at"],
			"completed_at": checkRun["completed_at"],
			"html_url":     fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%v", rulesRepoEvent, run.ID, checkRun["id"]),
			"run_url":      fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", rulesRepoEvent, run.ID),
		},
		"repository":   rulesRepositoryEvent(rulesRepoEvent),
		"installation": map[string]any{"id": rulesInstallationsEvent[rulesRepoEvent]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func attemptsCIReads(requests []string) []string {
	var reads []string
	for _, request := range requests {
		called, _, _ := strings.Cut(request, "?")
		method, target, _ := strings.Cut(called, " ")
		_, rest, inRepository := rulesRepoPathEvent(target)
		switch {
		case method == http.MethodPost && target == "/graphql",
			inRepository && (strings.Contains(rest, "/check-runs") || strings.Contains(rest, "/check-suites") ||
				strings.HasSuffix(rest, "/status") || strings.Contains(rest, "/statuses") || strings.HasPrefix(rest, "/actions/")):
			reads = append(reads, request)
		}
	}
	return reads
}

func attemptsBeyondToken(requests []string) []string {
	var beyond []string
	for _, request := range requests {
		called, _, _ := strings.Cut(request, "?")
		switch {
		case called == "GET /repos/"+rulesRepoEvent+"/installation", strings.HasPrefix(called, "POST /app/installations/"):
		default:
			beyond = append(beyond, request)
		}
	}
	return beyond
}

func (s *rulesServerEvent) requireStoredAsResults(t *testing.T, issue, id, head, state, ciCase, result string) {
	t.Helper()
	check := s.results(t, issue, id, "")
	requireCIEvent(t, check, state, ciCase, head, result)
	subject, found := rulesSubjectStateEvent(check, head)
	if !found {
		t.Fatalf("dispatch results names no subject of %s of %s at %s", id, issue, head)
	}
	s.requireStoredStates(t, rulesStateWantEvent{Issue: issue, Repo: rulesRepoEvent, Head: head, Check: id, Want: subject})
}

func (s *rulesServerEvent) attemptsReadOnlyToken(t *testing.T) string {
	t.Helper()
	answer := s.process.call(t, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"results rules read-only","scopes":["read"]}`, http.StatusCreated)
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer, &minted); err != nil || minted.Token == "" {
		t.Fatalf("mint a read-only personal token: %v: %s", err, answer)
	}
	return minted.Token
}

func (s *rulesServerEvent) attemptsReadOnlyResults(t *testing.T, token, issue, id string) rulesCheckEvent {
	t.Helper()
	var answer httpAnswer
	s.listener.observeResults(t, func() {
		answer = s.process.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.Header{"Authorization": {"Bearer " + token}})
	})
	if answer.status != http.StatusOK {
		t.Fatalf("the read-only read of %s's results answered %s", issue, answer)
	}
	return rulesChecksEvent(t, string(answer.body), "checks", id)
}

func (s *rulesServerEvent) attemptsStoredStates(t *testing.T, issue, head, check string) []rulesCheckStateEvent {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `
		select seq, payload::text, coalesce((select event_seq from check_states
			where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4), 0)
		from events
		where issue_key = $1 and type = $5 and lower(payload->>'repo') = lower($2) and payload->>'head' = $3 and payload->>'check' = $4
		order by seq`, issue, rulesRepoEvent, head, check, model.CheckStateChangedEventType)
	if err != nil {
		t.Fatalf("read the check.state_changed events of %s of %s at %s: %v", check, issue, head, err)
	}
	defer rows.Close()
	var states []rulesCheckStateEvent
	var last, stored int64
	for rows.Next() {
		var payload string
		if err := rows.Scan(&last, &payload, &stored); err != nil {
			t.Fatalf("read a check.state_changed event of %s of %s at %s: %v", check, issue, head, err)
		}
		var event model.CheckStateChangedEventPayload
		if err := json.Unmarshal([]byte(payload), &event); err != nil || event.State == nil {
			t.Fatalf("decode the check.state_changed event %d of %s of %s at %s, want a state: %v: %s", last, check, issue, head, err, payload)
		}
		states = append(states, rulesCheckStateEvent{Answer: *event.State, Reason: event.Reason, CICase: event.CICase, Roles: event.Roles})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the check.state_changed events of %s of %s at %s: %v", check, issue, head, err)
	}
	if len(states) == 0 || last != stored {
		t.Fatalf("the check.state_changed events of %s of %s at %s are %+v, the last of seq %d, and the stored state's event is of seq %d: want events through the stored state",
			check, issue, head, states, last, stored)
	}
	return states
}

// The check c-attempts-surface, on Dispatch's CI record: every delivery reaches the record through
// the listener's copy on GitHub's lane and Dispatch's CI-lane intake, whose post returns once the
// intake has applied it, and the loopback GitHub holds each head's runs as the deliveries give
// them, so a read that fell back to GitHub would find them. The test releases no CI reconcile
// pass and runs no repair, so a head decides only from its deliveries.
//
// Mutants, each of which fails a subtest named here: the workflow_run handler keeping an
// attempt's newest start rather than its first (the first subtest); one row a workflow run rather
// than one an attempt (the second and third); a results read that lists a head's check runs at
// GitHub where the record lacks a suite's facts (the writer's read of #99 and the last subtest);
// and a head-wide gap rather than one that touches its suite's names (the shared head's c-lint).
func TestResultsRulesRecordEachWorkflowRunAttemptInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	server.project(t, attemptsProjectEvent, "")

	const folding = 91
	foldHead := attemptsHeadEvent(folding)
	postRun := func(t *testing.T, action string, run rulesWorkflowRunEvent) {
		t.Helper()
		server.listener.postWorkflowRun(t, rulesRepoEvent, foldHead, folding, action, run)
	}
	firstStart, secondStart := attemptsAtEvent("09:00:00"), attemptsAtEvent("09:20:00")
	rerun := attemptsWorkflowRunEvent(folding, 1, attemptsCIEvent, "pull_request", 1, firstStart)

	t.Run("a workflow_run delivery writes its attempt into Dispatch's record of the head, with its suite, workflow file, event, run id and start, and each action of one attempt keeps the first start a delivery gave", func(t *testing.T) {
		postRun(t, "requested", rerun)
		server.requireAttempts(t, foldHead, rerun, attemptsAttempt{Number: 1, StartedAt: firstStart})
		postRun(t, "in_progress", rerun)
		server.requireAttempts(t, foldHead, rerun, attemptsAttempt{Number: 1, StartedAt: firstStart})
		completed := rerun
		completed.RunStartedAt = attemptsAtEvent("09:00:30")
		postRun(t, "completed", completed)
		server.requireAttempts(t, foldHead, rerun, attemptsAttempt{Number: 1, StartedAt: firstStart})
	})

	t.Run("a second attempt adds its own start and keeps the first attempt's", func(t *testing.T) {
		second := rerun
		second.RunAttempt, second.RunStartedAt = 2, secondStart
		postRun(t, "requested", second)
		server.requireAttempts(t, foldHead, rerun,
			attemptsAttempt{Number: 1, StartedAt: firstStart}, attemptsAttempt{Number: 2, StartedAt: secondStart})
	})

	t.Run("attempt 2's deliveries before attempt 1's leave both attempts, each with its own start", func(t *testing.T) {
		first := attemptsWorkflowRunEvent(folding, 2, attemptsCIEvent, "pull_request", 1, attemptsAtEvent("09:05:00"))
		second := first
		second.RunAttempt, second.RunStartedAt = 2, attemptsAtEvent("09:40:00")
		postRun(t, "requested", second)
		postRun(t, "completed", second)
		postRun(t, "requested", first)
		postRun(t, "completed", first)
		server.requireAttempts(t, foldHead, first,
			attemptsAttempt{Number: 1, StartedAt: first.RunStartedAt}, attemptsAttempt{Number: 2, StartedAt: second.RunStartedAt})
	})

	t.Run("a delivery with no run_started_at records its attempt with no start, and a later delivery with a start sets it", func(t *testing.T) {
		lint := attemptsWorkflowRunEvent(folding, 3, attemptsLintFlowEvent, "pull_request", 1, attemptsAtEvent("09:10:00"))
		unstarted := rulesWorkflowRunWebhookEvent(rulesRepoEvent, foldHead, folding, "requested", lint)
		delete(unstarted["workflow_run"].(map[string]any), "run_started_at")
		server.listener.postGitHubWebhook(t, "workflow_run", unstarted)
		server.requireAttempts(t, foldHead, lint, attemptsAttempt{Number: 1})
		postRun(t, "in_progress", lint)
		server.requireAttempts(t, foldHead, lint, attemptsAttempt{Number: 1, StartedAt: lint.RunStartedAt})
	})

	t.Run("each check_run delivery writes its run into Dispatch's record with its suite and start", func(t *testing.T) {
		runs := []map[string]any{
			attemptsCheckRunEvent(folding, 1, attemptsBuildEvent, "", 1, attemptsAtEvent("09:00:10"), ""),
			attemptsCheckRunEvent(folding, 2, attemptsBuildEvent, "", 2, attemptsAtEvent("09:05:10"), ""),
		}
		for _, run := range runs {
			server.listener.postCheckRun(t, rulesRepoEvent, foldHead, folding, "created", run)
		}
		for index, run := range runs {
			id := attemptsCheckRunIDEvent(folding, index+1)
			held, found := server.recordedRun(t, id)
			want := attemptsRun{Name: attemptsBuildEvent, Repo: rulesRepoEvent, Head: foldHead, Suite: attemptsSuiteEvent(folding, index+1), StartedAt: run["started_at"].(string)}
			t.Logf("Dispatch's record holds check run %d: %+v (held %t)", id, held, found)
			if !found || held != want {
				t.Errorf("Dispatch's record holds check run %d as %+v (held %t), want %+v", id, held, found, want)
			}
		}
	})

	const scanned, delivered, unheld = 92, 95, 99
	scannedHead, deliveredHead, unheldHead := attemptsHeadEvent(scanned), attemptsHeadEvent(delivered), attemptsHeadEvent(unheld)
	scannedSuite := attemptsWorkflowRunEvent(scanned, 1, attemptsCIEvent, "pull_request", 1, attemptsAtEvent("09:00:00"))
	scannedBuild := attemptsCheckRunEvent(scanned, 1, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00"))
	scannedCodeQL := rulesCheckRunEvent(attemptsCheckRunIDEvent(scanned, 2), attemptsCodeQLEvent, "success", rulesOtherAppEvent, rulesOtherAppSlugEvent)
	scannedCodeQL["check_suite"], scannedCodeQL["started_at"] = map[string]any{"id": attemptsSuiteEvent(scanned, 2)}, attemptsAtEvent("09:01:00")
	deliveredSuite := attemptsWorkflowRunEvent(delivered, 1, attemptsCIEvent, "pull_request", 1, attemptsAtEvent("09:00:00"))
	deliveredBuild := attemptsCheckRunEvent(delivered, 1, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00"))
	unheldLintSuite := attemptsWorkflowRunEvent(unheld, 1, attemptsLintFlowEvent, "pull_request", 1, attemptsAtEvent("09:30:00"))
	unheldPushSuite := attemptsWorkflowRunEvent(unheld, 2, attemptsCIEvent, "push", 1, attemptsAtEvent("09:00:00"))
	unheldLint := attemptsCheckRunEvent(unheld, 1, attemptsLintEvent, "success", 1, attemptsAtEvent("09:31:00"), attemptsAtEvent("09:33:00"))
	unheldBuild := attemptsCheckRunEvent(unheld, 2, attemptsBuildEvent, "success", 2, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00"))
	var scannedIssue, deliveredIssue, unheldIssue string

	t.Run("the listener's copies of three heads' deliveries make Dispatch's record of each, and the settler settles each from it", func(t *testing.T) {
		server.github.setRuns(rulesRepoEvent, scannedHead, scannedBuild, scannedCodeQL)
		server.github.setWorkflowRuns(rulesRepoEvent, scannedHead, scannedSuite)
		server.github.setRuns(rulesRepoEvent, deliveredHead, deliveredBuild)
		server.github.setWorkflowRuns(rulesRepoEvent, deliveredHead, deliveredSuite)
		server.github.setRuns(rulesRepoEvent, unheldHead, unheldLint, unheldBuild)
		server.github.setWorkflowRuns(rulesRepoEvent, unheldHead, unheldLintSuite, unheldPushSuite)
		scannedIssue = server.attemptsIssue(t, "A head with a run of another App", attemptsCICheckEvent("c-build", attemptsBuildEvent)+attemptsCICheckEvent("c-scan", attemptsCodeQLEvent))
		deliveredIssue = server.attemptsIssue(t, "A head settled from its deliveries", attemptsCICheckEvent("c-build", attemptsBuildEvent))
		unheldIssue = server.attemptsIssue(t, "A head whose record holds no run of a suite GitHub holds", attemptsCICheckEvent("c-build", attemptsBuildEvent))
		server.openPullRequest(t, scannedIssue, rulesRepoEvent, scanned, scannedHead)
		server.openPullRequest(t, deliveredIssue, rulesRepoEvent, delivered, deliveredHead)
		server.openPullRequest(t, unheldIssue, rulesRepoEvent, unheld, unheldHead)
		server.listener.sendWholeHead(t, rulesRepoEvent, scannedHead, scanned, []map[string]any{scannedBuild, scannedCodeQL}, scannedSuite)
		server.listener.sendWholeHead(t, rulesRepoEvent, deliveredHead, delivered, []map[string]any{deliveredBuild}, deliveredSuite)
		server.listener.postWholeHead(t, rulesRepoEvent, unheldHead, unheld, []map[string]any{unheldLint}, unheldLintSuite)
		server.requireStoredStates(t,
			rulesStateWantEvent{Issue: scannedIssue, Repo: rulesRepoEvent, Head: scannedHead, Check: "c-build", Want: attemptsPassEvent},
			rulesStateWantEvent{Issue: scannedIssue, Repo: rulesRepoEvent, Head: scannedHead, Check: "c-scan", Want: attemptsAbsentEvent},
			rulesStateWantEvent{Issue: deliveredIssue, Repo: rulesRepoEvent, Head: deliveredHead, Check: "c-build", Want: attemptsPassEvent},
			rulesStateWantEvent{Issue: unheldIssue, Repo: rulesRepoEvent, Head: unheldHead, Check: "c-build", Want: attemptsAbsentEvent},
		)
	})

	var heads sync.WaitGroup
	heads.Go(func() {
		t.Run("the head with a run of another App stores what dispatch results reads: its GitHub Actions run's pass, and its other App's check absent", func(t *testing.T) {
			server.requireStoredAsResults(t, scannedIssue, "c-build", scannedHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunIDEvent(scanned, 1), 10))
			server.requireStoredAsResults(t, scannedIssue, "c-scan", scannedHead, "no_result", "absent", "")
		})
	})

	t.Run("once the push suite's completed check_suite lands at the head whose record holds no run of it, counting one run, a read-only caller's read reads the check unread, as the settler stores it", func(t *testing.T) {
		server.listener.postCheckSuite(t, rulesRepoEvent, unheldHead, unheld, rulesCheckSuite{ID: attemptsSuiteEvent(unheld, 2), App: unheldBuild["app"], Count: 1})
		server.requireStoredStates(t, rulesStateWantEvent{Issue: unheldIssue, Repo: rulesRepoEvent, Head: unheldHead, Check: "c-build", Want: attemptsUnreadEvent})
		token := server.attemptsReadOnlyToken(t)
		check := server.attemptsReadOnlyResults(t, token, unheldIssue, "c-build")
		requireCIEvent(t, check, "unread", "read_failed", unheldHead, "")
	})
	heads.Wait()

	t.Run("dispatch results, a writer's read, reads it unread, naming the push suite, and asks GitHub nothing for CI", func(t *testing.T) {
		before := len(server.github.served())
		check := server.results(t, unheldIssue, "c-build", "")
		requests := server.github.served()[before:]
		requireCIEvent(t, check, "unread", "read_failed", unheldHead, "")
		requireDetailEvent(t, check, fmt.Sprintf("check suite %d", attemptsSuiteEvent(unheld, 2)))
		t.Logf("the writer's read sent GitHub %q", requests)
		if beyond := attemptsBeyondToken(requests); len(beyond) > 0 {
			t.Errorf("the writer's read sent GitHub %q, want nothing: Dispatch's record is the read's one source of CI", beyond)
		}
	})

	t.Run("once the push suite's run and its workflow run land, the head decides in its stored state and in dispatch results alike", func(t *testing.T) {
		server.listener.sendGitHubWebhook(t, "check_run", rulesCheckRunWebhookEvent(rulesRepoEvent, unheldHead, unheld, "completed", unheldBuild))
		server.listener.postWorkflowRun(t, rulesRepoEvent, unheldHead, unheld, "completed", unheldPushSuite)
		server.requireStoredAsResults(t, unheldIssue, "c-build", unheldHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunIDEvent(unheld, 2), 10))
	})

	t.Run("GitHub was asked for no check run, check suite, commit status, workflow run, workflow job or CI rollup in the whole test, and the head whose deliveries made its record stays settled from it", func(t *testing.T) {
		requireAttemptsNoGitHubCIEvent(t, server, deliveredHead)
		server.requireStoredStates(t, rulesStateWantEvent{Issue: deliveredIssue, Repo: rulesRepoEvent, Head: deliveredHead, Check: "c-build", Want: attemptsPassEvent})
	})
}

func TestResultsRulesReadIncompleteWorkflowSuitesInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	server.project(t, attemptsProjectEvent, "")

	var heads sync.WaitGroup
	const late = 94
	lateHead := attemptsHeadEvent(late)
	lateSuites := []rulesWorkflowRunEvent{
		attemptsWorkflowRunEvent(late, 1, attemptsCIEvent, "pull_request", 1, attemptsAtEvent("09:00:00")),
		attemptsWorkflowRunEvent(late, 2, attemptsCIEvent, "push", 1, attemptsAtEvent("09:10:00")),
	}
	lateRuns := []map[string]any{
		attemptsCheckRunEvent(late, 1, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00")),
		attemptsCheckRunEvent(late, 2, attemptsBuildEvent, "success", 2, attemptsAtEvent("09:11:00"), attemptsAtEvent("09:16:00")),
	}
	var lateIssue string

	heads.Go(func() {
		t.Run("a head whose workflow_run delivery for one of its two suites comes after its check runs and both suites' completions reads unread", func(t *testing.T) {
			server.github.setRuns(rulesRepoEvent, lateHead, lateRuns...)
			server.github.setWorkflowRuns(rulesRepoEvent, lateHead, lateSuites...)
			lateIssue = server.attemptsIssue(t, "A head whose suite's delivery comes late", attemptsCICheckEvent("c-build", attemptsBuildEvent))
			server.openPullRequest(t, lateIssue, rulesRepoEvent, late, lateHead)
			server.listener.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(rulesRepoEvent, lateHead, late, "completed", lateSuites[0]))
			server.listener.postWholeHead(t, rulesRepoEvent, lateHead, late, lateRuns)
			server.requireStoredStates(t, rulesStateWantEvent{Issue: lateIssue, Repo: rulesRepoEvent, Head: lateHead, Check: "c-build", Want: attemptsUnreadEvent})
		})

		t.Run("once that delivery lands, the stored state follows dispatch results", func(t *testing.T) {
			server.listener.postWorkflowRun(t, rulesRepoEvent, lateHead, late, "completed", lateSuites[1])
			server.requireStoredAsResults(t, lateIssue, "c-build", lateHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunIDEvent(late, 2), 10))
		})
	})

	const withheld = 93
	withheldHead := attemptsHeadEvent(withheld)
	withheldSuites := []rulesWorkflowRunEvent{
		attemptsWorkflowRunEvent(withheld, 1, attemptsCIEvent, "pull_request", 1, attemptsAtEvent("09:00:00")),
		attemptsWorkflowRunEvent(withheld, 2, attemptsCIEvent, "push", 1, attemptsAtEvent("09:10:00")),
	}
	withheldRuns := []map[string]any{
		attemptsCheckRunEvent(withheld, 1, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00")),
		attemptsCheckRunEvent(withheld, 2, attemptsBuildEvent, "success", 2, attemptsAtEvent("09:11:00"), attemptsAtEvent("09:16:00")),
	}

	heads.Go(func() {
		t.Run("a head whose workflow_run delivery for one of its two suites the harness withholds reads unread, naming the suite", func(t *testing.T) {
			server.github.setRuns(rulesRepoEvent, withheldHead, withheldRuns...)
			server.github.setWorkflowRuns(rulesRepoEvent, withheldHead, withheldSuites...)
			withheldIssue := server.attemptsIssue(t, "A head whose suite's delivery is withheld", attemptsCICheckEvent("c-build", attemptsBuildEvent))
			server.openPullRequest(t, withheldIssue, rulesRepoEvent, withheld, withheldHead)
			server.listener.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(rulesRepoEvent, withheldHead, withheld, "completed", withheldSuites[0]))
			server.listener.postWholeHead(t, rulesRepoEvent, withheldHead, withheld, withheldRuns)
			server.requireStoredStates(t, rulesStateWantEvent{Issue: withheldIssue, Repo: rulesRepoEvent, Head: withheldHead, Check: "c-build", Want: attemptsUnreadEvent})
			check := server.results(t, withheldIssue, "c-build", "")
			requireCIEvent(t, check, "unread", "read_failed", withheldHead, "")
			requireDetailEvent(t, check, fmt.Sprintf("check suite %d", attemptsSuiteEvent(withheld, 2)))
		})
	})

	const shared = 96
	sharedHead := attemptsHeadEvent(shared)
	sharedSuites := []rulesWorkflowRunEvent{
		attemptsWorkflowRunEvent(shared, 1, attemptsCIEvent, "pull_request", 1, attemptsAtEvent("09:00:00")),
		attemptsWorkflowRunEvent(shared, 2, attemptsCIEvent, "push", 1, attemptsAtEvent("09:10:00")),
	}
	sharedRuns := []map[string]any{
		attemptsCheckRunEvent(shared, 1, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00")),
		attemptsCheckRunEvent(shared, 2, attemptsBuildEvent, "success", 2, attemptsAtEvent("09:11:00"), attemptsAtEvent("09:16:00")),
		attemptsCheckRunEvent(shared, 3, attemptsLintEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:03:00")),
	}

	heads.Go(func() {
		t.Run("where two issues hold one pull request, the issue whose check needs the withheld suite reads unread, and the issue whose check needs only a recorded suite passes and leaves the other unread", func(t *testing.T) {
			server.github.setRuns(rulesRepoEvent, sharedHead, sharedRuns...)
			server.github.setWorkflowRuns(rulesRepoEvent, sharedHead, sharedSuites...)
			needsWithheld := server.attemptsIssue(t, "An issue whose check needs the withheld suite", attemptsCICheckEvent("c-build", attemptsBuildEvent))
			server.openPullRequest(t, needsWithheld, rulesRepoEvent, shared, sharedHead)
			server.listener.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(rulesRepoEvent, sharedHead, shared, "completed", sharedSuites[0]))
			server.listener.postWholeHead(t, rulesRepoEvent, sharedHead, shared, sharedRuns)
			server.requireStoredStates(t, rulesStateWantEvent{Issue: needsWithheld, Repo: rulesRepoEvent, Head: sharedHead, Check: "c-build", Want: attemptsUnreadEvent})
			needsRecorded := server.issue(t, attemptsProjectEvent, "An issue whose check needs a recorded suite", rulesOwnRepoEvent, attemptsCICheckEvent("c-lint", attemptsLintEvent))
			server.process.call(t, http.MethodPatch, "/api/v1/issues/"+needsRecorded, encodedBody(t, map[string]any{
				"external_links": []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", rulesRepoEvent, shared)}},
			}), http.StatusOK)
			server.requireStoredStates(t,
				rulesStateWantEvent{Issue: needsRecorded, Repo: rulesRepoEvent, Head: sharedHead, Check: "c-lint", Want: attemptsPassEvent},
				rulesStateWantEvent{Issue: needsWithheld, Repo: rulesRepoEvent, Head: sharedHead, Check: "c-build", Want: attemptsUnreadEvent},
			)
		})
	})

	heads.Wait()

	const unrecorded = 100
	unrecordedHead := attemptsHeadEvent(unrecorded)
	unrecordedSuite := attemptsWorkflowRunEvent(unrecorded, 1, attemptsCIEvent, "workflow_dispatch", 1, attemptsAtEvent("09:00:00"))
	unrecordedRun := attemptsCheckRunEvent(unrecorded, 1, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00"))

	t.Run("dispatch results reads unread a head Dispatch's record holds no row of while GitHub holds its one run, of a workflow_dispatch suite, naming the missing record, then absent once the record holds the head whole", func(t *testing.T) {
		server.github.setRuns(rulesRepoEvent, unrecordedHead, unrecordedRun)
		server.github.setWorkflowRuns(rulesRepoEvent, unrecordedHead, unrecordedSuite)
		issue := server.attemptsIssue(t, "A head Dispatch's record holds nothing of yet", attemptsCICheckEvent("c-build", attemptsBuildEvent))
		server.openPullRequest(t, issue, rulesRepoEvent, unrecorded, unrecordedHead)
		if rows := server.recordRowsOf(t, lateHead); rows == 0 {
			t.Fatalf("Dispatch's record holds no row at %s, whose deliveries it applied: the count cannot tell a head with no row", lateHead)
		}
		if rows := server.recordRowsOf(t, unrecordedHead); rows > 0 {
			t.Fatalf("Dispatch's record holds %d rows at %s before any delivery of it", rows, unrecordedHead)
		}
		check := server.results(t, issue, "c-build", "")
		requireCIEvent(t, check, "unread", "read_failed", unrecordedHead, "")
		requireDetailEvent(t, check, "holds no row of the head")
		server.listener.postWholeHead(t, rulesRepoEvent, unrecordedHead, unrecorded, []map[string]any{unrecordedRun}, unrecordedSuite)
		requireCIEvent(t, server.results(t, issue, "c-build", ""), "no_result", "absent", unrecordedHead, "")
	})
	requireAttemptsNoGitHubCIEvent(t, server, lateHead)
}

func requireAttemptsNoGitHubCIEvent(t *testing.T, server *rulesServerEvent, controlHead string) {
	t.Helper()
	for _, read := range []string{
		"GET /repos/" + rulesRepoEvent + "/commits/" + controlHead + "/check-runs?per_page=100",
		"GET /repos/" + rulesRepoEvent + "/commits/" + controlHead + "/check-suites",
		"GET /repos/" + rulesRepoEvent + "/commits/" + controlHead + "/status",
		"GET /repos/" + rulesRepoEvent + "/actions/runs?head_sha=" + controlHead,
		"GET /repos/" + rulesRepoEvent + "/actions/jobs/1",
		"GET /repos/" + rulesRepoEvent + "/check-runs/1",
		"POST /graphql",
	} {
		if flagged := attemptsCIReads([]string{read}); len(flagged) != 1 {
			t.Fatalf("attemptsCIReads does not flag %q, a CI read", read)
		}
	}
	before := len(server.github.served())
	server.process.call(t, http.MethodGet, "/api/v1/github/app-installation/acme/bench", "", http.StatusOK)
	lookup := server.github.served()[before:]
	if !slices.Contains(lookup, "GET /repos/acme/bench/installation") || len(attemptsCIReads(lookup)) > 0 {
		t.Fatalf("the App's installation lookup of acme/bench sent GitHub %q, want GET /repos/acme/bench/installation and no CI read", lookup)
	}
	served := server.github.served()
	t.Logf("GitHub was sent %d requests in the test", len(served))
	if reads := attemptsCIReads(served); len(reads) > 0 {
		t.Errorf("GitHub was asked %q, want no CI read: every head decides from Dispatch's record of its deliveries", reads)
	}
}

func TestResultsRulesReadLateWorkflowAttemptsInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	server.project(t, attemptsProjectEvent, "")

	var heads sync.WaitGroup
	const rerunLate = 97
	rerunHead := attemptsHeadEvent(rerunLate)
	rerunFirst := attemptsWorkflowRunEvent(rerunLate, 1, attemptsCIEvent, "pull_request", 1, attemptsAtEvent("09:00:00"))
	rerunSecond := rerunFirst
	rerunSecond.RunAttempt, rerunSecond.RunStartedAt = 2, attemptsAtEvent("09:30:00")
	rerunRuns := []map[string]any{
		attemptsCheckRunEvent(rerunLate, 1, attemptsBuildEvent, "failure", 1, attemptsAtEvent("09:00:10"), attemptsAtEvent("09:05:00")),
		attemptsCheckRunEvent(rerunLate, 2, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:30:10"), attemptsAtEvent("09:35:00")),
	}

	heads.Go(func() {
		t.Run("a one-job suite whose attempt-2 workflow_run delivery comes after attempt 2's runs completed reads unread, then passes once it lands", func(t *testing.T) {
			server.github.setRuns(rulesRepoEvent, rerunHead, rerunRuns...)
			server.github.setWorkflowRuns(rulesRepoEvent, rerunHead, rerunSecond)
			issue := server.attemptsIssue(t, "A re-run whose attempt's delivery comes late", attemptsCICheckEvent("c-build", attemptsBuildEvent))
			server.openPullRequest(t, issue, rulesRepoEvent, rerunLate, rerunHead)
			server.listener.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(rulesRepoEvent, rerunHead, rerunLate, "requested", rerunFirst))
			server.listener.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(rulesRepoEvent, rerunHead, rerunLate, "completed", rerunFirst))
			for index, run := range rerunRuns {
				server.listener.sendGitHubWebhook(t, "check_run", rulesCheckRunWebhookEvent(rulesRepoEvent, rerunHead, rerunLate, "completed", run))
				server.listener.sendGitHubWebhook(t, "workflow_job", attemptsWorkflowJobWebhook(rerunHead, []rulesWorkflowRunEvent{rerunFirst, rerunSecond}[index], run))
			}
			server.listener.sendCheckSuite(t, rulesRepoEvent, rerunHead, rerunLate, rulesCheckSuite{ID: attemptsSuiteEvent(rerunLate, 1), App: rerunRuns[1]["app"], Count: 1})
			server.listener.awaitCIApplied(t)
			server.requireStoredStates(t, rulesStateWantEvent{Issue: issue, Repo: rulesRepoEvent, Head: rerunHead, Check: "c-build", Want: attemptsUnreadEvent})
			requireDetailEvent(t, server.results(t, issue, "c-build", ""), "made before the CI lane's latest activation")
			server.listener.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(rulesRepoEvent, rerunHead, rerunLate, "requested", rerunSecond))
			server.listener.postWorkflowRun(t, rulesRepoEvent, rerunHead, rerunLate, "completed", rerunSecond)
			server.requireStoredAsResults(t, issue, "c-build", rerunHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunIDEvent(rerunLate, 2), 10))
		})
	})

	const dispatched = 98
	dispatchedHead := attemptsHeadEvent(dispatched)
	dispatchedSuite := attemptsWorkflowRunEvent(dispatched, 1, attemptsCIEvent, "workflow_dispatch", 1, attemptsAtEvent("09:00:00"))
	dispatchedRun := attemptsCheckRunEvent(dispatched, 1, attemptsBuildEvent, "success", 1, attemptsAtEvent("09:01:00"), attemptsAtEvent("09:06:00"))

	heads.Go(func() {
		t.Run("a head whose name's only run is in one workflow_dispatch suite, whose workflow_run delivery comes after its check run and its suite's completion, reads unread, never a pass, then absent once the delivery lands", func(t *testing.T) {
			server.github.setRuns(rulesRepoEvent, dispatchedHead, dispatchedRun)
			server.github.setWorkflowRuns(rulesRepoEvent, dispatchedHead, dispatchedSuite)
			issue := server.attemptsIssue(t, "A head of a dispatched run alone", attemptsCICheckEvent("c-build", attemptsBuildEvent))
			server.openPullRequest(t, issue, rulesRepoEvent, dispatched, dispatchedHead)
			server.listener.postWholeHead(t, rulesRepoEvent, dispatchedHead, dispatched, []map[string]any{dispatchedRun})
			server.awaitMarksTaken(t, issue)
			if stored, found := server.storedState(t, issue, rulesRepoEvent, dispatchedHead, "c-build"); !found || !stored.equal(attemptsUnreadEvent) {
				t.Errorf("once the settler took every mark of %s, the stored state of c-build at %s is %+v (found %t), want %+v: its run completed and its suite's event is not known",
					issue, dispatchedHead, stored, found, attemptsUnreadEvent)
			}
			server.listener.postWorkflowRun(t, rulesRepoEvent, dispatchedHead, dispatched, "completed", dispatchedSuite)
			server.requireStoredStates(t, rulesStateWantEvent{Issue: issue, Repo: rulesRepoEvent, Head: dispatchedHead, Check: "c-build", Want: attemptsAbsentEvent})
			stored := server.attemptsStoredStates(t, issue, dispatchedHead, "c-build")
			t.Logf("the states the settler stored of c-build at %s, in order: %+v", dispatchedHead, stored)
			if !slices.ContainsFunc(stored, attemptsUnreadEvent.equal) || !stored[len(stored)-1].equal(attemptsAbsentEvent) ||
				slices.ContainsFunc(stored, func(state rulesCheckStateEvent) bool { return state.Answer == "yes" }) {
				t.Errorf("the settler stored %+v of c-build at %s, whose one run is of a workflow_dispatch suite: want unread, absent last, and never a pass", stored, dispatchedHead)
			}
		})
	})
	heads.Wait()
	requireAttemptsNoGitHubCIEvent(t, server, rerunHead)
}
