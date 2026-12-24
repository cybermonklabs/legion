//go:build e2e

package main

import (
	"context"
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
)

const (
	attemptsProject  = "RRW"
	attemptsBuild    = "build / test"
	attemptsLint     = "lint / lint"
	attemptsCodeQL   = "CodeQL"
	attemptsCI       = ".github/workflows/ci.yaml"
	attemptsLintFlow = ".github/workflows/lint.yaml"
)

var (
	attemptsUnread = rulesCheckState{Answer: "unknown", Reason: "read_failed", CICase: "read_failed"}
	attemptsPass   = rulesCheckState{Answer: "yes", CICase: "success", Roles: []string{"ci"}}
	attemptsAbsent = rulesCheckState{Answer: "no", Reason: "no_result", CICase: "absent"}
)

func attemptsHead(number int) string { return fmt.Sprintf("7388e2e%033d", number) }

func attemptsSuite(number, k int) int64      { return int64(number*10000 + k) }
func attemptsRunID(number, k int) int64      { return int64(number*100 + k) }
func attemptsCheckRunID(number, k int) int64 { return int64(number*1000 + k) }

func attemptsAt(clock string) string { return "2026-12-03T" + clock + "Z" }

func attemptsWorkflowRun(number, k int, path, event string, attempt int, started string) rulesWorkflowRun {
	return rulesWorkflowRun{
		ID: attemptsRunID(number, k), CheckSuiteID: attemptsSuite(number, k), Path: path, Event: event,
		RunAttempt: attempt, RunStartedAt: started, Conclusion: "success",
	}
}

func attemptsCheckRun(number, j int, name, conclusion string, k int, started, completed string) map[string]any {
	run := rulesSuiteRun(attemptsCheckRunID(number, j), name, conclusion, attemptsSuite(number, k), started)
	if conclusion != "" {
		run["completed_at"] = completed
	}
	return run
}

func attemptsCICheck(id, name string) string {
	return rulesCheckBlock(id, fmt.Sprintf("when=%q ci_check=%q ", "before_merge", name), "The job "+name+" passes at the head.")
}

