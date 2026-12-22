//go:build e2e

package main

// The live proof of INFRA-7179's check c-results-ci-missing: the results routes read a check CI
// proves from Dispatch's CI record alone, so a check whose evidence the record does not hold reads
// not known, saying the event evidence is missing, while GitHub holds passing CI at the same head and
// no process asks GitHub for it; once the evidence arrives through the CI intake, a check run
// decides its check, and a commit status decides none. It runs on the harness of the result-rule
// tests (results_rules_e2e_test.go, startRulesServer): envoy-dispatch and this checkout's listener
// on a NATS server and a Postgres database of their own, the background loops that read GitHub held
// off, and a loopback GitHub that counts each CI read by kind.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server and this checkout's
// packages/envoy-client holding its Bun dependencies:
//
//	go test -tags e2e -count=1 -run '^TestTheResultsRoutesReadAMissingCheckRunAndStatusNotKnownUntilTheyArrive$' ./cmd/dispatch/

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// missingCheck is one check of the test's issue: its block id, and the name its ci_check gives,
// the name of a check run, of a commit status's context, or of both at the head.
type missingCheck struct{ id, name string }

// The three checks of the test's issue, each named for the evidence GitHub holds of its ci_check at
// the head:
//   - missingRunCheck: unit-tests, a passing check run of GitHub Actions alone.
//   - missingStatusCheck: ci/lint, a passing commit status alone.
//   - missingSharedCheck: build, a passing check run of GitHub Actions, and a failed commit status
//     of the same context created after the run completed.
var (
	missingRunCheck    = missingCheck{id: "c-check-run", name: "unit-tests"}
	missingStatusCheck = missingCheck{id: "c-status-only", name: "ci/lint"}
	missingSharedCheck = missingCheck{id: "c-shared-name", name: "build"}
	missingChecks      = []missingCheck{missingRunCheck, missingStatusCheck, missingSharedCheck}
)

// The ids of GitHub Actions' passing runs of unit-tests and of build at the head, and of the
// commit statuses of ci/lint and of build there.
const (
	missingRunID          = 71790001
	missingSharedRunID    = 71790002
	missingStatusID       = 71791001
	missingSharedStatusID = 71791002
)

// When GitHub created the commit statuses of the head: ci/lint's after the check runs completed
// (rulesCheckRun), and build's after that, so build's failure is the newest fact of its name; both
// long after the CI lane's activation (startRulesServerOn).
const (
	missingStatusAt        = "2026-12-03T10:05:00Z"
	missingSharedFailureAt = "2026-12-03T10:10:00Z"
)

// missingChecksMap is the .dispatch/ci-checks.yaml of the repository's main: GitHub Actions is its
// CI App.
var missingChecksMap = fmt.Sprintf("app_id: %d\n", rulesActionsApp)

// missingStatus is a commit status as GitHub lists it at a head: its id, and its state in context,
// created at createdAt.
func missingStatus(id int64, context, state, createdAt string) map[string]any {
	return map[string]any{
		"id": id, "state": state, "context": context, "description": context + " " + state,
		"target_url": fmt.Sprintf("https://ci.example.com/%s/%d", rulesRepo, id),
		"created_at": createdAt, "updated_at": createdAt,
	}
}