func (s *rulesServer) attemptsIssue(t *testing.T, title, verification string) string {
	t.Helper()
	return s.issue(t, attemptsProject, title, rulesRepo, verification)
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

func (s *rulesServer) recordedAttempts(t *testing.T, run rulesWorkflowRun) []attemptsRow {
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

func (s *rulesServer) requireAttempts(t *testing.T, head string, run rulesWorkflowRun, attempts ...attemptsAttempt) {
	t.Helper()
	held := s.recordedAttempts(t, run)
	want := make([]attemptsRow, len(attempts))
	for i, attempt := range attempts {
		want[i] = attemptsRow{RunID: run.ID, Attempt: attempt, Repo: rulesRepo, Head: head, Suite: run.CheckSuiteID, Path: run.Path, Event: run.Event}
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

func (s *rulesServer) recordedRun(t *testing.T, id int64) (attemptsRun, bool) {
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

func (s *rulesServer) recordRowsOf(t *testing.T, head string) int {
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

func (s *rulesServer) postRunsAndSuites(t *testing.T, head string, number int, runs []map[string]any) {
	t.Helper()
	s.listener.postCheckRuns(t, rulesRepo, head, number, runs...)
	for _, suite := range rulesSuitesOf(runs) {
		s.listener.postCheckSuite(t, rulesRepo, head, number, suite)
	}
}

func attemptsWorkflowJobWebhook(head string, run rulesWorkflowRun, checkRun map[string]any) map[string]any {
	return map[string]any{
		"action": "completed",
		"workflow_job": map[string]any{
			"id": checkRun["id"], "run_id": run.ID, "run_attempt": run.RunAttempt, "head_sha": head, "name": checkRun["name"],
			"status": "completed", "conclusion": checkRun["conclusion"], "started_at": checkRun["started_at"],
			"completed_at": checkRun["completed_at"],
			"html_url":     fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%v", rulesRepo, run.ID, checkRun["id"]),
			"run_url":      fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", rulesRepo, run.ID),
		},
		"repository":   rulesRepository(rulesRepo),
		"installation": map[string]any{"id": rulesInstallations[rulesRepo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func (s *rulesServer) postWorkflowJob(t *testing.T, head string, run rulesWorkflowRun, checkRun map[string]any) {
	t.Helper()
	s.listener.postGitHubWebhook(t, "workflow_job", attemptsWorkflowJobWebhook(head, run, checkRun))
	s.listener.awaitCIApplied(t)
}

func attemptsCIReads(requests []string) []string {
	var reads []string
	for _, request := range requests {
		called, _, _ := strings.Cut(request, "?")
		method, target, _ := strings.Cut(called, " ")
		_, rest, inRepository := rulesRepoPath(target)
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
		case called == "GET /repos/"+rulesRepo+"/installation", strings.HasPrefix(called, "POST /app/installations/"):
		default:
			beyond = append(beyond, request)
		}
	}
	return beyond
}

func (s *rulesServer) requireStoredAsResults(t *testing.T, issue, id, head, state, ciCase, result string) {
	t.Helper()
	check := s.results(t, issue, id, "")
	requireCI(t, check, state, ciCase, head, result)
	subject, found := rulesSubjectState(check, head)
	if !found {
		t.Fatalf("dispatch results names no subject of %s of %s at %s", id, issue, head)
	}
	s.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: head, Check: id, Want: subject})
}

func (s *rulesServer) attemptsReadOnlyToken(t *testing.T) string {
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

func (s *rulesServer) attemptsReadOnlyResults(t *testing.T, token, issue, id string) rulesCheck {
	t.Helper()
	answer := s.process.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.Header{"Authorization": {"Bearer " + token}})
	if answer.status != http.StatusOK {
		t.Fatalf("the read-only read of %s's results answered %s", issue, answer)
	}
	return rulesChecks(t, string(answer.body), "checks", id)
}

func (s *rulesServer) attemptsWatchStored(t *testing.T, issue, head, check string) (stop func() []rulesCheckState) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var seen []rulesCheckState
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			var state rulesCheckState
			err := s.database.Pool.QueryRow(ctx, `select state, reason, ci_case, roles from check_states
				where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4`,
				issue, rulesRepo, head, check).Scan(&state.Answer, &state.Reason, &state.CICase, &state.Roles)
			if err == nil {
				mu.Lock()
				if !slices.ContainsFunc(seen, state.equal) {
					seen = append(seen, state)
				}
				mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() []rulesCheckState {
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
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
func TestResultsRulesRecordEachWorkflowRunAttempt(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, attemptsProject, "")

	const folding = 91
	foldHead := attemptsHead(folding)
	postRun := func(t *testing.T, action string, run rulesWorkflowRun) {
		t.Helper()
		server.listener.postWorkflowRun(t, rulesRepo, foldHead, folding, action, run)
	}
	firstStart, secondStart := attemptsAt("09:00:00"), attemptsAt("09:20:00")
	rerun := attemptsWorkflowRun(folding, 1, attemptsCI, "pull_request", 1, firstStart)

	t.Run("a workflow_run delivery writes its attempt into Dispatch's record of the head, with its suite, workflow file, event, run id and start, and each action of one attempt keeps the first start a delivery gave", func(t *testing.T) {
		postRun(t, "requested", rerun)
		server.requireAttempts(t, foldHead, rerun, attemptsAttempt{Number: 1, StartedAt: firstStart})
		postRun(t, "in_progress", rerun)
		server.requireAttempts(t, foldHead, rerun, attemptsAttempt{Number: 1, StartedAt: firstStart})
		completed := rerun
		completed.RunStartedAt = attemptsAt("09:00:30")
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
		first := attemptsWorkflowRun(folding, 2, attemptsCI, "pull_request", 1, attemptsAt("09:05:00"))
		second := first
		second.RunAttempt, second.RunStartedAt = 2, attemptsAt("09:40:00")
		postRun(t, "requested", second)
		postRun(t, "completed", second)
		postRun(t, "requested", first)
		postRun(t, "completed", first)
		server.requireAttempts(t, foldHead, first,
			attemptsAttempt{Number: 1, StartedAt: first.RunStartedAt}, attemptsAttempt{Number: 2, StartedAt: second.RunStartedAt})
	})

	t.Run("a delivery with no run_started_at records its attempt with no start, and a later delivery with a start sets it", func(t *testing.T) {
		lint := attemptsWorkflowRun(folding, 3, attemptsLintFlow, "pull_request", 1, attemptsAt("09:10:00"))
		unstarted := rulesWorkflowRunWebhook(rulesRepo, foldHead, folding, "requested", lint)
		delete(unstarted["workflow_run"].(map[string]any), "run_started_at")
		server.listener.postGitHubWebhook(t, "workflow_run", unstarted)
		server.requireAttempts(t, foldHead, lint, attemptsAttempt{Number: 1})
		postRun(t, "in_progress", lint)
		server.requireAttempts(t, foldHead, lint, attemptsAttempt{Number: 1, StartedAt: lint.RunStartedAt})
	})

	t.Run("each check_run delivery writes its run into Dispatch's record with its suite and start", func(t *testing.T) {
		runs := []map[string]any{
			attemptsCheckRun(folding, 1, attemptsBuild, "", 1, attemptsAt("09:00:10"), ""),
			attemptsCheckRun(folding, 2, attemptsBuild, "", 2, attemptsAt("09:05:10"), ""),
		}
		for _, run := range runs {
			server.listener.postCheckRun(t, rulesRepo, foldHead, folding, "created", run)
		}
		for index, run := range runs {
			id := attemptsCheckRunID(folding, index+1)
			held, found := server.recordedRun(t, id)
			want := attemptsRun{Name: attemptsBuild, Repo: rulesRepo, Head: foldHead, Suite: attemptsSuite(folding, index+1), StartedAt: run["started_at"].(string)}
			t.Logf("Dispatch's record holds check run %d: %+v (held %t)", id, held, found)
			if !found || held != want {
				t.Errorf("Dispatch's record holds check run %d as %+v (held %t), want %+v", id, held, found, want)
			}
		}
	})

	const scanned, delivered, unheld = 92, 95, 99
	scannedHead, deliveredHead, unheldHead := attemptsHead(scanned), attemptsHead(delivered), attemptsHead(unheld)
	scannedSuite := attemptsWorkflowRun(scanned, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
	scannedBuild := attemptsCheckRun(scanned, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))
	scannedCodeQL := rulesCheckRun(attemptsCheckRunID(scanned, 2), attemptsCodeQL, "success", rulesOtherApp, rulesOtherAppSlug)
	scannedCodeQL["check_suite"], scannedCodeQL["started_at"] = map[string]any{"id": attemptsSuite(scanned, 2)}, attemptsAt("09:01:00")
	deliveredSuite := attemptsWorkflowRun(delivered, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
	deliveredBuild := attemptsCheckRun(delivered, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))
	unheldLintSuite := attemptsWorkflowRun(unheld, 1, attemptsLintFlow, "pull_request", 1, attemptsAt("09:30:00"))
	unheldPushSuite := attemptsWorkflowRun(unheld, 2, attemptsCI, "push", 1, attemptsAt("09:00:00"))
	unheldLint := attemptsCheckRun(unheld, 1, attemptsLint, "success", 1, attemptsAt("09:31:00"), attemptsAt("09:33:00"))
	unheldBuild := attemptsCheckRun(unheld, 2, attemptsBuild, "success", 2, attemptsAt("09:01:00"), attemptsAt("09:06:00"))
	var scannedIssue, deliveredIssue, unheldIssue string

	t.Run("the listener's copies of three heads' deliveries make Dispatch's record of each, and the settler settles each from it", func(t *testing.T) {
		server.github.setRuns(rulesRepo, scannedHead, scannedBuild, scannedCodeQL)
		server.github.setWorkflowRuns(rulesRepo, scannedHead, scannedSuite)
		server.github.setRuns(rulesRepo, deliveredHead, deliveredBuild)
		server.github.setWorkflowRuns(rulesRepo, deliveredHead, deliveredSuite)
		server.github.setRuns(rulesRepo, unheldHead, unheldLint, unheldBuild)
		server.github.setWorkflowRuns(rulesRepo, unheldHead, unheldLintSuite, unheldPushSuite)
		scannedIssue = server.attemptsIssue(t, "A head with a run of another App", attemptsCICheck("c-build", attemptsBuild)+attemptsCICheck("c-scan", attemptsCodeQL))
		deliveredIssue = server.attemptsIssue(t, "A head settled from its deliveries", attemptsCICheck("c-build", attemptsBuild))
		unheldIssue = server.attemptsIssue(t, "A head whose record holds no run of a suite GitHub holds", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequest(t, scannedIssue, rulesRepo, scanned, scannedHead)
		server.openPullRequest(t, deliveredIssue, rulesRepo, delivered, deliveredHead)
		server.openPullRequest(t, unheldIssue, rulesRepo, unheld, unheldHead)
		server.listener.postWholeHead(t, rulesRepo, scannedHead, scanned, []map[string]any{scannedBuild, scannedCodeQL}, scannedSuite)
		server.listener.postWholeHead(t, rulesRepo, deliveredHead, delivered, []map[string]any{deliveredBuild}, deliveredSuite)
		server.listener.postWholeHead(t, rulesRepo, unheldHead, unheld, []map[string]any{unheldLint}, unheldLintSuite)
		server.requireStoredStates(t,
			rulesStateWant{Issue: scannedIssue, Repo: rulesRepo, Head: scannedHead, Check: "c-build", Want: attemptsPass},
			rulesStateWant{Issue: scannedIssue, Repo: rulesRepo, Head: scannedHead, Check: "c-scan", Want: attemptsAbsent},
			rulesStateWant{Issue: deliveredIssue, Repo: rulesRepo, Head: deliveredHead, Check: "c-build", Want: attemptsPass},
			rulesStateWant{Issue: unheldIssue, Repo: rulesRepo, Head: unheldHead, Check: "c-build", Want: attemptsAbsent},
		)
	})

	t.Run("the head with a run of another App stores what dispatch results reads: its GitHub Actions run's pass, and its other App's check absent", func(t *testing.T) {
		server.requireStoredAsResults(t, scannedIssue, "c-build", scannedHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(scanned, 1), 10))
		server.requireStoredAsResults(t, scannedIssue, "c-scan", scannedHead, "no_result", "absent", "")
	})

	const late = 94
	lateHead := attemptsHead(late)
	lateSuites := []rulesWorkflowRun{
		attemptsWorkflowRun(late, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00")),
		attemptsWorkflowRun(late, 2, attemptsCI, "push", 1, attemptsAt("09:10:00")),
	}
	lateRuns := []map[string]any{
		attemptsCheckRun(late, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00")),
		attemptsCheckRun(late, 2, attemptsBuild, "success", 2, attemptsAt("09:11:00"), attemptsAt("09:16:00")),
	}
	var lateIssue string

	t.Run("a head whose workflow_run delivery for one of its two suites comes after its check runs and both suites' completions reads unread", func(t *testing.T) {
		server.github.setRuns(rulesRepo, lateHead, lateRuns...)
		server.github.setWorkflowRuns(rulesRepo, lateHead, lateSuites...)
		lateIssue = server.attemptsIssue(t, "A head whose suite's delivery comes late", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequest(t, lateIssue, rulesRepo, late, lateHead)
		server.listener.postWorkflowRun(t, rulesRepo, lateHead, late, "completed", lateSuites[0])
		server.postRunsAndSuites(t, lateHead, late, lateRuns)
		server.requireStoredStates(t, rulesStateWant{Issue: lateIssue, Repo: rulesRepo, Head: lateHead, Check: "c-build", Want: attemptsUnread})
	})

	t.Run("once that delivery lands, the stored state follows dispatch results", func(t *testing.T) {
		server.listener.postWorkflowRun(t, rulesRepo, lateHead, late, "completed", lateSuites[1])
		server.requireStoredAsResults(t, lateIssue, "c-build", lateHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(late, 2), 10))
	})

	const withheld = 93
	withheldHead := attemptsHead(withheld)
	withheldSuites := []rulesWorkflowRun{
		attemptsWorkflowRun(withheld, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00")),
		attemptsWorkflowRun(withheld, 2, attemptsCI, "push", 1, attemptsAt("09:10:00")),
	}
	withheldRuns := []map[string]any{
		attemptsCheckRun(withheld, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00")),
		attemptsCheckRun(withheld, 2, attemptsBuild, "success", 2, attemptsAt("09:11:00"), attemptsAt("09:16:00")),
	}

	t.Run("a head whose workflow_run delivery for one of its two suites the harness withholds reads unread, naming the suite", func(t *testing.T) {
		server.github.setRuns(rulesRepo, withheldHead, withheldRuns...)
		server.github.setWorkflowRuns(rulesRepo, withheldHead, withheldSuites...)
		withheldIssue := server.attemptsIssue(t, "A head whose suite's delivery is withheld", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequest(t, withheldIssue, rulesRepo, withheld, withheldHead)
		server.listener.postWorkflowRun(t, rulesRepo, withheldHead, withheld, "completed", withheldSuites[0])
		server.postRunsAndSuites(t, withheldHead, withheld, withheldRuns)
		server.requireStoredStates(t, rulesStateWant{Issue: withheldIssue, Repo: rulesRepo, Head: withheldHead, Check: "c-build", Want: attemptsUnread})
		check := server.results(t, withheldIssue, "c-build", "")
		requireCI(t, check, "unread", "read_failed", withheldHead, "")
		requireDetail(t, check, fmt.Sprintf("check suite %d", attemptsSuite(withheld, 2)))
	})

	const shared = 96
	sharedHead := attemptsHead(shared)
	sharedSuites := []rulesWorkflowRun{
		attemptsWorkflowRun(shared, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00")),
		attemptsWorkflowRun(shared, 2, attemptsCI, "push", 1, attemptsAt("09:10:00")),
	}
	sharedRuns := []map[string]any{
		attemptsCheckRun(shared, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00")),
		attemptsCheckRun(shared, 2, attemptsBuild, "success", 2, attemptsAt("09:11:00"), attemptsAt("09:16:00")),
		attemptsCheckRun(shared, 3, attemptsLint, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:03:00")),
	}

	t.Run("where two issues hold one pull request, the issue whose check needs the withheld suite reads unread, and the issue whose check needs only a recorded suite passes and leaves the other unread", func(t *testing.T) {
		server.github.setRuns(rulesRepo, sharedHead, sharedRuns...)
		server.github.setWorkflowRuns(rulesRepo, sharedHead, sharedSuites...)
		needsWithheld := server.attemptsIssue(t, "An issue whose check needs the withheld suite", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequest(t, needsWithheld, rulesRepo, shared, sharedHead)
		server.listener.postWorkflowRun(t, rulesRepo, sharedHead, shared, "completed", sharedSuites[0])
		server.postRunsAndSuites(t, sharedHead, shared, sharedRuns)
		server.requireStoredStates(t, rulesStateWant{Issue: needsWithheld, Repo: rulesRepo, Head: sharedHead, Check: "c-build", Want: attemptsUnread})
		needsRecorded := server.issue(t, attemptsProject, "An issue whose check needs a recorded suite", rulesOwnRepo, attemptsCICheck("c-lint", attemptsLint))
		server.process.call(t, http.MethodPatch, "/api/v1/issues/"+needsRecorded, encodedBody(t, map[string]any{
			"external_links": []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", rulesRepo, shared)}},
		}), http.StatusOK)
		server.requireStoredStates(t,
			rulesStateWant{Issue: needsRecorded, Repo: rulesRepo, Head: sharedHead, Check: "c-lint", Want: attemptsPass},
			rulesStateWant{Issue: needsWithheld, Repo: rulesRepo, Head: sharedHead, Check: "c-build", Want: attemptsUnread},
		)
	})

	t.Run("once the push suite's completed check_suite lands at the head whose record holds no run of it, counting one run, a read-only caller's read reads the check unread, as the settler stores it", func(t *testing.T) {
		server.listener.postCheckSuite(t, rulesRepo, unheldHead, unheld, rulesCheckSuite{ID: attemptsSuite(unheld, 2), App: unheldBuild["app"], Count: 1})
		server.requireStoredStates(t, rulesStateWant{Issue: unheldIssue, Repo: rulesRepo, Head: unheldHead, Check: "c-build", Want: attemptsUnread})
		token := server.attemptsReadOnlyToken(t)
		check := server.attemptsReadOnlyResults(t, token, unheldIssue, "c-build")
		requireCI(t, check, "unread", "read_failed", unheldHead, "")
	})

	t.Run("dispatch results, a writer's read, reads it unread, naming the push suite, and asks GitHub nothing for CI", func(t *testing.T) {
		before := len(server.github.served())
		check := server.results(t, unheldIssue, "c-build", "")
		requests := server.github.served()[before:]
		requireCI(t, check, "unread", "read_failed", unheldHead, "")
		requireDetail(t, check, fmt.Sprintf("check suite %d", attemptsSuite(unheld, 2)))
		t.Logf("the writer's read sent GitHub %q", requests)
		if beyond := attemptsBeyondToken(requests); len(beyond) > 0 {
			t.Errorf("the writer's read sent GitHub %q, want nothing: Dispatch's record is the read's one source of CI", beyond)
		}
	})

	t.Run("once the push suite's run and its workflow run land, the head decides in its stored state and in dispatch results alike", func(t *testing.T) {
		server.listener.postCheckRun(t, rulesRepo, unheldHead, unheld, "completed", unheldBuild)
		server.listener.postWorkflowRun(t, rulesRepo, unheldHead, unheld, "completed", unheldPushSuite)
		server.requireStoredAsResults(t, unheldIssue, "c-build", unheldHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(unheld, 2), 10))
	})

	const rerunLate = 97
	rerunHead := attemptsHead(rerunLate)
	rerunFirst := attemptsWorkflowRun(rerunLate, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
	rerunSecond := rerunFirst
	rerunSecond.RunAttempt, rerunSecond.RunStartedAt = 2, attemptsAt("09:30:00")
	rerunRuns := []map[string]any{
		attemptsCheckRun(rerunLate, 1, attemptsBuild, "failure", 1, attemptsAt("09:00:10"), attemptsAt("09:05:00")),
		attemptsCheckRun(rerunLate, 2, attemptsBuild, "success", 1, attemptsAt("09:30:10"), attemptsAt("09:35:00")),
	}

	t.Run("a one-job suite whose attempt-2 workflow_run delivery comes after attempt 2's runs completed reads unread, then passes once it lands", func(t *testing.T) {
		server.github.setRuns(rulesRepo, rerunHead, rerunRuns...)
		server.github.setWorkflowRuns(rulesRepo, rerunHead, rerunSecond)
		issue := server.attemptsIssue(t, "A re-run whose attempt's delivery comes late", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequest(t, issue, rulesRepo, rerunLate, rerunHead)
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "requested", rerunFirst)
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "completed", rerunFirst)
		for index, run := range rerunRuns {
			server.listener.postCheckRun(t, rulesRepo, rerunHead, rerunLate, "completed", run)
			server.postWorkflowJob(t, rerunHead, []rulesWorkflowRun{rerunFirst, rerunSecond}[index], run)
		}
		server.listener.postCheckSuite(t, rulesRepo, rerunHead, rerunLate, rulesCheckSuite{ID: attemptsSuite(rerunLate, 1), App: rerunRuns[1]["app"], Count: 1})
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: rerunHead, Check: "c-build", Want: attemptsUnread})
		requireDetail(t, server.results(t, issue, "c-build", ""), "made before the CI lane's latest activation")
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "requested", rerunSecond)
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "completed", rerunSecond)
		server.requireStoredAsResults(t, issue, "c-build", rerunHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(rerunLate, 2), 10))
	})

	const dispatched = 98
	dispatchedHead := attemptsHead(dispatched)
	dispatchedSuite := attemptsWorkflowRun(dispatched, 1, attemptsCI, "workflow_dispatch", 1, attemptsAt("09:00:00"))
	dispatchedRun := attemptsCheckRun(dispatched, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))

	t.Run("a head whose name's only run is in one workflow_dispatch suite, whose workflow_run delivery comes after its check run and its suite's completion, reads unread, never a pass, then absent once the delivery lands", func(t *testing.T) {
		server.github.setRuns(rulesRepo, dispatchedHead, dispatchedRun)
		server.github.setWorkflowRuns(rulesRepo, dispatchedHead, dispatchedSuite)
		issue := server.attemptsIssue(t, "A head of a dispatched run alone", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequest(t, issue, rulesRepo, dispatched, dispatchedHead)
		stop := server.attemptsWatchStored(t, issue, dispatchedHead, "c-build")
		server.postRunsAndSuites(t, dispatchedHead, dispatched, []map[string]any{dispatchedRun})
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: dispatchedHead, Check: "c-build", Want: attemptsUnread})
		server.listener.postWorkflowRun(t, rulesRepo, dispatchedHead, dispatched, "completed", dispatchedSuite)
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: dispatchedHead, Check: "c-build", Want: attemptsAbsent})
		seen := stop()
		t.Logf("the stored states of c-build at %s, in the order the test saw them: %+v", dispatchedHead, seen)
		if slices.ContainsFunc(seen, func(state rulesCheckState) bool { return state.Answer == "yes" }) {
			t.Errorf("the settler stored a pass of c-build at %s, whose one run is of a workflow_dispatch suite: %+v", dispatchedHead, seen)
		}
	})

	const unrecorded = 100
	unrecordedHead := attemptsHead(unrecorded)
	unrecordedSuite := attemptsWorkflowRun(unrecorded, 1, attemptsCI, "workflow_dispatch", 1, attemptsAt("09:00:00"))
	unrecordedRun := attemptsCheckRun(unrecorded, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))

	t.Run("dispatch results reads unread a head Dispatch's record holds no row of while GitHub holds its one run, of a workflow_dispatch suite, naming the missing record, then absent once the record holds the head whole", func(t *testing.T) {
		server.github.setRuns(rulesRepo, unrecordedHead, unrecordedRun)
		server.github.setWorkflowRuns(rulesRepo, unrecordedHead, unrecordedSuite)
		issue := server.attemptsIssue(t, "A head Dispatch's record holds nothing of yet", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequest(t, issue, rulesRepo, unrecorded, unrecordedHead)
		if rows := server.recordRowsOf(t, lateHead); rows == 0 {
			t.Fatalf("Dispatch's record holds no row at %s, whose deliveries it applied: the count cannot tell a head with no row", lateHead)
		}
		if rows := server.recordRowsOf(t, unrecordedHead); rows > 0 {
			t.Fatalf("Dispatch's record holds %d rows at %s before any delivery of it", rows, unrecordedHead)
		}
		check := server.results(t, issue, "c-build", "")
		requireCI(t, check, "unread", "read_failed", unrecordedHead, "")
		requireDetail(t, check, "holds no row of the head")
		server.listener.postWholeHead(t, rulesRepo, unrecordedHead, unrecorded, []map[string]any{unrecordedRun}, unrecordedSuite)
		requireCI(t, server.results(t, issue, "c-build", ""), "no_result", "absent", unrecordedHead, "")
	})

	t.Run("GitHub was asked for no check run, check suite, commit status, workflow run, workflow job or CI rollup in the whole test, and the head whose deliveries made its record stays settled from it", func(t *testing.T) {
		for _, read := range []string{
			"GET /repos/" + rulesRepo + "/commits/" + deliveredHead + "/check-runs?per_page=100",
			"GET /repos/" + rulesRepo + "/commits/" + deliveredHead + "/check-suites",
			"GET /repos/" + rulesRepo + "/commits/" + deliveredHead + "/status",
			"GET /repos/" + rulesRepo + "/actions/runs?head_sha=" + deliveredHead,
			"GET /repos/" + rulesRepo + "/actions/jobs/1",
			"GET /repos/" + rulesRepo + "/check-runs/1",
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
		server.requireStoredStates(t, rulesStateWant{Issue: deliveredIssue, Repo: rulesRepo, Head: deliveredHead, Check: "c-build", Want: attemptsPass})
	})
}