// missingStatusWebhook is the payload of GitHub's status delivery of status, a commit status at
// head of repo, the head of the branch of pull request number: the status's own fields at the top,
// the commit, and the branch whose head it is, with the sender the harness's other deliveries name.
func missingStatusWebhook(repo, head string, number int, status map[string]any) map[string]any {
	branch, _ := rulesPullRequests(repo, head, number)
	commitURL := fmt.Sprintf("https://api.github.com/repos/%s/commits/%s", repo, head)
	return map[string]any{
		"id": status["id"], "sha": head, "name": repo, "context": status["context"], "state": status["state"],
		"description": status["description"], "target_url": status["target_url"], "avatar_url": nil,
		"created_at": status["created_at"], "updated_at": status["updated_at"],
		"commit":       map[string]any{"sha": head, "url": commitURL},
		"branches":     []any{map[string]any{"name": branch, "commit": map[string]any{"sha": head, "url": commitURL}, "protected": false}},
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// readMissing reads each check of ids from one read of each surface of issue's results answer
// (eventFedReads): `dispatch results --issue <issue> --json`, GET /api/v1/issues/{key}/results and
// GET /api/v2/issues/{key}/checks with the shared agent token, and `dispatch results --issue
// <issue>`'s text. A command that does not exit 0 or a route that does not answer 200 fails the
// test.
func (s *rulesServer) readMissing(t *testing.T, issue string, ids ...string) map[string]eventFedReads {
	t.Helper()
	asJSON := s.dispatch(t, "results", "--issue", issue, "--json")
	if asJSON.code != 0 {
		t.Fatalf("dispatch results --issue %s --json exited %d:\n%s", issue, asJSON.code, asJSON.said())
	}
	text := s.dispatch(t, "results", "--issue", issue)
	if text.code != 0 {
		t.Fatalf("dispatch results --issue %s exited %d:\n%s", issue, text.code, text.said())
	}
	v1 := s.agentRead(t, "/api/v1/issues/"+issue+"/results")
	v2 := s.agentRead(t, "/api/v2/issues/"+issue+"/checks")
	reads := make(map[string]eventFedReads, len(ids))
	for _, id := range ids {
		reads[id] = eventFedReads{
			surfaces: []eventFedSurface{
				{reader: "dispatch results --json", check: eventFedCheckIn(t, asJSON.stdout, "checks", id)},
				{reader: "GET /api/v1/issues/{key}/results", check: eventFedCheckIn(t, v1, "checks", id)},
				{reader: "GET /api/v2/issues/{key}/checks", check: eventFedCheckIn(t, v2, "items", id)},
			},
			text: text.stdout,
		}
	}
	return reads
}

// requireMissing fails the test unless every surface of reads gives check at head the ci member
// want names: the run check's ci_check names, want's state, case and derived result, a detail that
// holds each of want's words, and one and the same member on each surface; a pass_stands subject at
// head with want's answer, reason and ci case; and a text that holds the member's line. It logs what
// each surface read.
func requireMissing(t *testing.T, check missingCheck, reads eventFedReads, head string, want eventFedWant) {
	t.Helper()
	var firstCI *model.CheckCI
	for _, surface := range reads.surfaces {
		ci := surface.check.CI
		if ci == nil {
			t.Errorf("%s gives check %s no ci member, want %s (%s) at %s", surface.reader, check.id, want.state, want.ciCase, head)
			continue
		}
		t.Logf("%s: check %s (ci_check %s) at %s reads ci %s (%s), result %q: %s",
			surface.reader, check.id, check.name, ci.Commit, ci.State, ci.Case, ci.Result, ci.Detail)
		if ci.Run != check.name || ci.State != want.state || ci.Case != want.ciCase || ci.Commit != head || ci.Repo != rulesRepo || ci.Result != want.result {
			t.Errorf("%s gives check %s ci %+v, want run %s, %s (%s) at %s of %s with result %q",
				surface.reader, check.id, *ci, check.name, want.state, want.ciCase, head, rulesRepo, want.result)
		}
		for _, words := range want.detail {
			if !strings.Contains(ci.Detail, words) {
				t.Errorf("%s gives check %s the detail %q, which does not hold %q", surface.reader, check.id, ci.Detail, words)
			}
		}
		subject, found := surface.check.subject(head)
		switch {
		case !found:
			t.Errorf("%s gives check %s no pass_stands subject at %s: %+v", surface.reader, check.id, head, surface.check.PassStands.Subjects)
		case subject.Answer != want.answer || subject.Reason != want.reason || subject.CI == nil || subject.CI.Case != want.ciCase:
			t.Errorf("%s gives check %s the subject %+v at %s, want %s (%q) with ci case %s", surface.reader, check.id, subject, head, want.answer, want.reason, want.ciCase)
		}
		if firstCI == nil {
			firstCI = ci
			continue
		}
		if *ci != *firstCI {
			t.Errorf("%s gives check %s the ci member %+v, and %s gives %+v: the surfaces read one answer", surface.reader, check.id, *ci, reads.surfaces[0].reader, *firstCI)
		}
	}
	if firstCI != nil && !strings.Contains(reads.text, firstCI.Line) {
		t.Errorf("dispatch results' text does not hold check %s's pull-request line %q:\n%s", check.id, firstCI.Line, reads.text)
	}
}

// requireNoPass fails the test where a surface of reads gives check a pass at head, in its ci
// member or in its pass_stands subject there: a commit status proves no check.
func requireNoPass(t *testing.T, check missingCheck, reads eventFedReads, head string) {
	t.Helper()
	for _, surface := range reads.surfaces {
		if ci := surface.check.CI; ci != nil && ci.State == "pass" {
			t.Errorf("%s gives check %s, whose ci_check %s only a commit status carries, a pass at %s: %+v", surface.reader, check.id, check.name, head, *ci)
		}
		if subject, found := surface.check.subject(head); found && subject.Answer == "yes" {
			t.Errorf("%s gives check %s, whose ci_check %s only a commit status carries, a pass_stands yes at %s: %+v", surface.reader, check.id, check.name, head, subject)
		}
	}
}

// requireNoCIReadSince fails the test naming each CI read (rulesCIReads) among the requests the
// loopback GitHub took after its first from, and logs how many it took after them, CI reads and
// all, for step.
func requireNoCIReadSince(t *testing.T, github *rulesGitHub, from int, step string) {
	t.Helper()
	after := github.counter.Requests()[from:]
	var reads []githubtest.Request
	for _, request := range after {
		if slices.Contains(rulesCIReads, request.Kind) {
			reads = append(reads, request)
		}
	}
	t.Logf("%s: the loopback GitHub took %d requests after the setup's %d, %d of them CI reads", step, len(after), from, len(reads))
	for _, request := range reads {
		t.Errorf("%s: a process read CI at GitHub (%s): %s %s?%s", step, request.Kind, request.Method, request.Path, request.Query)
	}
}

// requireStatusesRecorded fails the test unless Dispatch's CI record holds, of head, exactly the
// status of each of statuses' contexts, with its state and its created_at; it logs each row.
func (s *rulesServer) requireStatusesRecorded(t *testing.T, head string, statuses ...map[string]any) {
	t.Helper()
	var want []string
	for _, status := range statuses {
		want = append(want, fmt.Sprintf("%v %v %v", status["context"], status["state"], status["created_at"]))
	}
	slices.Sort(want)
	rows, err := s.database.Pool.Query(t.Context(), `select context, coalesce(state, ''),
		coalesce(to_char(created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), '')
		from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 order by context`, rulesRepo, head)
	if err != nil {
		t.Fatalf("read the record's statuses of %s: %v", head, err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var context, state, created string
		if err := rows.Scan(&context, &state, &created); err != nil {
			t.Fatalf("read a status row of %s: %v", head, err)
		}
		held = append(held, context+" "+state+" "+created)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the record's statuses of %s: %v", head, err)
	}
	t.Logf("Dispatch's CI record holds the statuses of %s: %q", head, held)
	if !slices.Equal(held, want) {
		t.Fatalf("Dispatch's CI record holds the statuses %q of %s, want %q", held, head, want)
	}
}

// TestTheResultsRoutesReadAMissingCheckRunAndStatusNotKnownUntilTheyArrive: issue checks
// c-check-run (ci_check unit-tests), c-status-only (ci/lint) and c-shared-name (build), each
// required (before_merge), at the head of pull request #9. GitHub holds passing CI for that exact
// head from the start: GitHub Actions' passing runs of unit-tests and build in a completed
// pull_request suite, a passing status of ci/lint, and a failed status of build created after
// build's run completed. The count of GitHub requests starts after the setup.
//
// Before any delivery reaches Dispatch, `dispatch results --json`, GET /api/v1/issues/{key}/results
// and GET /api/v2/issues/{key}/checks each give every check unread for read_failed, saying the
// record holds no row of the head, and a pass_stands of unknown there; no process asks GitHub for
// CI. Then GitHub's deliveries of the head reach the record through the listener and the CI intake:
// each check run with the suite's workflow run and completion, then the status of ci/lint, then
// the later status of build, which the record then holds. Now c-check-run reads its run's pass;
// c-shared-name reads its check run's pass, not the newer status's failure; and c-status-only reads
// no pass, but unread for read_failed with a detail that names ci/lint and says a commit status
// proves no check. No process asks GitHub for CI after the setup, nor during the whole test.
//
// Negative controls, each a planted fault in the server with the test unchanged: a read of GitHub's
// CI where the record holds no row of the head (the CI count fails, and the unread reads); a read
// that leaves a missing check out, gives it a verdict, or drops the cause (the unread reads fail); a
// selection that lets a commit status decide a check (c-status-only's reads fail, or
// c-shared-name's).
func TestTheResultsRoutesReadAMissingCheckRunAndStatusNotKnownUntilTheyArrive(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		project    = "RCM"
		mainCommit = "7179000000000000000000000000000000000c00"
		head       = "7179000000000000000000000000000000000c09"
		number     = 9
	)
	server.github.setMain(mainCommit, missingChecksMap)
	server.project(t, project, rulesRepo)
	server.importFrom(t, project)
	var verification strings.Builder
	ids := make([]string, len(missingChecks))
	for index, check := range missingChecks {
		ids[index] = check.id
		verification.WriteString(rulesCheckBlock(check.id, fmt.Sprintf("ci_check=%q when=%q ", check.name, "before_merge"), "CI's "+check.name+" passes at the head."))
	}
	issue := server.issue(t, project, "A check whose evidence the CI record lacks reads not known", "", verification.String())
	server.openPullRequest(t, issue, rulesRepo, number, head)

	suite := rulesCountedSuite(number)
	runs := []map[string]any{
		rulesSuiteRun(missingRunID, missingRunCheck.name, "success", suite.CheckSuiteID, "2026-12-03T09:01:00Z"),
		rulesSuiteRun(missingSharedRunID, missingSharedCheck.name, "success", suite.CheckSuiteID, "2026-12-03T09:01:00Z"),
	}
	lintPass := missingStatus(missingStatusID, missingStatusCheck.name, "success", missingStatusAt)
	buildFailure := missingStatus(missingSharedStatusID, missingSharedCheck.name, "failure", missingSharedFailureAt)
	server.github.setRuns(rulesRepo, head, runs...)
	server.github.setWorkflowRuns(rulesRepo, head, suite)
	server.github.setStatuses(rulesRepo, head, buildFailure, lintPass)
	setup := len(server.github.counter.Requests())
	t.Logf("the setup: the loopback GitHub took %d requests (%s); the steps count the requests after them", setup, server.github.counter.Summary())
	if setup == 0 {
		t.Fatal("the loopback GitHub took no request during the setup, the architecture import's included, so it cannot show that it sees the server's requests")
	}

	t.Run("before any delivery, every check reads unread for read_failed because the record holds no row of the head, and GitHub is asked nothing for CI", func(t *testing.T) {
		reads := server.readMissing(t, issue, ids...)
		for _, check := range missingChecks {
			requireMissing(t, check, reads[check.id], head, eventFedWant{
				state: "unread", ciCase: "read_failed", detail: []string{"no row of the head"},
				answer: "unknown", reason: "read_failed",
			})
		}
		requireNoCIReadSince(t, server.github, setup, "before any delivery")
	})

	t.Run("once the deliveries reach the record, a check run decides its check and a commit status decides none, and GitHub is asked nothing for CI", func(t *testing.T) {
		server.serveHead(t, rulesRepo, head, number, runs...)
		for _, status := range []map[string]any{lintPass, buildFailure} {
			server.listener.postGitHubWebhook(t, "status", missingStatusWebhook(rulesRepo, head, number, status))
		}
		server.requireStatusesRecorded(t, head, lintPass, buildFailure)
		reads := server.readMissing(t, issue, ids...)
		requireMissing(t, missingRunCheck, reads[missingRunCheck.id], head, eventFedWant{
			state: "pass", ciCase: "success", result: fmt.Sprintf("ci-run:%d", missingRunID), answer: "yes",
		})
		requireMissing(t, missingSharedCheck, reads[missingSharedCheck.id], head, eventFedWant{
			state: "pass", ciCase: "success", result: fmt.Sprintf("ci-run:%d", missingSharedRunID), answer: "yes",
		})
		requireNoPass(t, missingStatusCheck, reads[missingStatusCheck.id], head)
		requireMissing(t, missingStatusCheck, reads[missingStatusCheck.id], head, eventFedWant{
			state: "unread", ciCase: "read_failed", detail: []string{missingStatusCheck.name, "a commit status proves no check"},
			answer: "unknown", reason: "read_failed",
		})
		requireNoCIReadSince(t, server.github, setup, "after the deliveries")
	})

	t.Run("GitHub was asked nothing for CI during the whole test", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}
