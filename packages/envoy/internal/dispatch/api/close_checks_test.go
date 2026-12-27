package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closeCheckRepo       = "acme/widgets"
	closeCheckNotPassing = "ISSUE_CHECKS_NOT_PASSING"
	closeCheckUnreadable = "ISSUE_CHECKS_UNREADABLE"
)

func closeCheckDocument(t *testing.T, handler http.Handler, issue, text string) {
	t.Helper()
	requireTaken(t, "upload verification.md", uploadVerification(t, handler, issue, text), http.StatusCreated)
}

func closeCheckStoredMerge(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	writePullRequestHeads(t, database, pullRequestHead{
		repo: closeCheckRepo, number: 12, state: "merged", issue: issue, mergedAt: &mergedHeadsAt,
	})
	return fmt.Sprintf("%040d", 12)
}

func closeCheckResult(t *testing.T, handler http.Handler, issue, check, verdict, commit string) {
	t.Helper()
	requireTaken(t, "record "+verdict+" of "+check, recordResult(t, handler, issue, resultBody(check, verdict, commit, nil)), http.StatusCreated)
}

func closeCheckPatch(t *testing.T, handler http.Handler, issue, status string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": status}, "alice")
}

func closeCheckRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string, names ...string) string {
	t.Helper()
	requireTaken(t, "close refusal", response, status)
	answer := decodeBody[refusalAnswer](t, response)
	if answer.Code != code {
		t.Fatalf("close refusal code = %q, want %q (body: %s)", answer.Code, code, response.Body.String())
	}
	for _, name := range names {
		if !strings.Contains(answer.Error, name) {
			t.Errorf("close refusal %q does not name %q", answer.Error, name)
		}
	}
	return answer.Error
}

func closeCheckNoChanges(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	changed, ok := decodeBody[map[string]any](t, response)["changed"].([]any)
	if !ok || len(changed) != 0 {
		t.Errorf("status change refusal = %s, want changed: []", response.Body.String())
	}
}

func closeCheckStatus(t *testing.T, database *store.Store, issue, wantStatus string, wantClosed bool) {
	t.Helper()
	var status string
	var closed bool
	if err := database.Pool.QueryRow(t.Context(), `select status, closed_at is not null from issues where key = $1`, issue).Scan(&status, &closed); err != nil {
		t.Fatalf("read %s status and closed_at: %v", issue, err)
	}
	if status != wantStatus || closed != wantClosed {
		t.Errorf("%s: status = %q, closed_at set = %t; want %q, %t", issue, status, closed, wantStatus, wantClosed)
	}
}

func closeCheckRunsServed(t *testing.T, serve http.HandlerFunc, records *listenerCIRig) (http.Handler, *store.Store, *server) {
	t.Helper()
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: serve})
	options.stagedCI = true
	if records != nil {
		options.ciRecords = records.reader
	}
	handler, database, _, served := newRegisteredTestServer(t, options)
	return handler, database, served
}

func closeGitHubCheckRuns(t *testing.T) (http.Handler, *store.Store, *checkRunsFake) {
	t.Helper()
	fake := newCheckRunsFake()
	handler, database, _ := closeCheckRunsServed(t, fake.serve, nil)
	return handler, database, fake
}

func TestACloseOfAnIssueWithNoMergedPullRequestIsTakenWhateverItsChecks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, state string }{
		{"no pull request", ""},
		{"open pull request", "open"},
		{"closed unmerged pull request", "closed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(string, string) string { return "diverged" })
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, row.name).Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			if row.state != "" {
				writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: 12, state: row.state, issue: issue})
			}
			closeCheckResult(t, handler, issue, "k1", "fail", fmt.Sprintf("%040d", 12))

			requireTaken(t, "close with no merged pull request", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			closeCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestAnIssueWithNoMergedPullRequestReadsNoCheck(t *testing.T) {
	t.Parallel()
	github := &linkedGitHub{}
	handler, database, _ := linkedRepositoriesGitHubWith(t, github, testServerOptions{stagedCI: true})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Open pull request with a CI check").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
	writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: 12, state: "open", issue: issue})

	before := len(github.requests())
	readResults(t, handler, issue)
	requests := github.requests()
	want := "GET /repos/" + closeCheckRepo + "/commits/" + fmt.Sprintf("%040d", 12) + "/check-runs"
	if !slices.Contains(requests[before:], want) {
		t.Fatalf("results asked GitHub for %v, want %s", requests[before:], want)
	}

	requireTaken(t, "close with only an open pull request", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	if got := github.requests()[len(requests):]; len(got) != 0 {
		t.Errorf("close asked GitHub for %v, want no request", got)
	}
	closeCheckStatus(t, database, issue, "done", true)
}

func TestACloseOfAMergedIssueWithNoVerificationDocumentIsTaken(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged without a Verification document").Key
	closeCheckStoredMerge(t, database, issue)

	requireTaken(t, "close without a Verification document", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestACloseIsRefusedWhileACheckHasNoPass(t *testing.T) {
	t.Parallel()
	github := &linkedGitHub{}
	handler, database := linkedRepositoriesGitHub(t, github)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with no result").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckStoredMerge(t, database, issue)

	before := len(github.requests())
	answer := closeCheckPatch(t, handler, issue, "done")
	if got := github.requests()[before:]; len(got) != 0 {
		t.Errorf("close with no recorded result and no CI check asked GitHub for %v, want no request", got)
	}
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestACloseIsRefusedWhileACheckFailsOnAnIssueWithAMergedPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with a failing check").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "fail", head)

	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)")
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 0 {
		t.Errorf("refusal appended %d issue.closed events on %s, want none", got, issue)
	}
}

func TestACloseIsTakenOnceEveryCheckPasses(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with a passing check").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", head)

	requireTaken(t, "close when the check passes at the final head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestACloseIsTakenOnceAnInapplicableCheckIsRemoved(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with a check that no longer applies").Key
	kept := ciCheckBlock("k2", ciCheckOrdinary)
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary)+"\n"+kept)
	head := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "fail", head)
	closeCheckResult(t, handler, issue, "k2", "pass", head)

	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)")
	closeCheckDocument(t, handler, issue, kept)
	requireTaken(t, "close after removing the failing check", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestALinkedMergedPullRequestInAnotherRepositoryHoldsTheClose(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged in a linked repository").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	linkPullRequests(t, handler, issue, "https://github.com/acme/gadgets/pull/5")
	writePullRequestHeads(t, database, pullRequestHead{repo: "acme/gadgets", number: 5, state: "merged", mergedAt: &mergedHeadsAt})

	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestLinkingAMergedPullRequestAndClosingInOnePatchChangesNeitherField(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Add a merged pull request and close").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	const url = "https://github.com/acme/gadgets/pull/5"
	writePullRequestHeads(t, database, pullRequestHead{repo: "acme/gadgets", number: 5, state: "merged", mergedAt: &mergedHeadsAt})

	answer := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"status": "done", "external_links": []map[string]string{{"url": url}},
	}, "alice")
	closeCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("refused patch stored %d links on %s, want none", got, issue)
	}

	linkPullRequests(t, handler, issue, url)
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestAStatusChangeDryRunCarryingTheRequestsLinkAnswersTheBasisRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Preview a close that links merged work").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	const url = "https://github.com/acme/gadgets/pull/5"
	writePullRequestHeads(t, database, pullRequestHead{repo: "acme/gadgets", number: 5, state: "merged", mergedAt: &mergedHeadsAt})
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, legionStatusChangePath(issue)},
		{http.MethodPatch, "/api/v2/issues/" + issue},
	} {
		t.Run(route.method, func(t *testing.T) {
			fields := map[string]any{"status": "done", "dry_run": true}
			requireTaken(t, "preview without the proposed link",
				dispatchRequest(t, handler, route.method, route.path, fields, "alice"), http.StatusOK)
			fields["external_links"] = []map[string]string{{"url": url}}
			refusal := dispatchRequest(t, handler, route.method, route.path, fields, "alice")
			closeCheckRefusal(t, refusal, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
			closeCheckNoChanges(t, refusal)
		})
	}
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("dry run stored %d links, want none", got)
	}

	linkPullRequests(t, handler, issue, url)
	sameBasis := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue), map[string]any{
		"status": "done", "dry_run": true, "external_links": []map[string]string{{"url": url}},
	}, "alice")
	closeCheckRefusal(t, sameBasis, http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
	closeCheckNoChanges(t, sameBasis)
}

func TestAChangedCloseBasisTakesPrecedenceOverAnUnreadableCurrentCheck(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Change a basis with an unreadable CI check").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
	head := closeCheckStoredMerge(t, database, issue)
	writePullRequestHeads(t, database, pullRequestHead{repo: "acme/gadgets", number: 5, state: "merged", mergedAt: &mergedHeadsAt})
	github.failWith(http.StatusBadGateway)
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, closeCheckUnreadable, "k1 (unknown, read_failed)")
	before := github.reads(head)
	stored := parityStored(t, database)

	for _, route := range []struct {
		name, method, path string
		dryRun             bool
	}{
		{"status change preview", http.MethodPost, legionStatusChangePath(issue), true},
		{"PATCH preview", http.MethodPatch, "/api/v2/issues/" + issue, true},
		{"PATCH write", http.MethodPatch, "/api/v2/issues/" + issue, false},
	} {
		t.Run(route.name, func(t *testing.T) {
			fields := map[string]any{"status": "done", "external_links": []map[string]string{{"url": "https://github.com/acme/gadgets/pull/5"}}}
			if route.dryRun {
				fields["dry_run"] = true
			}
			response := dispatchRequest(t, handler, route.method, route.path, fields, "alice")
			closeCheckRefusal(t, response, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
			if route.dryRun {
				closeCheckNoChanges(t, response)
			}
		})
	}
	if got := github.reads(head); got != before {
		t.Errorf("basis refusals read current CI check %d times, want none", got-before)
	}
	if got := parityStored(t, database); got != stored {
		t.Fatal("a basis refusal stored discovery or wrote an event")
	}
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("a basis refusal stored %d links, want none", got)
	}
}

func TestAStatusChangeDryRunUsesTheProposedRepositoryAndParent(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Preview a changed repository").Key
	parentAnswer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "CLOSE", "title": "Parent in a different repository", "repo": "acme/gadgets"}, "alice")
	requireTaken(t, "create prospective parent", parentAnswer, http.StatusCreated)
	parent := decodeBody[model.Issue](t, parentAnswer).Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	linkPullRequests(t, handler, issue, "https://github.com/acme/widgets/pull/5")
	writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: 5, state: "merged", mergedAt: &mergedHeadsAt})
	path := legionStatusChangePath(issue)
	requireTaken(t, "same-repository link is not a merged basis by itself", dispatchRequest(t, handler, http.MethodPost, path,
		map[string]any{"dry_run": true, "status": "done"}, "alice"), http.StatusOK)

	for field, value := range map[string]string{"repo": "acme/gadgets", "parent": parent} {
		t.Run(field, func(t *testing.T) {
			fields := map[string]any{"status": "done", field: value}
			real := dispatchRequest(t, handler, http.MethodPost, path, fields, "alice")
			closeCheckRefusal(t, real, http.StatusBadRequest, "STATUS_CHANGE_INPUT", "require dry_run")
			fields["dry_run"] = true
			preview := dispatchRequest(t, handler, http.MethodPost, path, fields, "alice")
			closeCheckRefusal(t, preview, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
			closeCheckNoChanges(t, preview)
		})
	}
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `select count(*) from issues where key = $1 and repo is null and parent_key is null`, issue); got != 1 {
		t.Fatalf("the dry runs changed the issue's repository or parent")
	}
}

func TestLinkingAMergedPullRequestWithoutVerificationCanCloseInOnePatch(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Link a merge without Verification").Key
	writePullRequestHeads(t, database, pullRequestHead{repo: "acme/gadgets", number: 5, state: "merged", mergedAt: &mergedHeadsAt})
	answer := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"status": "done", "external_links": []map[string]string{{"url": "https://github.com/acme/gadgets/pull/5"}},
	}, "alice")
	requireTaken(t, "close without Verification", answer, http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
	if got := countRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 1 {
		t.Fatalf("successful patch stored %d links, want one", got)
	}
}

func TestEveryCloseRouteMeetsTheChecks(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	number := 11
	for _, credential := range []string{legionBrowserSignIn, legionDaemonToken} {
		t.Run(credential, func(t *testing.T) {
			as := rig.credential(t, credential)
			for _, route := range childStatusRoutes {
				t.Run(route.name, func(t *testing.T) {
					issue := rig.issue(t, nil, "", "in_progress")
					closeCheckDocument(t, rig.handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
					number++
					writePullRequestHeads(t, rig.database, pullRequestHead{
						repo: closeCheckRepo, number: number, state: "merged", issue: issue, mergedAt: &mergedHeadsAt,
					})

					answer := route.write(t, rig, as, issue, "done", false)
					closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
					if route.cascade {
						closeCheckNoChanges(t, answer)
					}
					closeCheckStatus(t, rig.database, issue, "in_progress", false)
				})
			}
		})
	}
}

func TestAStatusChangeDryRunAnswersTheChecksRefusal(t *testing.T) {
	t.Parallel()
	closeChecksOfChildren(t, true)
}

func TestIncludeChildrenStopsAtTheChildWhoseChecksDoNotPass(t *testing.T) {
	t.Parallel()
	closeChecksOfChildren(t, false)
}

func closeChecksOfChildren(t *testing.T, dryRun bool) {
	t.Helper()
	rig := newLegionStatusRig(t)
	parent := rig.issue(t, nil, "", "in_progress")
	sibling := rig.issue(t, nil, parent, "todo")
	child := rig.issue(t, nil, parent, "todo")
	grandchild := rig.issue(t, nil, child, "todo")
	closeCheckDocument(t, rig.handler, child, ciCheckBlock("k1", ciCheckOrdinary))

	preview := rig.asPerson(t, http.MethodPost, legionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true, "dry_run": true,
	})
	requireTaken(t, "preview the close before learning the merge", preview, http.StatusOK)
	want := []string{grandchild + " done under " + child, sibling + " done under " + parent,
		child + " done under " + parent, parent + " done under "}
	if got := changedOf(t, preview); !slices.Equal(got, want) {
		t.Fatalf("planned steps = %v, want %v", got, want)
	}

	closeCheckStoredMerge(t, rig.database, child)
	before := childStatusSnapshotOf(t, rig, parent, sibling, child, grandchild)

	answer := rig.asPerson(t, http.MethodPost, legionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true, "dry_run": dryRun,
	})
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)", "dispatch results --issue "+child)
	closeCheckNoChanges(t, answer)
	requireChildStatusUnchanged(t, rig, before, parent, sibling, child, grandchild)
}

func TestAReopenIsNotJudgedByTheChecks(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Done before Dispatch learned the merge").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckResult(t, handler, issue, "k1", "fail", fmt.Sprintf("%040d", 12))
	requireTaken(t, "close before Dispatch stores a merge", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStoredMerge(t, database, issue)

	requireTaken(t, "reopen despite a failing check", closeCheckPatch(t, handler, issue, "backlog"), http.StatusOK)
	closeCheckStatus(t, database, issue, "backlog", false)
}

func TestARepeatedCloseOfAnAlreadyClosedIssueReadsNoChecks(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Closed before the merge and pending job were known").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
	requireTaken(t, "close before learning the merge or check", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	head := closeCheckStoredMerge(t, database, issue)
	github.set(head, pendingRun(12, ciCheckRun, "in_progress"))

	before := github.allReads()
	answer := closeCheckPatch(t, handler, issue, "done")
	if got := github.allReads() - before; got != 0 {
		t.Errorf("repeat close read %d GitHub check-run pages, want none", got)
	}
	beforeHead := github.reads(head)
	check := checkOf(t, readResults(t, handler, issue), "k1")
	if github.reads(head) == beforeHead {
		t.Fatalf("control: results did not ask GitHub for check runs at %s", head)
	}
	assertCI(t, check, ciCheckRun, model.CIStateNoResult, "not_completed", ciUnconcludedLineOf("k1", ciCheckRun, "not_completed"))

	closeCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSED")
	closeCheckStatus(t, database, issue, "done", true)
	if got := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 1 {
		t.Errorf("issue.closed events on %s = %d, want only the initial close", issue, got)
	}
}

func TestTheOutageEndClosesAnIssueWithNoChecks(t *testing.T) {
	t.Parallel()
	rig := newOutageRig(t)
	join := rig.send(t, "close-check-join", outageJoin(1, 11, "A/x", "launch refused: no pod"))
	requireTaken(t, "join outage", join, http.StatusOK)
	issue := decodeBody[legionOutageRecord](t, join).Issue
	closeCheckStoredMerge(t, rig.database, issue)

	end := rig.send(t, "close-check-end", map[string]any{"action": "end", "item": 1, "effect": 12})
	requireTaken(t, "end outage", end, http.StatusOK)
	if ended := decodeBody[legionOutageRecord](t, end); !ended.Ended || ended.Issue != issue {
		t.Errorf("end outage = %+v, want ended on %s", ended, issue)
	}
	closeCheckStatus(t, rig.database, issue, "done", true)
}

func TestACloseIsRefusedWhileACICheckCannotBeRead(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with an unreadable CI check").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
	head := closeCheckStoredMerge(t, database, issue)
	github.failWith(http.StatusBadGateway)

	before := github.reads(head)
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, closeCheckUnreadable,
		"k1 (unknown, read_failed)", "Retry the close", "dispatch results --issue "+issue, "remove from its Verification document")
	if github.reads(head) == before {
		t.Errorf("close did not ask GitHub for check runs at %s", head)
	}
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestACloseWithAnUnreadableAndAFailingCheckIsRefused409(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with unreadable and failing checks").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept)+"\n"+ciCheckBlock("k2", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k2", "fail", head)
	github.failWith(http.StatusBadGateway)

	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing,
		"k1 (unknown, read_failed)", "k2 (no, fail)")
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestACloseUsesTheCommonReasonOfACIChecksUnpassedHeads(t *testing.T) {
	t.Parallel()
	unreadHead, otherHead := fmt.Sprintf("%040d", 13), fmt.Sprintf("%040d", 14)
	for _, row := range []struct {
		name, otherAnswer, otherReason, detail, code string
		status                                       int
	}{
		{"both reads fail", "unknown", "read_failed", "k1 (unknown, read_failed)", closeCheckUnreadable, http.StatusServiceUnavailable},
		{"one read fails and the other reports failure", "no", "fail", "k1 (no)", closeCheckNotPassing, http.StatusConflict},
	} {
		t.Run(row.name, func(t *testing.T) {
			unread, other := newCheckRunsFake(), newCheckRunsFake()
			unread.failWith(http.StatusBadGateway)
			var records *listenerCIRig
			if row.otherReason == "read_failed" {
				other.failWith(http.StatusBadGateway)
			} else {
				failed := completedRun(14, ciCheckRun, "failure")
				other.set(otherHead, failed)
				records = newListenerCIRig(t)
				deliverListenerCIRuns(t, records, closeCheckRepo, 14, otherHead, []map[string]any{failed})
			}
			handler, database, _ := closeCheckRunsServed(t,
				func(w http.ResponseWriter, r *http.Request) {
					switch r.PathValue("sha") {
					case unreadHead:
						unread.serve(w, r)
					case otherHead:
						other.serve(w, r)
					default:
						http.NotFound(w, r)
					}
				}, records)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, row.name).Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			closeCheckStoredMerge(t, database, issue)
			writePullRequestHeads(t, database,
				pullRequestHead{repo: closeCheckRepo, number: 13, state: "open", issue: issue},
				pullRequestHead{repo: closeCheckRepo, number: 14, state: "open", issue: issue},
			)

			stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands
			if stands.Answer != row.otherAnswer || stands.Reason != "" || len(stands.Subjects) != 2 {
				t.Fatalf("k1 stands %+v, want %s with two subjects and no aggregate reason", stands, row.otherAnswer)
			}
			for _, want := range []struct{ head, answer, reason string }{
				{unreadHead, "unknown", "read_failed"},
				{otherHead, row.otherAnswer, row.otherReason},
			} {
				if !slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
					return subject.Basis.Commit == want.head && subject.Answer == want.answer && subject.Reason == want.reason
				}) {
					t.Fatalf("k1's subjects %+v do not include %s (%s, %s)", stands.Subjects, want.head, want.answer, want.reason)
				}
			}

			message := closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), row.status, row.code, row.detail)
			if row.status == http.StatusConflict && strings.Contains(message, "k1 (no,") {
				t.Errorf("close refusal %q gives k1 a reason its two subjects do not share", message)
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestTheChecksRefusalNamesEachCheckAndTheCommand(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, attributes, code, state string
		status                        int
	}{
		{"409", ciCheckOrdinary, closeCheckNotPassing, "no, no_result", http.StatusConflict},
		{"503", ciCheckKept, closeCheckUnreadable, "unknown, read_failed", http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, github := closeGitHubCheckRuns(t)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with twelve unpassed checks").Key
			var doc strings.Builder
			order := []string{"k4", "k12", "k2", "k5", "k1", "k7", "k8", "k10", "k3", "k6", "k9", "k11"}
			for _, check := range order {
				doc.WriteString(ciCheckBlock(check, row.attributes))
				doc.WriteByte('\n')
			}
			closeCheckDocument(t, handler, issue, doc.String())
			closeCheckStoredMerge(t, database, issue)
			if row.status == http.StatusServiceUnavailable {
				github.failWith(http.StatusBadGateway)
			}

			message := closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), row.status, row.code,
				"and 2 more", "dispatch results --issue "+issue, "remove from its Verification document")
			if row.status == http.StatusServiceUnavailable && !strings.Contains(message, "Retry the close") {
				t.Errorf("503 refusal %q omits the retry instruction", message)
			}
			previous := -1
			for _, check := range order[:10] {
				name := check + " (" + row.state + ")"
				pos := strings.Index(message, name)
				if pos <= previous {
					t.Errorf("refusal %q does not name %s in document order", message, name)
					continue
				}
				previous = pos
			}
			for _, check := range order[10:] {
				if strings.Contains(message, check+" (") {
					t.Errorf("refusal %q names %s beyond the ten-check limit", message, check)
				}
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestAnAfterMergeCheckWithNoPassHoldsTheClose(t *testing.T) {
	t.Parallel()
	head := fmt.Sprintf("%040d", 12)
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(base, commit string) string {
		if base == "main" && commit == head {
			return "behind"
		}
		return "diverged"
	})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with an after-merge check").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, head, issue, "main", head)

	stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands
	if stands.Answer != "no" || stands.Reason != "no_result" || len(stands.Subjects) != 0 {
		t.Fatalf("k9 stands %+v, want no for no_result and no subjects", stands)
	}

	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k9 (no, no_result)")
	closeCheckResult(t, handler, issue, "k9", "pass", head)
	requireTaken(t, "close after the after-merge pass", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestAnUnreadableAfterMergeComparisonHoldsTheClose(t *testing.T) {
	t.Parallel()
	const merge = "1111111111111111111111111111111111111111"
	const descendant = "2222222222222222222222222222222222222222"
	var failedComparisons atomic.Int32
	handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			switch {
			case base == descendant && head == merge:
				failedComparisons.Add(1)
				return http.StatusBadGateway, "Bad Gateway"
			case base == "main" && (head == merge || head == descendant):
				return http.StatusOK, "behind"
			default:
				return http.StatusOK, "diverged"
			}
		})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "After-merge pass whose ancestry cannot be read").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merge, issue, "main", merge)
	pass := recordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)

	before := failedComparisons.Load()
	answer := closeCheckPatch(t, handler, issue, "done")
	if failedComparisons.Load() == before {
		t.Errorf("close did not ask GitHub whether %s contains %s", descendant, merge)
	}
	closeCheckRefusal(t, answer, http.StatusServiceUnavailable, closeCheckUnreadable, "k9 (unknown, read_failed)")
	check := readAfterMerge(t, handler, issue)["k9"]
	commit := check.result(t, pass).CommitStands
	if commit.Answer != "unknown" || commit.Reason != "read_failed" {
		t.Errorf("the descendant's stored pass stands %+v, want unknown for read_failed", commit)
	}
	wantStands(t, "pass whose ancestry read failed", check.PassStands, "unknown", "not_placed", []string{pass}, descendant)
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestACloseCanLearnBranchMembershipAndFinish(t *testing.T) {
	t.Parallel()
	const merge = "1111111111111111111111111111111111111111"
	const descendant = "2222222222222222222222222222222222222222"
	var branchReads atomic.Int32
	handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == "main" && head == descendant {
				branchReads.Add(1)
				return http.StatusOK, "behind"
			}
			if base == descendant && head == merge {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Close can learn that the branch carries a pass").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merge, issue, "main", merge)
	recordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
	if _, err := database.Pool.Exec(context.Background(),
		`delete from branch_commits where repo = $1 and branch = 'main' and sha = $2`, closeCheckRepo, descendant); err != nil {
		t.Fatal(err)
	}
	before := branchReads.Load()
	requireTaken(t, "close learns a new branch answer", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	if got := branchReads.Load() - before; got != 1 {
		t.Errorf("close read new branch membership %d times, want one", got)
	}
	if got := countRows(t, database, `select count(*) from branch_commits
		where repo = $1 and branch = 'main' and sha = $2 and on_branch`, closeCheckRepo, descendant); got != 1 {
		t.Errorf("close stored %d branch answers, want one positive answer", got)
	}
	closeCheckStatus(t, database, issue, "done", true)
}

func TestACloseRechecksAChangedStoredBranchAnswer(t *testing.T) {
	t.Parallel()
	const merge = "1111111111111111111111111111111111111111"
	const descendant = "2222222222222222222222222222222222222222"
	const later = "3333333333333333333333333333333333333333"
	github := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if ((base == descendant || base == later) && head == merge) ||
				(base == "main" && (head == merge || head == descendant)) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	settlement := &afterCloseSettlementDocs{}
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, documents)
		settlement.API = documents
		return settlement
	}, func(input *DepsInput) {
		input.App, input.GitHubAPIBase = github.app, github.githubAPIBase
	})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Close using stored branch membership").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merge, issue, "main", merge)
	recordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
	recordAfterMerge(t, handler, issue, "k9", "tester", "fail", later)
	if got := readAfterMerge(t, handler, issue)["k9"].PassStands.Answer; got != "yes" {
		t.Fatalf("before changing branch membership the check stands %s, want yes", got)
	}

	settlement.after = func() {
		tag, err := database.Pool.Exec(context.Background(), `
			update branch_commits set on_branch = true, checked_at = now()
			where repo = $1 and branch = 'main' and sha = $2 and not on_branch
		`, closeCheckRepo, later)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change branch membership: updated %d rows, error %v", tag.RowsAffected(), err)
		}
	}
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k9")
	if got := readAfterMerge(t, handler, issue)["k9"].PassStands.Answer; got != "no" {
		t.Fatalf("after main advanced the check stands %s, want no", got)
	}
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestACloseDoesNotUseAPassSupersededByAConcurrentFail(t *testing.T) {
	t.Parallel()
	github := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	settlement := &afterCloseSettlementDocs{}
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, documents)
		settlement.API = documents
		return settlement
	}, func(input *DepsInput) {
		input.App, input.GitHubAPIBase = github.app, github.githubAPIBase
	})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A result committed while the close is in flight").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", head)
	if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != "yes" {
		t.Fatalf("before the competing result, k1 stands %+v, want yes", stands)
	}

	wroteFail := false
	settlement.after = func() {
		closeCheckResult(t, handler, issue, "k1", "fail", head)
		wroteFail = true
	}
	answer := closeCheckPatch(t, handler, issue, "done")
	if !wroteFail {
		t.Fatal("the close did not reach the settlement boundary before the owner lock")
	}
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (unknown, pass_and_fail)")
	stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands
	if stands.Answer != "unknown" || stands.Reason != "pass_and_fail" || len(stands.Subjects) != 1 ||
		stands.Subjects[0].Basis.Commit != head {
		t.Errorf("after the competing result, k1 stands %+v, want unknown for pass_and_fail at %s", stands, head)
	}
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestCloseRechecksResultChangedWhileReadingGitHub(t *testing.T) {
	t.Parallel()
	fake := newCheckRunsFake()
	entered, release := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	handler, database, served := closeCheckRunsServed(t,
		func(w http.ResponseWriter, r *http.Request) {
			if armed.CompareAndSwap(true, false) {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			fake.serve(w, r)
		}, nil)
	holdCIReadBounds(t, served)
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()

	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Result changes during the GitHub read").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("job", ciCheckKept)+"\n"+ciCheckBlock("manual", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, database, issue)
	fake.set(head, completedRun(91, ciCheckRun, "success"))
	closeCheckResult(t, handler, issue, "manual", "pass", head)
	initial := readResults(t, handler, issue)
	for _, id := range []string{"job", "manual"} {
		if check := checkOf(t, initial, id); check.PassStands.Answer != "yes" {
			t.Fatalf("initial result of %s = %+v, want yes", id, check.PassStands)
		}
	}

	ctx := testwait.Context(t)
	armed.Store(true)
	closes := startJSONRequest(t, ctx, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
	select {
	case <-entered:
	case response := <-closes:
		t.Fatalf("close did not reach GitHub: %d %s", response.Code, response.Body.String())
	case <-ctx.Done():
		t.Fatal("close did not reach the held GitHub read")
	}

	closeCheckResult(t, handler, issue, "manual", "fail", head)
	stands := checkOf(t, readResults(t, handler, issue), "manual").PassStands
	if stands.Answer != "unknown" || stands.Reason != "pass_and_fail" {
		t.Fatalf("manual check while the close is in flight = %+v, want unknown for pass_and_fail", stands)
	}
	closeCheckStatus(t, database, issue, "triage", false)
	resume()

	answer := testwait.Receive(t, "the close to answer after its GitHub read was released", closes)
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "manual (unknown, pass_and_fail)")
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestACloseWhoseInputsChangeOnEveryAttemptAnswers503(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
	settlement := &closeCheckBeforeSettlementDocs{API: served.deps.Docs}
	served.deps.Docs = settlement
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Replayed close with moving inputs").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
	fake.answers(openPullAt(91, issue))
	forgetCommitPullReads(t, served)
	attempts := 0
	settlement.before = func(key string) {
		if key == issue {
			attempts++
			closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
		}
	}
	close := keyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
	const key = "retry-close-after-changing-checks"
	answer := close(key)
	closeCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
	if attempts != 3 {
		t.Errorf("close started %d attempts with changing inputs, want three", attempts)
	}
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, closeCheckRepo, issue); got != 1 {
		t.Fatalf("refused close stored %d discovered heads, want one", got)
	}
	settlement.before = func(string) {}
	requireTaken(t, "retry after the checks stop changing", close(key), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestAStatusChangeDryRunStoresNoHeadItDiscovers(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Close discovers a new head").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
	fake.answers(openPullAt(91, issue))
	forgetCommitPullReads(t, served)
	before := fake.asks(closeCheckRepo)
	if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, closeCheckRepo); got != 0 {
		t.Fatalf("the new head was already stored before the close")
	}
	stored := parityStored(t, database)
	preview := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue),
		map[string]any{"status": "done", "dry_run": true}, "alice")
	requireTaken(t, "dry run sees the new head without storing it", preview, http.StatusOK)
	if got := fake.asks(closeCheckRepo) - before; got != 1 {
		t.Errorf("dry run requested the commit's pull requests %d times, want one", got)
	}
	if got := parityStored(t, database); got != stored {
		t.Fatalf("dry run stored discovery or appended an event:\n%s\nwant unchanged:\n%s", got, stored)
	}
	closeCheckStatus(t, database, issue, "triage", false)

	before = fake.asks(closeCheckRepo)

	requireTaken(t, "close after learning new pull request head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	if got := fake.asks(closeCheckRepo) - before; got != 1 {
		t.Errorf("close requested the commit's pull requests %d times, want one", got)
	}
	if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, closeCheckRepo, issue); got != 1 {
		t.Errorf("close stored %d new heads attributed to %s, want one", got, issue)
	}
	closeCheckStatus(t, database, issue, "done", true)
}

type closeCheckBeforeSettlementDocs struct {
	docs.API
	before func(string)
}

func (d closeCheckBeforeSettlementDocs) SettleIssueDocuments(ctx context.Context, issue string) error {
	d.before(issue)
	return d.API.SettleIssueDocuments(ctx, issue)
}

func TestACascadeRereadsVerificationAfterSettlingAPendingBrowserEdit(t *testing.T) {
	t.Parallel()
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.settle, options.browserPeers = time.Hour, true
	rig := newLegionStatusRigOn(t, options)
	documents := rig.deps.Docs.(*docs.Service)
	parent := rig.issue(t, []string{repoLabelPrefix + closeCheckRepo}, "", "in_progress")
	sibling := rig.issue(t, nil, parent, "todo")
	child := rig.issue(t, nil, parent, "todo")
	grandchild := rig.issue(t, nil, child, "todo")

	initial := ciCheckBlock("k1", ciCheckOrdinary)
	closeCheckDocument(t, rig.handler, child, initial)
	head := closeCheckStoredMerge(t, rig.database, child)
	closeCheckResult(t, rig.handler, child, "k1", "pass", head)
	settleIssue(t, documents, child)
	read := readResults(t, rig.handler, child)
	if stands := checkOf(t, read, "k1").PassStands; stands.Answer != "yes" {
		t.Fatalf("before the browser edit, k1 stands %+v, want yes", stands)
	}
	artifact := read.VerificationArtifactID
	versions := documentVersions(t, rig.handler, artifact)
	if len(versions) == 0 {
		t.Fatal("the original Verification document has no saved version")
	}
	before := versions[len(versions)-1].Number

	preview := rig.asPerson(t, http.MethodPost, legionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true, "dry_run": true,
	})
	requireTaken(t, "preview the cascade against the saved Verification version", preview, http.StatusOK)
	want := []string{grandchild + " done under " + child, sibling + " done under " + parent,
		child + " done under " + parent, parent + " done under "}
	if got := changedOf(t, preview); !slices.Equal(got, want) {
		t.Fatalf("planned steps = %v, want %v", got, want)
	}
	inject := sync.OnceFunc(func() {
		writeBrowserDocument(t, documents, artifact, initial+"\n"+ciCheckBlock("k2", ciCheckOrdinary))
		if got := len(documentVersions(t, rig.handler, artifact)); got != len(versions) {
			t.Fatalf("before settlement, Verification has %d saved versions, want %d", got, len(versions))
		}
	})
	rig.served.deps.Docs = closeCheckBeforeSettlementDocs{API: documents, before: func(key string) {
		if key == child {
			inject()
		}
	}}

	const requestKey = "close-with-browser-edit"
	answer := keyedRequest(t, rig.handler, http.MethodPost, legionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true,
	}, "alice", requestKey)
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k2 (no, no_result)", "dispatch results --issue "+child)
	closeCheckNoChanges(t, answer)
	if got := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, requestKey); got != 0 {
		t.Errorf("refused close marked %d keys committed after saving the document, want none", got)
	}
	closeCheckStatus(t, rig.database, parent, "in_progress", false)
	for _, key := range []string{sibling, child, grandchild} {
		closeCheckStatus(t, rig.database, key, "todo", false)
	}

	var number int
	var saved string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifact).Scan(&number, &saved); err != nil {
		t.Fatalf("read the latest saved Verification version: %v", err)
	}
	if number != before+1 || !strings.Contains(saved, "#k2") {
		t.Errorf("latest Verification version = %d, %q; want version %d containing new check k2", number, saved, before+1)
	}
}

func TestTheCloseReadsEachCheckAtItsComparedHead(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged and open pull requests on distinct branches").Key
	const partBranch = "legion/X-a"
	closeCheckDocument(t, handler, issue, ciCheckBlock("k6", `branches="`+partBranch+`"`)+"\n"+ciCheckBlock("k1", ciCheckOrdinary))
	mergedHead := closeCheckStoredMerge(t, database, issue)
	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set head_ref = $1 where repo = $2 and number = 12`, partBranch, closeCheckRepo); err != nil {
		t.Fatalf("set the merged pull request's source branch: %v", err)
	}
	writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: 13, state: "open", issue: issue})
	closeCheckResult(t, handler, issue, "k6", "pass", mergedHead)

	message := closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
	if strings.Contains(message, "k6 (") {
		t.Errorf("close refusal %q names k6, which passes at the final head of the branch it names", message)
	}
	closeCheckResult(t, handler, issue, "k1", "pass", fmt.Sprintf("%040d", 13))
	requireTaken(t, "close with each check passed at its compared head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestACloseRequiresDurableHeadExclusions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stored", "store fails", "held claim", "unrelated held claim",
		"absent stored", "absent store fails", "absent held claim", "absent empty answer"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			absent := strings.HasPrefix(mode, "absent ")
			storeFails := strings.HasSuffix(mode, "store fails")
			handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Close needs a durable exclusion").Key
			other := createOutcomeIssue(t, handler, "CLOSE", "Another issue owns the discovered head")
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			merged := closeCheckStoredMerge(t, database, issue)
			closeCheckResult(t, handler, issue, "k1", "pass", merged)
			closeCheckResult(t, handler, issue, "k1", "fail", headCommit)
			state := "open"
			if mode == "unrelated held claim" {
				state = "closed"
			}
			if !absent {
				writeHead(t, database, closeCheckRepo, 91, headCommit, state, "")
				if _, err := database.Pool.Exec(t.Context(), `
					update pull_request_heads set attribution_complete = false, event_at = null where repo = $1 and number = 91
				`, closeCheckRepo); err != nil {
					t.Fatal(err)
				}
			}
			fake.answers(func(repo, sha string) string {
				if mode == "absent empty answer" {
					return "[]"
				}
				return strings.Replace(openPullAt(91, other)(repo, sha), `"state":"open"`, `"state":"`+state+`"`, 1)
			})
			forgetCommitPullReads(t, served)
			if storeFails {
				refuseHeadWrites(t, database, 91)
			}

			if strings.HasSuffix(mode, "held claim") {
				entered, release := make(chan struct{}), make(chan struct{})
				resume := sync.OnceFunc(func() { close(release) })
				defer resume()
				var armed atomic.Bool
				armed.Store(true)
				served.resultsClaimed = func(ctx context.Context, repo, sha string) {
					if repo == closeCheckRepo && sha == headCommit && armed.CompareAndSwap(true, false) {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
						}
					}
				}
				ctx := testwait.Context(t)
				leader := startJSONRequest(t, ctx, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
				select {
				case <-entered:
				case response := <-leader:
					t.Fatalf("leader did not hold the fetch: %d %s", response.Code, response.Body.String())
				case <-ctx.Done():
					t.Fatal("leader did not reach the held fetch")
				}
				defer func() {
					resume()
					requireTaken(t, "finish the other request's fetch", testwait.Receive(t, "the held results request", leader), http.StatusOK)
				}()
			}

			if storeFails || mode == "held claim" || mode == "absent held claim" {
				stored := parityStored(t, database)
				preview := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue),
					map[string]any{"status": "done", "dry_run": true}, "alice")
				requireTaken(t, "preview with a request-local exclusion", preview, http.StatusOK)
				if got := parityStored(t, database); got != stored {
					t.Fatalf("preview changed storage:\n%s\nwant:\n%s", got, stored)
				}
				closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"),
					http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
				closeCheckStatus(t, database, issue, "triage", false)
				wantStored := int64(1)
				if absent {
					wantStored = 0
				}
				if got := countRows(t, database, `
					select count(*) from pull_request_heads
					where repo = $1 and number = 91 and not attribution_complete and issue_key is null
				`, closeCheckRepo); got != wantStored {
					t.Fatalf("stored unresolved heads = %d, want %d", got, wantStored)
				}
				return
			}

			requireTaken(t, "first close with an unchanged durable predicate", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			closeCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestACloseRechecksAnExcludedHead(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", changed), func(t *testing.T) {
			t.Parallel()
			handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Excluded head changes during close").Key
			other := createOutcomeIssue(t, handler, "CLOSE", "Another issue owns the head")
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			merged := closeCheckStoredMerge(t, database, issue)
			closeCheckResult(t, handler, issue, "k1", "pass", merged)
			closeCheckResult(t, handler, issue, "k1", "fail", headCommit)
			writeHead(t, database, closeCheckRepo, 91, headCommit, "open", "")
			fake.answers(openPullAt(91, other))
			forgetCommitPullReads(t, served)
			settlement := &afterCloseSettlementDocs{API: served.deps.Docs}
			served.deps.Docs = settlement
			settlement.after = func() {
				if !changed {
					return
				}
				if _, err := database.Pool.Exec(t.Context(), `
					update pull_request_heads set attribution_complete = false, issue_key = null
					where repo = $1 and number = 91
				`, closeCheckRepo); err != nil {
					t.Fatal(err)
				}
				fake.answers(func(string, string) string { return "[]" })
				forgetCommitPullReads(t, served)
			}

			answer := closeCheckPatch(t, handler, issue, "done")
			if changed {
				closeCheckRefusal(t, answer, http.StatusServiceUnavailable, closeCheckUnreadable, "k1")
				closeCheckStatus(t, database, issue, "triage", false)
				return
			}
			requireTaken(t, "first close after storing the exclusion", answer, http.StatusOK)
			closeCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestACloseRechecksLandingSelection(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		side        = "1111111111111111111111111111111111111111"
		oldHead     = "2222222222222222222222222222222222222222"
		oldMerge    = "3333333333333333333333333333333333333333"
		newHead     = "4444444444444444444444444444444444444444"
		newMerge    = "5555555555555555555555555555555555555555"
	)
	for _, when := range []string{"after_merge", "default_branch"} {
		for _, change := range []string{"stable", "new required landing", "unrelated landings"} {
			t.Run(when+"/"+change, func(t *testing.T) {
				t.Parallel()
				handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
					func(base, head string) (int, string) {
						if base == "main" && (head == oldMerge || head == newMerge) ||
							head == side && (base == oldHead || base == oldMerge || base == newHead && change == "new required landing") {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					})
				issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Close follows the selected landing").Key
				closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="`+when+`"`))
				writeKnownMergeOnBase(t, database, closeCheckRepo, 70, side, issue, integration, side)
				writeKnownBranchLanding(t, database, 5, integration, "main", oldHead, oldMerge)
				closeCheckResult(t, handler, issue, "k9", "pass", oldMerge)
				if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "yes" {
					t.Fatalf("before settlement k9 stands %+v, want yes", stands)
				}
				landings := 0
				served.deps.Docs = closeCheckBeforeSettlementDocs{API: served.deps.Docs, before: func(key string) {
					if key != issue || change == "stable" || change == "new required landing" && landings != 0 {
						return
					}
					landings++
					writeKnownBranchLanding(t, database, 100+landings, integration, "main", newHead, newMerge)
					if _, err := database.Pool.Exec(t.Context(), `
						update pull_request_heads set merged_at = merged_at + interval '1 hour'
						where repo = $1 and number = $2
					`, closeCheckRepo, 100+landings); err != nil {
						t.Fatal(err)
					}
				}}

				answer := closeCheckPatch(t, handler, issue, "done")
				if change == "new required landing" {
					closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k9 (no, no_result)")
					closeCheckStatus(t, database, issue, "triage", false)
					if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "no" {
						t.Fatalf("fresh comparison stands %+v, want no after the required landing", stands)
					}
					return
				}
				requireTaken(t, "first close with the same selected landing", answer, http.StatusOK)
				closeCheckStatus(t, database, issue, "done", true)
				if change == "unrelated landings" && landings == 0 {
					t.Fatal("the close did not reach the concurrent unrelated landing")
				}
			})
		}
	}
}

func TestACloseFinishesBesideUnrelatedLandingsAndRetriesAfterOneInEachAttempt(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		side        = "1111111111111111111111111111111111111111"
		oldHead     = "2222222222222222222222222222222222222222"
		oldMerge    = "3333333333333333333333333333333333333333"
	)
	landingHead := func(n int) string { return fmt.Sprintf("8%039x", n) }
	landingMerge := func(n int) string { return fmt.Sprintf("9%039x", n) }
	rows := []struct {
		name           string
		landings       int
		preSeed        bool
		older          bool
		permit503      bool
		wantLanded     int
		wantCached     int
		wantNoAncestry bool
	}{
		{name: "side-branch landing"},
		{name: "one uncached unrelated landing", landings: 1, wantLanded: 1, wantCached: 1},
		{name: "two distinct uncached unrelated landings", landings: 2, wantLanded: 2, wantCached: 2},
		{name: "cached unrelated landing each attempt", landings: 3, preSeed: true, wantLanded: 1},
		{name: "landing needing no ancestry each attempt", landings: 3, older: true, wantLanded: 1, wantNoAncestry: true},
		{name: "three distinct uncached unrelated landings then retry", landings: 3, permit503: true, wantLanded: 3},
	}
	for _, when := range []string{"after_merge", "default_branch"} {
		for _, row := range rows {
			t.Run(when+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
					func(base, head string) (int, string) {
						if base == "main" && (head == oldMerge || strings.HasPrefix(head, "9")) ||
							head == side && (base == oldHead || base == oldMerge) {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					})
				issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Close beside concurrent landings").Key
				closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="`+when+`"`))
				writeKnownMergeOnBase(t, database, closeCheckRepo, 70, side, issue, integration, side)
				writeKnownBranchLanding(t, database, 5, integration, "main", oldHead, oldMerge)
				closeCheckResult(t, handler, issue, "k9", "pass", oldMerge)
				if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "yes" {
					t.Fatalf("before settlement k9 stands %+v, want yes", stands)
				}
				if row.preSeed {
					for n := 1; n <= row.landings; n++ {
						seedExec(t, database, "pre-store unrelated landing ancestry", `
							insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
							values ($1, $2, $3, false, now())
						`, closeCheckRepo, landingHead(n), side)
					}
				}
				landings := 0
				served.deps.Docs = closeCheckBeforeSettlementDocs{API: served.deps.Docs, before: func(key string) {
					if key != issue || landings >= row.landings {
						return
					}
					landings++
					writeKnownBranchLanding(t, database, 100+landings, integration, "main", landingHead(landings), landingMerge(landings))
					statement := `update pull_request_heads set merged_at = merged_at + make_interval(hours => $3) where repo = $1 and number = $2`
					if row.older {
						statement = `update pull_request_heads set merged_at = merged_at - make_interval(hours => $3) where repo = $1 and number = $2`
					}
					if _, err := database.Pool.Exec(t.Context(), statement, closeCheckRepo, 100+landings, landings); err != nil {
						t.Fatal(err)
					}
				}}

				send := keyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
				const requestKey = "close-beside-unrelated-landings"
				answer := send(requestKey)
				if row.permit503 {
					if answer.Code == http.StatusServiceUnavailable {
						closeCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
						closeCheckStatus(t, database, issue, "triage", false)
						if landings != row.wantLanded {
							t.Fatalf("close stored %d unrelated landings before 503, want %d", landings, row.wantLanded)
						}
						requireTaken(t, "retry after distinct unrelated landings stop", send(requestKey), http.StatusOK)
						closeCheckStatus(t, database, issue, "done", true)
					} else {
						requireTaken(t, "first close beside distinct unrelated landings", answer, http.StatusOK)
						closeCheckStatus(t, database, issue, "done", true)
						if landings == 0 {
							t.Fatal("the close did not reach the concurrent unrelated landing")
						}
					}
				} else {
					requireTaken(t, "first close "+row.name, answer, http.StatusOK)
					closeCheckStatus(t, database, issue, "done", true)
					if row.wantLanded > 0 && landings < row.wantLanded {
						t.Fatalf("close reached %d concurrent landing(s), want at least %d", landings, row.wantLanded)
					}
					for n := 1; n <= row.wantCached; n++ {
						if got := countRows(t, database, `
							select count(*) from commit_holds
							where repo = $1 and commit_sha = $2 and merge_sha = $3 and not holds
						`, closeCheckRepo, landingHead(n), side); got != 1 {
							t.Fatalf("stored ancestry rows for landing %d = %d, want one", n, got)
						}
					}
					if row.wantNoAncestry {
						if got := countRows(t, database, `
							select count(*) from commit_holds
							where repo = $1 and commit_sha = $2 and merge_sha = $3
						`, closeCheckRepo, landingHead(1), side); got != 0 {
							t.Fatalf("ancestry rows stored for a landing needing none = %d, want none", got)
						}
					}
				}
				if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "yes" {
					t.Fatalf("fresh comparison stands %+v, want yes", stands)
				}
			})
		}
	}
}

func TestACloseRechecksLinkedReadViaMergeSelection(t *testing.T) {
	t.Parallel()
	const (
		linked   = "acme/tools"
		oldMerge = "6666666666666666666666666666666666666666"
		newMerge = "7777777777777777777777777777777777777777"
	)
	for _, when := range []string{"after_merge", "default_branch"} {
		for _, changed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/changed=%t", when, changed), func(t *testing.T) {
				t.Parallel()
				handler, database, served := resultsGitHubServed(t,
					map[string]bool{closeCheckRepo: true, linked: true}, nil, "main",
					func(base, head string) (int, string) {
						if base == "main" && (head == oldMerge || head == newMerge) {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					})
				issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Linked merge selection changes during close").Key
				closeCheckStoredMerge(t, database, issue)
				linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/tools/pull/71")
				closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="`+when+`" ci_repo="`+linked+`"`))
				writeKnownMergeOnBase(t, database, linked, 70, oldMerge, "", "main", oldMerge)
				writeHead(t, database, linked, 71, newMerge, "closed", "")
				if _, err := database.Pool.Exec(t.Context(), `
					update pull_request_heads set read_via = $1 where repo = $2 and number = 71
				`, closeCheckRepo, linked); err != nil {
					t.Fatal(err)
				}
				closeCheckResult(t, handler, issue, "k9", "pass", oldMerge)
				if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "yes" {
					t.Fatalf("before settlement k9 stands %+v, want yes", stands)
				}
				settlement := &afterCloseSettlementDocs{API: served.deps.Docs}
				served.deps.Docs = settlement
				settlement.after = func() {
					if !changed {
						return
					}
					if _, err := database.Pool.Exec(t.Context(), `
						update pull_request_heads set state = 'merged', base_ref = 'main', merge_commit_sha = $1,
							merged_at = '2026-11-21T12:00:00Z', attribution_rule = (
								select attribution_rule from pull_request_heads where repo = $2 and number = 70
							)
						where repo = $2 and number = 71
					`, newMerge, linked); err != nil {
						t.Fatal(err)
					}
				}

				answer := closeCheckPatch(t, handler, issue, "done")
				if changed {
					closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k9 (no, no_result)")
					closeCheckStatus(t, database, issue, "triage", false)
					if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "no" {
						t.Fatalf("fresh comparison stands %+v, want no at the newer read_via merge", stands)
					}
					return
				}
				requireTaken(t, "first close with stable linked merge selection", answer, http.StatusOK)
				closeCheckStatus(t, database, issue, "done", true)
			})
		}
	}
}

func TestACloseRechecksTheLandingSnapshotItsRefreshConsumed(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		side        = "8181818181818181818181818181818181818181"
		landingHead = "8282828282828282828282828282828282828282"
		otherHead   = "8383838383838383838383838383838383838383"
		passed      = "8484848484848484848484848484848484848484"
		restored    = "8585858585858585858585858585858585858585"
		otherMerge  = "8686868686868686868686868686868686868686"
	)
	for _, when := range []string{"after_merge", "default_branch"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			github := &afterMergeGitHub{
				pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{},
			}
			github.setPull(5, afterMergePull("", 5, landingHead, integration, "main", passed, "2026-11-21T12:00:00Z"), 0)
			var inTx atomic.Bool
			var txPullReads atomic.Int32
			handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(base, head string) (int, string) {
					if base == "main" && head == passed || base == landingHead && head == side {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: func(w http.ResponseWriter, r *http.Request) {
					if inTx.Load() {
						txPullReads.Add(1)
					}
					github.pull(w, r)
				}},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, `[]`)
				}})
			served.resultsPrefetched = func() { inTx.Store(false) }
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Close confirms the landing read after its refresh").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="`+when+`"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 70, side, issue, integration, side)
			closeCheckResult(t, handler, issue, "k9", "pass", passed)
			writeKnownBranchLanding(t, database, 5, integration, "main", landingHead, "")
			writeKnownBranchLanding(t, database, 6, integration, "main", otherHead, otherMerge)
			unreadLanding := func() {
				t.Helper()
				if _, err := database.Pool.Exec(t.Context(), `
					update pull_request_heads set merge_commit_sha = '', merged_at = null,
						attribution_rule = 0, event_at = null
					where repo = $1 and number = 5
				`, closeCheckRepo); err != nil {
					t.Fatal(err)
				}
			}
			unreadLanding()
			settlement := &afterCloseSettlementDocs{API: served.deps.Docs}
			served.deps.Docs = settlement
			var settled, rearmed atomic.Bool
			settlement.after = sync.OnceFunc(func() {
				var commit string
				if err := database.Pool.QueryRow(t.Context(), `
					select merge_commit_sha from pull_request_heads where repo = $1 and number = 5
				`, closeCheckRepo).Scan(&commit); err != nil {
					t.Fatal(err)
				}
				if commit != passed || github.pullReadsOf(5) == 0 {
					t.Fatalf("close preflight stored merge %q after %d detail reads, want %s from its own refresh",
						commit, github.pullReadsOf(5), passed)
				}
				settled.Store(true)
			})
			served.afterIssueLoad = func(context.Context, string) {
				inTx.Store(true)
				if settled.Load() && rearmed.CompareAndSwap(false, true) {
					unreadLanding()
					github.setPull(5, afterMergePull("", 5, landingHead, integration, "main", restored, "2026-11-21T12:00:00Z"), 0)
				}
			}

			answer := closeCheckPatch(t, handler, issue, "done")
			if got := txPullReads.Load(); got != 0 {
				t.Fatalf("close confirmation read pull request 5 from GitHub %d time(s) inside the transaction, want none", got)
			}
			closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k9 (no, no_result)")
			closeCheckStatus(t, database, issue, "triage", false)
			if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "no" {
				t.Fatalf("fresh comparison stands %+v, want no at the restored landing", stands)
			}
		})
	}
}

func TestAStatusChangeDryRunStoresNoLandingItsBasisCheckReplays(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		side        = "8181818181818181818181818181818181818181"
		landingHead = "8282828282828282828282828282828282828282"
		otherHead   = "8383838383838383838383838383838383838383"
		passed      = "8484848484848484848484848484848484848484"
		otherMerge  = "8686868686868686868686868686868686868686"
	)
	for _, when := range []string{"after_merge", "default_branch"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			github := &afterMergeGitHub{
				pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{},
			}
			github.setPull(5, afterMergePull("", 5, landingHead, integration, "main", passed, "2026-11-21T12:00:00Z"), 0)
			handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(base, head string) (int, string) {
					if base == "main" && head == passed || base == landingHead && head == side {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: github.pull},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, `[]`)
				}})
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A dry run's basis check replays an unread landing").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="`+when+`"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 70, side, issue, integration, side)
			closeCheckResult(t, handler, issue, "k9", "pass", passed)
			writeKnownBranchLanding(t, database, 5, integration, "main", landingHead, "")
			writeKnownBranchLanding(t, database, 6, integration, "main", otherHead, otherMerge)
			seedExec(t, database, "leave the landing's merge unread in storage", `
				update pull_request_heads set merge_commit_sha = '', merged_at = null,
					attribution_rule = 0, event_at = null
				where repo = $1 and number = 5
			`, closeCheckRepo)
			writeBranchAnswer(t, database, closeCheckRepo, "main", passed, true)

			preview := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue),
				map[string]any{"status": "done", "dry_run": true, "repo": closeCheckRepo}, "alice")
			requireTaken(t, "dry run that names the issue's own repository", preview, http.StatusOK)
			if github.pullReadsOf(5) == 0 {
				t.Fatal("the dry run did not read pull request 5's merge from GitHub")
			}
			var commit string
			var rule int
			if err := database.Pool.QueryRow(t.Context(), `
				select merge_commit_sha, attribution_rule from pull_request_heads where repo = $1 and number = 5
			`, closeCheckRepo).Scan(&commit, &rule); err != nil {
				t.Fatal(err)
			}
			if commit != "" || rule != 0 {
				t.Fatalf("the dry run stored merge %q under rule %d for pull request 5, want it unread", commit, rule)
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func closeCheckHoldDiscovery(t *testing.T, handler http.Handler, served *server, issue, repo, sha string) func() {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var armed atomic.Bool
	armed.Store(true)
	served.resultsClaimed = func(ctx context.Context, readRepo, readSHA string) {
		if readRepo == repo && readSHA == sha && armed.CompareAndSwap(true, false) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	ctx := testwait.Context(t)
	leader := startJSONRequest(t, ctx, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
	select {
	case <-entered:
	case response := <-leader:
		t.Fatalf("leader did not hold the discovery: %d %s", response.Code, response.Body.String())
	case <-ctx.Done():
		t.Fatal("leader did not reach the discovery")
	}
	return func() {
		resume()
		requireTaken(t, "finish the held discovery", testwait.Receive(t, "the held results request", leader), http.StatusOK)
	}
}

func TestACloseRequiresDurableRequiredHeads(t *testing.T) {
	t.Parallel()
	const oldPass = "abababababababababababababababababababab"
	for _, row := range []struct {
		name       string
		storeFails bool
		heldClaim  bool
		namesMoved bool
		wantRead   string
		wantStatus int
		wantCode   string
		wantName   string
	}{
		{
			name: "store fails", storeFails: true, namesMoved: true,
			wantRead: "yes", wantStatus: http.StatusServiceUnavailable, wantCode: "ISSUE_CHECKS_CHANGED", wantName: "Retry the close",
		},
		{
			name: "held claim", heldClaim: true, namesMoved: true,
			wantRead: "yes", wantStatus: http.StatusServiceUnavailable, wantCode: "ISSUE_CHECKS_CHANGED", wantName: "Retry the close",
		},
		{
			name: "github names none", storeFails: true,
			wantRead: "no", wantStatus: http.StatusConflict, wantCode: closeCheckNotPassing, wantName: "k1 (no, fail)",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An unstored answer moves a required head").Key
			other := createOutcomeIssue(t, handler, "CLOSE", "Another issue the answer credits")
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			merged := closeCheckStoredMerge(t, database, issue)
			closeCheckResult(t, handler, issue, "k1", "pass", merged)
			writeHead(t, database, closeCheckRepo, 91, headCommit, "open", issue)
			seedExec(t, database, "allow the fetched pull request answer to overlay the stored head", `
				update pull_request_heads set event_at = null where repo = $1 and number = 91
			`, closeCheckRepo)
			closeCheckResult(t, handler, issue, "k1", "fail", headCommit)
			closeCheckResult(t, handler, issue, "k1", "pass", oldPass)
			fake.answers(func(repo, sha string) string {
				if !row.namesMoved || sha != oldPass {
					return "[]"
				}
				return openPullAt(91, other)(repo, headCommit)
			})
			forgetCommitPullReads(t, served)
			if row.storeFails {
				refuseHeadWrites(t, database, 91)
			}
			if row.heldClaim {
				finish := closeCheckHoldDiscovery(t, handler, served, issue, closeCheckRepo, oldPass)
				defer finish()
			}
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != row.wantRead {
				t.Fatalf("ordinary read stands %+v, want %s", stands, row.wantRead)
			}
			if stored, unattributed, err := delivery.HeadStoredAt(t.Context(), database.Pool, closeCheckRepo, oldPass, issue, delivery.HeadAnswers{}); err != nil || stored || unattributed {
				t.Fatalf("durable discovery predicate at %s = %t, %t, %v; want false, false, nil", oldPass, stored, unattributed, err)
			}
			if !row.heldClaim {
				forgetCommitPullReads(t, served)
			}
			answer := closeCheckPatch(t, handler, issue, "done")
			closeCheckRefusal(t, answer, row.wantStatus, row.wantCode, row.wantName)
			closeCheckStatus(t, database, issue, "triage", false)
			var credited string
			if err := database.Pool.QueryRow(t.Context(), `
				select coalesce(issue_key, '') from pull_request_heads where repo = $1 and number = 91
			`, closeCheckRepo).Scan(&credited); err != nil {
				t.Fatal(err)
			}
			if credited != issue {
				t.Fatalf("storage credits pull request 91 to %q, want %s", credited, issue)
			}
		})
	}
}

func TestACloseRequiresTheBranchMembershipThatPlacedItsPass(t *testing.T) {
	t.Parallel()
	const (
		discovery = "9191919191919191919191919191919191919191"
		fetched   = "9292929292929292929292929292929292929292"
		passed    = "9393939393939393939393939393939393939393"
	)
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An unstored merge supplies branch membership").Key
	other := createOutcomeIssue(t, handler, "CLOSE", "Another issue owns the discovered merge")
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary)+"\n"+
		ciCheckBlock("k2", ciCheckOrdinary+` when="after_merge"`))
	merged := closeCheckStoredMerge(t, database, issue)
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merged, issue, "main", merged)
	closeCheckResult(t, handler, issue, "k1", "pass", merged)
	closeCheckResult(t, handler, issue, "k1", "fail", discovery)
	closeCheckResult(t, handler, issue, "k2", "pass", passed)
	writeBranchAnswer(t, database, closeCheckRepo, "main", passed, false)
	seedExec(t, database, "the passed commit contains the issue's merge", `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values ($1, $2, $3, true, now())
	`, closeCheckRepo, passed, merged)
	if stands := checkOf(t, readResults(t, handler, issue), "k2").PassStands; stands.Answer != "no" {
		t.Fatalf("durable comparison stands %+v, want no without branch membership", stands)
	}
	pull := afterMergePull(other, 91, fetched, "legion/other", "main", passed, "2026-11-21T12:00:00Z")
	pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": closeCheckRepo}}
	body, err := json.Marshal([]map[string]any{pull})
	if err != nil {
		t.Fatal(err)
	}
	fake.answers(func(_ string, sha string) string {
		if sha == discovery {
			return string(body)
		}
		return "[]"
	})
	refuseHeadWrites(t, database, 91)
	forgetCommitPullReads(t, served)
	overlay := readResults(t, handler, issue)
	for _, id := range []string{"k1", "k2"} {
		if stands := checkOf(t, overlay, id).PassStands; stands.Answer != "yes" {
			t.Fatalf("ordinary request-local comparison of %s stands %+v, want yes", id, stands)
		}
	}
	if stored, unattributed, err := delivery.HeadStoredAt(t.Context(), database.Pool, closeCheckRepo, discovery, issue, delivery.HeadAnswers{}); err != nil || stored || unattributed {
		t.Fatalf("durable discovery predicate = %t, %t, %v; want false, false, nil", stored, unattributed, err)
	}
	var onBranch bool
	if err := database.Pool.QueryRow(t.Context(), `
		select on_branch from branch_commits where repo = $1 and branch = 'main' and sha = $2
	`, closeCheckRepo, passed).Scan(&onBranch); err != nil || onBranch {
		t.Fatalf("durable branch membership = %t, %v; want false, nil", onBranch, err)
	}
	if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, closeCheckRepo); got != 0 {
		t.Fatalf("the ordinary read stored %d discovered merges, want none", got)
	}
	forgetCommitPullReads(t, served)
	answer := closeCheckPatch(t, handler, issue, "done")
	closeCheckStatus(t, database, issue, "triage", false)
	closeCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
}

type closeCheckHeadMove struct {
	armed, fired  atomic.Bool
	first, second string
	before, after func(string)
}

type closeCheckHeadMoveKey struct{}

func (m *closeCheckHeadMove) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if conn.PgConn().TxStatus() != 'T' || !m.armed.Load() {
		return ctx
	}
	var sha string
	for _, arg := range data.Args {
		switch value := arg.(type) {
		case string:
			if value == m.first || value == m.second {
				sha = value
			}
		case []string:
			for _, commit := range value {
				if commit == m.first || commit == m.second {
					sha = commit
					break
				}
			}
		}
		if sha != "" {
			break
		}
	}
	if sha == "" || !m.armed.CompareAndSwap(true, false) {
		return ctx
	}
	m.fired.Store(true)
	m.before(sha)
	return context.WithValue(ctx, closeCheckHeadMoveKey{}, sha)
}

func (m *closeCheckHeadMove) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sha, held := ctx.Value(closeCheckHeadMoveKey{}).(string); held && data.Err == nil {
		m.after(sha)
	}
}

func TestACloseConfirmsAllHeadExclusionsFromOneSnapshot(t *testing.T) {
	t.Parallel()
	const (
		first  = "9494949494949494949494949494949494949494"
		second = "9595959595959595959595959595959595959595"
	)
	database := storetest.Open(t)
	moving := &closeCheckHeadMove{first: first, second: second}
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.store, options.tracer = database, moving
	handler, _, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An unresolved head moves between excluded commits").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	merged := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", merged)
	closeCheckResult(t, handler, issue, "k1", "fail", first)
	closeCheckResult(t, handler, issue, "k1", "fail", second)
	if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != "yes" {
		t.Fatalf("initial comparison stands %+v, want yes", stands)
	}
	forgetCommitPullReads(t, served)
	move := func(sha string) {
		seedExec(t, database, "move the unresolved head", `
			update pull_request_heads set head_sha = $1 where repo = $2 and number = 91
		`, sha, closeCheckRepo)
	}
	moving.before = func(sha string) {
		if sha == first {
			move(second)
		} else {
			move(first)
		}
	}
	moving.after = move
	insert := sync.OnceFunc(func() {
		writeHead(t, database, closeCheckRepo, 91, first, "open", "")
		seedExec(t, database, "leave the concurrent head unresolved", `
			update pull_request_heads set attribution_complete = false, event_at = null
			where repo = $1 and number = 91
		`, closeCheckRepo)
		moving.armed.Store(true)
	})
	served.afterIssueLoad = func(context.Context, string) { insert() }
	answer := closeCheckPatch(t, handler, issue, "done")
	if !moving.fired.Load() {
		t.Fatal("the move hook never fired: no statement of the close's transaction read the excluded commits")
	}
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `
		select count(*) from pull_request_heads
		where repo = $1 and number = 91 and head_sha in ($2, $3)
			and state = 'open' and not attribution_complete and issue_key is null
	`, closeCheckRepo, first, second); got != 1 {
		t.Fatalf("concurrent unresolved heads = %d, want one at one of the excluded commits", got)
	}
	closeCheckRefusal(t, answer, http.StatusServiceUnavailable, closeCheckUnreadable, "k1")
}

func TestACloseRecomputesAnEarlierCheckAfterALaterCheckRefreshesItsLanding(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		side        = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
		landingHead = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
		passed      = "a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3"
		refreshed   = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
		unrelated   = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
	)
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry_run=%t", dryRun), func(t *testing.T) {
			t.Parallel()
			github := &afterMergeGitHub{
				pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{},
			}
			var database *store.Store
			var inserted atomic.Bool
			handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(base, head string) (int, string) {
					if base == "main" && (head == passed || head == refreshed) || base == landingHead && head == side {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: func(w http.ResponseWriter, r *http.Request) {
					if r.PathValue("number") == "7" && inserted.CompareAndSwap(false, true) {
						if _, err := database.Pool.Exec(r.Context(), `
							insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
								merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
							values ($1, 6, $2, $3, 'main', 'merged', $4, '2026-11-21T12:00:00Z', $5, now(), now())
						`, closeCheckRepo, landingHead, integration, refreshed, delivery.AttributionRuleVersion); err != nil {
							t.Errorf("store the newer landing during the later check's refresh: %v", err)
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
					}
					github.pull(w, r)
				}},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, `[]`)
				}})
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A later check refreshes an earlier check's selected landing").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`)+"\n"+
				ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 70, side, issue, integration, side)
			writeKnownBranchLanding(t, database, 5, integration, "main", landingHead, passed)
			writeKnownBranchLanding(t, database, 7, integration, "main", unrelated, unrelated)
			closeCheckResult(t, handler, issue, "k1", "pass", passed)
			closeCheckResult(t, handler, issue, "k2", "pass", refreshed)
			github.setPull(7, afterMergePull("", 7, unrelated, integration, "main", unrelated, "2026-11-19T12:00:00Z"), 0)
			seedExec(t, database, "only the later check orders the unrelated landing's unread time", `
				update pull_request_heads set merged_at = null, attribution_rule = 0, event_at = null
				where repo = $1 and number = 7
			`, closeCheckRepo)
			var answer *httptest.ResponseRecorder
			if dryRun {
				answer = dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue),
					map[string]any{"status": "done", "dry_run": true}, "alice")
			} else {
				answer = closeCheckPatch(t, handler, issue, "done")
			}
			closeCheckStatus(t, database, issue, "triage", false)
			if !inserted.Load() || github.pullReadsOf(7) == 0 {
				t.Fatalf("the later check did not refresh and discover the newer landing: inserted=%t, refreshes=%d",
					inserted.Load(), github.pullReadsOf(7))
			}
			fresh := readResults(t, handler, issue)
			if stands := checkOf(t, fresh, "k1").PassStands; stands.Answer != "no" {
				t.Fatalf("fresh first check stands %+v, want no at the refreshed landing", stands)
			}
			if stands := checkOf(t, fresh, "k2").PassStands; stands.Answer != "yes" {
				t.Fatalf("fresh later check stands %+v, want yes at the refreshed landing", stands)
			}
			closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
			if dryRun {
				closeCheckNoChanges(t, answer)
			}
		})
	}
}

func TestACloseJudgesTheLinkedMergeAddedByItsOwnPatch(t *testing.T) {
	t.Parallel()
	const (
		linked   = "acme/tools"
		oldMerge = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		newMerge = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		oldURL   = "https://github.com/acme/tools/pull/70"
		newURL   = "https://github.com/acme/tools/pull/71"
	)
	handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true, linked: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == "main" && (head == oldMerge || head == newMerge) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A closing patch adds a newer read-via merge").Key
	closeCheckStoredMerge(t, database, issue)
	linkPullRequests(t, handler, issue, oldURL)
	closeCheckDocument(t, handler, issue, ciCheckBlock("k9", ciCheckOrdinary+` when="after_merge" ci_repo="`+linked+`"`))
	writeKnownMergeOnBase(t, database, linked, 70, oldMerge, "", "main", oldMerge)
	writeKnownMergeOnBase(t, database, linked, 71, newMerge, "", "main", newMerge)
	seedExec(t, database, "the unlinked merge is newer and read through the issue repository", `
		update pull_request_heads set read_via = $1, merged_at = merged_at + interval '1 hour'
		where repo = $2 and number = 71
	`, closeCheckRepo, linked)
	closeCheckResult(t, handler, issue, "k9", "pass", oldMerge)
	if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "yes" {
		t.Fatalf("comparison before adding the link stands %+v, want yes", stands)
	}
	answer := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"status":         "done",
		"external_links": []map[string]string{{"url": oldURL}, {"url": newURL}},
	}, "alice")
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, `select count(*) from issue_external_links where issue_key = $1 and url = $2`, issue, newURL); got != 0 {
		t.Errorf("refused close stored %d copies of the new link, want none", got)
	}
	closeCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED")
	linkPullRequests(t, handler, issue, oldURL, newURL)
	if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != "no" {
		t.Fatalf("fresh comparison after saving the link stands %+v, want no", stands)
	}
}

func TestACloseIgnoresAHeldDiscoveryOutsideItsChecksRepository(t *testing.T) {
	t.Parallel()
	const linked = "acme/tools"
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo, linked)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An unused repository's discovery changes no check").Key
	other := issueInRepository(t, handler, "TOOLS", linked, "Another issue owns the unrelated pull request").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`))
	merged := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", merged)
	closeCheckResult(t, handler, issue, "k1", "fail", headCommit)
	seedExec(t, database, "the old result belongs to the other repository", `
		update check_results set commit_repo = $1 where commit_sha = $2
	`, linked, headCommit)
	fake.answers(func(repo, sha string) string {
		if repo == linked && sha == headCommit {
			return openPullAt(91, other)(repo, sha)
		}
		return "[]"
	})
	forgetCommitPullReads(t, served)
	finish := closeCheckHoldDiscovery(t, handler, served, issue, linked, headCommit)
	released := false
	defer func() {
		if !released {
			finish()
		}
	}()
	if stored, unattributed, err := delivery.HeadStoredAt(t.Context(), database.Pool, linked, headCommit, issue, delivery.HeadAnswers{}); err != nil || stored || unattributed {
		t.Fatalf("durable unrelated discovery predicate = %t, %t, %v; want false, false, nil", stored, unattributed, err)
	}
	if check := checkOf(t, readResults(t, handler, issue), "k1"); check.PassStands.Answer != "yes" ||
		len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.Commit != merged {
		t.Fatalf("the scoped check consumed the unrelated head: %+v", check)
	}
	if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, linked); got != 0 {
		t.Fatalf("held discovery stored %d unrelated heads, want none", got)
	}
	requireTaken(t, "first close with an unused request-local head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
	released = true
	finish()
	if got := countRows(t, database, `
		select count(*) from pull_request_heads
		where repo = $1 and number = 91 and head_sha = $2 and state = 'open' and attribution_complete and issue_key = $3
	`, linked, headCommit, other); got != 1 {
		t.Fatalf("released discovery stored %d complete unrelated heads for %s, want one", got, other)
	}
}

func TestACloseKeepsRepositoryIdentityWhenRecheckingALinkedLanding(t *testing.T) {
	t.Parallel()
	const (
		linked      = "acme/tools"
		spelled     = "Acme/Tools"
		integration = "integration/work"
		current     = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		side        = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		landingHead = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
		passed      = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
		unrelated   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	)
	handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true, linked: true, spelled: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == "main" && head == passed || base == landingHead && head == side {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A carried repository spelling survives a linked landing recheck").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+linked+`"`)+"\n"+
		ciCheckBlock("k2", ciCheckOrdinary+` when="after_merge"`))
	merged := closeCheckStoredMerge(t, database, issue)
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merged, issue, "main", merged)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/tools/pull/71")
	writeHead(t, database, spelled, 70, current, "open", "")
	writeKnownMergeOnBase(t, database, spelled, 71, side, "", integration, side)
	writeKnownMergeOnBase(t, database, spelled, 5, landingHead, "", "main", passed)
	seedExec(t, database, "the linked merge landed from the integration branch", `
		update pull_request_heads set head_ref = $1 where repo = $2 and number = 5
	`, integration, spelled)
	closeCheckResult(t, handler, issue, "k1", "pass", current)
	closeCheckResult(t, handler, issue, "k2", "pass", passed)
	seedExec(t, database, "the stored results preserve the repository spelling that a carry reads", `
		update check_results set commit_repo = $1 where commit_sha in ($2, $3)
	`, spelled, current, passed)
	forgetCommitPullReads(t, served)
	initial := readResults(t, handler, issue)
	for _, id := range []string{"k1", "k2"} {
		if stands := checkOf(t, initial, id).PassStands; stands.Answer != "yes" {
			t.Fatalf("initial comparison of %s stands %+v, want yes", id, stands)
		}
	}
	landings := 0
	served.deps.Docs = closeCheckBeforeSettlementDocs{API: served.deps.Docs, before: func(key string) {
		if key != issue {
			return
		}
		landings++
		writeKnownMergeOnBase(t, database, spelled, 100+landings, unrelated, "", "main", unrelated)
		seedExec(t, database, "an unrelated landing changes no selected merge", `
			update pull_request_heads set head_ref = $1, merged_at = merged_at + interval '1 hour'
			where repo = $2 and number = $3
		`, integration, spelled, 100+landings)
	}}
	answer := closeCheckPatch(t, handler, issue, "done")
	if landings == 0 {
		t.Fatal("the close did not reach the unrelated landing")
	}
	requireTaken(t, "first close despite repository spelling and an unrelated landing", answer, http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
	fresh := readResults(t, handler, issue)
	for _, id := range []string{"k1", "k2"} {
		if stands := checkOf(t, fresh, id).PassStands; stands.Answer != "yes" {
			t.Fatalf("comparison after the unrelated landing of %s stands %+v, want yes", id, stands)
		}
	}
}

var closeCheckOverlays = []struct {
	name       string
	storeFails bool
}{{"store fails", true}, {"held claim", false}}

func closeCheckArmOverlay(t *testing.T, handler http.Handler, database *store.Store, served *server, storeFails bool, issue, repo, sha string, number int) func() {
	t.Helper()
	forgetCommitPullReads(t, served)
	if storeFails {
		refuseHeadWrites(t, database, number)
		return func() {}
	}
	return closeCheckHoldDiscovery(t, handler, served, issue, repo, sha)
}

func closeCheckRefuseWrites(t *testing.T, database *store.Store, table, when string) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_` + table + `_write() returns trigger language plpgsql as $$
		begin
			raise exception 'this test refuses the write';
		end $$`,
		`create trigger refuse_` + table + `_write before insert or update on ` + table + `
			for each row when (` + when + `) execute function refuse_` + table + `_write()`,
	} {
		seedExec(t, database, "refuse the writes of "+table, statement)
	}
}

func TestACloseRequiresTheStoredHeadsThatPlaceAResultInTheIssuesRepository(t *testing.T) {
	t.Parallel()
	const (
		linked      = "acme/tools"
		linkedURL   = "https://github.com/acme/tools/pull/70"
		ownHead     = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		ownMerge    = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
		linkedHead  = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		linkedMerge = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"
		discovered  = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
		parentHead  = "e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6"
		parentPull  = 91
	)
	for _, when := range []string{checkWhenAfterMerge, checkWhenDefaultBranch} {
		for _, mode := range closeCheckOverlays {
			t.Run(when+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				var armed atomic.Bool
				var issue string
				handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true, linked: true}, nil, "main",
					func(base, head string) (int, string) {
						if base == "main" && head == ownMerge {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					},
					gitHubRoute{pattern: "GET /repos/" + closeCheckRepo, handler: func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","fork":true,"parent":{"full_name":%q}}`, closeCheckRepo, parityParentRepo)
					}},
					gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, r *http.Request) {
						if !armed.Load() || r.PathValue("owner")+"/"+r.PathValue("repo") != closeCheckRepo || r.PathValue("sha") != discovered {
							fmt.Fprint(w, `[]`)
							return
						}
						fmt.Fprint(w, parityParentPull(parentPull, parentHead, issue))
					}},
					gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprint(w, `[]`)
					}})
				issue = issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A pass placed through a fork parent's pull request").Key
				closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+linked+`"`)+"\n"+
					ciCheckBlock("k2", ciCheckOrdinary+` when="`+when+`"`))
				writeKnownMergeOnBase(t, database, closeCheckRepo, 12, ownHead, issue, "main", ownMerge)
				writeKnownMergeOnBase(t, database, linked, 70, linkedHead, "", "main", linkedMerge)
				linkPullRequests(t, handler, issue, linkedURL)
				closeCheckResult(t, handler, issue, "k1", "pass", discovered)
				closeCheckResult(t, handler, issue, "k1", "pass", linkedHead)
				closeCheckResult(t, handler, issue, "k2", "pass", ownMerge)
				seedExec(t, database, "k1's older pass names no repository, so its read-through asks the issue's own", `
					update check_results set commit_repo = null where commit_sha = $1
				`, discovered)
				seedExec(t, database, "k1's pass is of the linked pull request's head", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, linked, linkedHead)
				seedExec(t, database, "k2's pass names the fork's parent as its commit's repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, parityParentRepo, ownMerge)
				if stands := checkOf(t, readResults(t, handler, issue), "k2").PassStands; stands.Answer == model.PassStandsYes {
					t.Fatalf("from stored rows alone k2 stands %+v, want it placed in %s and not passing", stands, parityParentRepo)
				}

				armed.Store(true)
				finish := closeCheckArmOverlay(t, handler, database, served, mode.storeFails, issue, closeCheckRepo, discovered, parentPull)
				defer finish()
				read := readResults(t, handler, issue)
				for _, id := range []string{"k1", "k2"} {
					if stands := checkOf(t, read, id).PassStands; stands.Answer != model.PassStandsYes {
						t.Fatalf("ordinary read: %s stands %+v, want yes through the request's own %s#%d", id, stands, parityParentRepo, parentPull)
					}
				}
				if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = $2`, parityParentRepo, parentPull); got != 0 {
					t.Fatalf("storage holds %d rows of %s#%d, want none", got, parityParentRepo, parentPull)
				}
				if mode.storeFails {
					forgetCommitPullReads(t, served)
				}
				answer := closeCheckPatch(t, handler, issue, "done")
				closeCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
				closeCheckStatus(t, database, issue, "triage", false)
			})
		}
	}
}

func TestAClosingPatchThatRemovesTheOnlyMergedPullRequestCloses(t *testing.T) {
	t.Parallel()
	const (
		linked = "acme/gadgets"
		url    = "https://github.com/acme/gadgets/pull/5"
	)
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true, linked: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Unlink the only merged pull request and close").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	writePullRequestHeads(t, database, pullRequestHead{repo: linked, number: 5, state: "merged", mergedAt: &mergedHeadsAt})
	linkPullRequests(t, handler, issue, url)
	head := fmt.Sprintf("%040d", 5)
	closeCheckResult(t, handler, issue, "k1", "pass", head)
	seedExec(t, database, "the pass is of the linked pull request's head", `
		update check_results set commit_repo = $1 where commit_sha = $2
	`, linked, head)
	if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
		t.Fatalf("comparison before the closing patch stands %+v, want yes", stands)
	}

	answer := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"status": "done", "external_links": []map[string]string{},
	}, "alice")
	requireTaken(t, "close that removes the only merged pull request", answer, http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
	if got := countRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("the close kept %d links, want none", got)
	}
}

func TestAStatusChangeDryRunUnderTheIssuesOwnChildAnswersItsPreview(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{closeCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Preview a close under the issue's own child").Key
	childAnswer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CLOSE", "title": "The issue's child", "parent": issue}, "alice")
	requireTaken(t, "create the issue's child", childAnswer, http.StatusCreated)
	child := decodeBody[model.Issue](t, childAnswer).Key
	requireTaken(t, "close the child", closeCheckPatch(t, handler, child, "done"), http.StatusOK)
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", head)

	preview := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue),
		map[string]any{"status": "done", "dry_run": true, "parent": child}, "alice")
	requireTaken(t, "preview of a close under the issue's own child", preview, http.StatusOK)
	if got := countRows(t, database, `
		select count(*) from issues where key = $1 and parent_key is null and closed_at is null
	`, issue); got != 1 {
		t.Fatal("the dry run changed the issue's parent or closed it")
	}
}

func TestADryRunAndTheCloseWithTheSameLinksBothRefuseABasisChange(t *testing.T) {
	t.Parallel()
	const (
		linked   = "acme/tools"
		oldMerge = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		newMerge = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		oldURL   = "https://github.com/acme/tools/pull/70"
		newURL   = "https://github.com/acme/tools/pull/71"
	)
	for _, row := range []struct {
		name      string
		newUnread bool
	}{{"newly linked merge stored", false}, {"newly linked merge unread", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, dryRun := range []bool{true, false} {
				t.Run(fmt.Sprintf("dry_run=%t", dryRun), func(t *testing.T) {
					t.Parallel()
					github := &afterMergeGitHub{pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{}}
					handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true, linked: true}, nil, "main",
						func(base, head string) (int, string) {
							if base == "main" && (head == oldMerge || head == newMerge) {
								return http.StatusOK, "behind"
							}
							return http.StatusOK, "diverged"
						},
						gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: github.pull},
						gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
							fmt.Fprint(w, `[]`)
						}})
					issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A preview and a close carry the same newer read-via merge").Key
					closeCheckStoredMerge(t, database, issue)
					linkPullRequests(t, handler, issue, oldURL)
					closeCheckDocument(t, handler, issue, ciCheckBlock("k9", ciCheckOrdinary+` when="after_merge" ci_repo="`+linked+`"`))
					writeKnownMergeOnBase(t, database, linked, 70, oldMerge, "", "main", oldMerge)
					writeKnownMergeOnBase(t, database, linked, 71, newMerge, "", "main", newMerge)
					seedExec(t, database, "the unlinked merge is newer and read through the issue's repository", `
						update pull_request_heads set read_via = $1, merged_at = merged_at + interval '1 hour'
						where repo = $2 and number = 71
					`, closeCheckRepo, linked)
					closeCheckResult(t, handler, issue, "k9", "pass", oldMerge)
					if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != model.PassStandsYes {
						t.Fatalf("comparison before the closing request stands %+v, want yes", stands)
					}
					pull := afterMergePull("", 70, oldMerge, "legion/work", "main", oldMerge, "2026-11-20T12:00:00Z")
					pull["html_url"] = oldURL
					pull["head"] = map[string]any{"ref": "legion/work", "sha": oldMerge, "repo": map[string]any{"full_name": linked}}
					pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": linked}}
					github.setPull(70, pull, 0)
					seedExec(t, database, "pull request 70's merge commit is unread in storage", `
						update pull_request_heads set merge_commit_sha = default where repo = $1 and number = 70
					`, linked)
					if row.newUnread {
						newer := afterMergePull("", 71, newMerge, "legion/next", "main", newMerge, "2026-11-20T13:00:00Z")
						newer["html_url"] = newURL
						newer["head"] = map[string]any{"ref": "legion/next", "sha": newMerge, "repo": map[string]any{"full_name": linked}}
						newer["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": linked}}
						github.setPull(71, newer, 0)
						seedExec(t, database, "the newly linked pull request's merge commit is unread in storage", `
							update pull_request_heads set merge_commit_sha = default where repo = $1 and number = 71
						`, linked)
					}
					heldMerge := func() int64 {
						return countRows(t, database, `
							select count(*) from pull_request_heads where repo = $1 and number = 70 and merge_commit_sha = $2
						`, linked, oldMerge)
					}

					fields := map[string]any{"status": "done", "external_links": []map[string]string{{"url": oldURL}, {"url": newURL}}}
					before, beforeNewer := github.pullReadsOf(70), github.pullReadsOf(71)
					var answer *httptest.ResponseRecorder
					if dryRun {
						fields["dry_run"] = true
						answer = dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue), fields, "alice")
					} else {
						answer = dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, fields, "alice")
					}
					if github.pullReadsOf(70) == before {
						t.Fatalf("the request read %s#70 from GitHub no time; the fixture does not reach the unread merge", linked)
					}
					if got := github.pullReadsOf(71) - beforeNewer; got != 0 {
						t.Errorf("the request read %s#71 from GitHub %d times, want none: a basis check replays stored facts and the read's own", linked, got)
					}
					closeCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
					closeCheckStatus(t, database, issue, "triage", false)
					if got := countRows(t, database, `select count(*) from issue_external_links where issue_key = $1 and url = $2`, issue, newURL); got != 0 {
						t.Errorf("the refused request stored %d copies of the new link, want none", got)
					}
					if dryRun {
						closeCheckNoChanges(t, answer)
						if held := heldMerge(); held != 0 {
							t.Errorf("the dry run stored %s#70's merge commit in %d rows, want nothing stored", linked, held)
						}
					} else if held := heldMerge(); held != 1 {
						t.Errorf("the close stored the merge commit it read in %d rows, want 1", held)
					}
				})
			}
		})
	}
}

func TestADryRunRefusesABasisChangeWhileItsReadHoldsABranchAnswerUnstored(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		side        = "8181818181818181818181818181818181818181"
		landingHead = "8282828282828282828282828282828282828282"
		otherHead   = "8383838383838383838383838383838383838383"
		passed      = "8484848484848484848484848484848484848484"
		otherMerge  = "8686868686868686868686868686868686868686"
		linkedMerge = "8787878787878787878787878787878787878787"
		linked      = "acme/tools"
		linkedURL   = "https://github.com/acme/tools/pull/71"
	)
	for _, dryRun := range []bool{true, false} {
		t.Run(fmt.Sprintf("dry_run=%t", dryRun), func(t *testing.T) {
			t.Parallel()
			handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true, linked: true}, nil, "main",
				func(base, head string) (int, string) {
					if base == "main" && head == passed || base == landingHead && head == side {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A preview whose pass rests on a branch answer it holds in memory").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="default_branch"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 70, side, issue, integration, side)
			closeCheckResult(t, handler, issue, "k9", "pass", passed)
			writeKnownBranchLanding(t, database, 5, integration, "main", landingHead, passed)
			writeKnownBranchLanding(t, database, 6, integration, "main", otherHead, otherMerge)
			writeKnownMergeOnBase(t, database, linked, 71, linkedMerge, "", "main", linkedMerge)
			seedExec(t, database, "the linked merge is read through the issue's repository, so it adds no head", `
				update pull_request_heads set read_via = $1 where repo = $2 and number = 71
			`, closeCheckRepo, linked)
			branchRows := func() int64 {
				return countRows(t, database, `
					select count(*) from branch_commits where repo = lower($1) and branch = 'main' and sha = $2
				`, closeCheckRepo, passed)
			}
			if got := branchRows(); got != 0 {
				t.Fatalf("storage holds %d answers of whether %s is on main before the request, want none", got, passed)
			}

			fields := map[string]any{"status": "done", "external_links": []map[string]string{{"url": linkedURL}}}
			var answer *httptest.ResponseRecorder
			if dryRun {
				fields["dry_run"] = true
				answer = dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue), fields, "alice")
			} else {
				answer = dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, fields, "alice")
			}
			closeCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
			closeCheckStatus(t, database, issue, "triage", false)
			if dryRun {
				closeCheckNoChanges(t, answer)
				if got := branchRows(); got != 0 {
					t.Errorf("the dry run stored %d answers of whether %s is on main, want the read to hold it in memory", got, passed)
				}
			}
		})
	}
}

func TestACloseIgnoresRequestLocalHeadFactsNoPassingCheckUses(t *testing.T) {
	t.Parallel()
	const (
		older       = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
		mergedHead  = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
		merge       = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
		openHead    = "f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4"
		movedHead   = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		toolsHead   = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
		toolsMerge  = "f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7"
		gadgetsHead = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
		tools       = "acme/tools"
		gadgets     = "acme/gadgets"
	)
	type answered struct {
		repo   string
		number int
	}
	shapes := []struct {
		name  string
		repos []string
		arm   func(t *testing.T, handler http.Handler, database *store.Store, fake *commitPullsFake, issue string) answered
	}{
		{
			name: "a branch-filtered head", repos: []string{closeCheckRepo},
			arm: func(t *testing.T, handler http.Handler, database *store.Store, fake *commitPullsFake, issue string) answered {
				closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` branches="feat/a"`))
				writeKnownMergeOnBase(t, database, closeCheckRepo, 10, mergedHead, issue, "main", merge)
				writeHead(t, database, closeCheckRepo, 12, openHead, "open", issue)
				seedExec(t, database, "the merged pull request is on the check's branch", `
					update pull_request_heads set head_ref = 'feat/a' where repo = $1 and number = 10
				`, closeCheckRepo)
				seedExec(t, database, "the read may lay its answer on the open pull request outside the check's branch", `
					update pull_request_heads set event_at = null where repo = $1 and number = 12
				`, closeCheckRepo)
				closeCheckResult(t, handler, issue, "k1", "pass", mergedHead)
				closeCheckResult(t, handler, issue, "k1", "fail", older)
				fake.answers(func(repo, sha string) string {
					if repo != closeCheckRepo || sha != older {
						return "[]"
					}
					return openPullAt(12, issue)(repo, movedHead)
				})
				return answered{repo: closeCheckRepo, number: 12}
			},
		},
		{
			name: "an older attribution rule", repos: []string{closeCheckRepo},
			arm: func(t *testing.T, handler http.Handler, database *store.Store, fake *commitPullsFake, issue string) answered {
				closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
				writeKnownMergeOnBase(t, database, closeCheckRepo, 10, mergedHead, issue, "main", merge)
				seedExec(t, database, "an older rule judged the merged pull request, and the read may lay its answer on it", `
					update pull_request_heads set attribution_rule = 0, event_at = null where repo = $1 and number = 10
				`, closeCheckRepo)
				closeCheckResult(t, handler, issue, "k1", "pass", mergedHead)
				closeCheckResult(t, handler, issue, "k1", "fail", older)
				fake.answers(func(repo, sha string) string {
					if repo != closeCheckRepo || sha != older {
						return "[]"
					}
					return fmt.Sprintf(`[{"number":10,"title":%q,"body":"","html_url":"https://github.com/%s/pull/10",
						"state":"closed","merged":true,"merged_at":"2026-11-20T12:00:00Z","merge_commit_sha":%q,"updated_at":"2026-11-20T12:00:00Z",
						"head":{"ref":"legion/work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
						issue+" the work", repo, merge, mergedHead, repo, repo)
				})
				return answered{repo: closeCheckRepo, number: 10}
			},
		},
		{
			name: "another linked merge", repos: []string{closeCheckRepo, tools, gadgets},
			arm: func(t *testing.T, handler http.Handler, database *store.Store, fake *commitPullsFake, issue string) answered {
				other := createOutcomeIssue(t, handler, "CLOSE", "Another issue owns the linked pull request")
				closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`)+"\n"+
					ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch" ci_repo="`+tools+`"`))
				own := closeCheckStoredMerge(t, database, issue)
				writeKnownMergeOnBase(t, database, tools, 70, toolsHead, "", "main", toolsMerge)
				writeHead(t, database, gadgets, 5, gadgetsHead, "open", other)
				seedExec(t, database, "the read may lay its answer on the linked open pull request", `
					update pull_request_heads set event_at = null where repo = $1 and number = 5
				`, gadgets)
				writeBranchAnswer(t, database, tools, "main", toolsMerge, true)
				closeCheckResult(t, handler, issue, "k1", "pass", own)
				closeCheckResult(t, handler, issue, "k1", "fail", older)
				closeCheckResult(t, handler, issue, "k2", "pass", toolsMerge)
				linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/gadgets/pull/5")
				seedExec(t, database, "k1's older result is of the linked open pull request's repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, gadgets, older)
				seedExec(t, database, "k2's pass is of the linked merge's repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, tools, toolsMerge)
				fake.answers(func(repo, sha string) string {
					if repo != gadgets || sha != older {
						return "[]"
					}
					return fmt.Sprintf(`[{"number":5,"title":%q,"body":"","html_url":"https://github.com/%s/pull/5",
						"state":"closed","merged":true,"merged_at":"2026-11-21T12:00:00Z","merge_commit_sha":%q,"updated_at":"2026-11-21T12:00:00Z",
						"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
						other+" the work", repo, merge, older, repo, repo)
				})
				return answered{repo: gadgets, number: 5}
			},
		},
	}
	for _, shape := range shapes {
		for _, mode := range closeCheckOverlays {
			t.Run(shape.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				handler, database, served, fake := readThroughGitHub(t, shape.repos...)
				issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A request-local head fact that no passing check uses").Key
				at := shape.arm(t, handler, database, fake, issue)
				finish := closeCheckArmOverlay(t, handler, database, served, mode.storeFails, issue, at.repo, older, at.number)
				defer finish()
				for _, check := range readResults(t, handler, issue).Checks {
					if check.PassStands.Answer != model.PassStandsYes {
						t.Fatalf("ordinary read: %s stands %+v, want yes", check.BlockID, check.PassStands)
					}
				}
				if stored, unattributed, err := delivery.HeadStoredAt(t.Context(), database.Pool, at.repo, older, issue, delivery.HeadAnswers{}); err != nil || stored || unattributed {
					t.Fatalf("durable discovery predicate at %s = %t, %t, %v; want false, false, nil", older, stored, unattributed, err)
				}
				if mode.storeFails {
					forgetCommitPullReads(t, served)
				}
				requireTaken(t, "first close beside "+shape.name, closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
				closeCheckStatus(t, database, issue, "done", true)
			})
		}
	}
}

func TestACloseRechecksALinkedMergeThatEndsADefaultBranchCheckWithoutMerges(t *testing.T) {
	t.Parallel()
	const (
		tools       = "acme/tools"
		gadgets     = "acme/gadgets"
		parentHead  = "a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6"
		parentMerge = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
		toolsHead   = "a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8"
		toolsMerge  = "a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9"
		gadgetsHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		passed      = "abababababababababababababababababababab"
	)
	for _, row := range []struct {
		name, scope string
	}{
		{name: "issue repository"},
		{name: "linked repository", scope: gadgets},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true, tools: true, gadgets: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A linked merge lands while the close reads no merge").Key
			attributes := ciCheckOrdinary + ` when="default_branch"`
			placed := closeCheckRepo
			if row.scope != "" {
				attributes += ` ci_repo="` + row.scope + `"`
				placed = row.scope
			}
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", attributes))
			seedExec(t, database, "the issue's only merged pull request is its fork parent's, read through the issue's repository", `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
					merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
				values ($1, 12, $2, 'legion/work', 'main', 'merged', $3, $4, $5, '2026-11-20T12:00:00Z', $6, now(), now())
			`, parityParentRepo, parentHead, issue, closeCheckRepo, parentMerge, delivery.AttributionRuleVersion)
			writeHead(t, database, tools, 71, toolsHead, "closed", "")
			seedExec(t, database, "the linked pull request is read through the issue's repository", `
				update pull_request_heads set read_via = $1 where repo = $2 and number = 71
			`, closeCheckRepo, tools)
			links := []string{"https://github.com/acme/tools/pull/71"}
			if row.scope != "" {
				writeHead(t, database, gadgets, 5, gadgetsHead, "open", "")
				links = append(links, "https://github.com/acme/gadgets/pull/5")
			}
			linkPullRequests(t, handler, issue, links...)
			closeCheckResult(t, handler, issue, "k1", "pass", passed)
			if row.scope != "" {
				seedExec(t, database, "the pass is of the linked repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, row.scope, passed)
			}
			writeBranchAnswer(t, database, placed, "main", passed, true)
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("comparison with no merge stands %+v, want yes", stands)
			}
			settlement := &afterCloseSettlementDocs{API: served.deps.Docs}
			served.deps.Docs = settlement
			settlement.after = func() {
				if _, err := database.Pool.Exec(context.Background(), `
					update pull_request_heads set state = 'merged', base_ref = 'main', merge_commit_sha = $1,
						merged_at = '2026-11-21T12:00:00Z', attribution_rule = $2
					where repo = $3 and number = 71
				`, toolsMerge, delivery.AttributionRuleVersion, tools); err != nil {
					t.Errorf("merge the linked pull request while the close reads: %v", err)
				}
			}

			closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k1 (no")
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestACloseIgnoresARequestLocalFactOfAResultItsPassDoesNotRestOn(t *testing.T) {
	t.Parallel()
	const (
		head   = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		merge  = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		older  = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		branch = "main"
	)
	handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, branch,
		func(base, compared string) (int, string) {
			if base == branch && (compared == merge || compared == older) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An older pass learns its branch only in the request").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, head, issue, branch, merge)
	writeBranchAnswer(t, database, closeCheckRepo, branch, merge, true)
	seedExec(t, database, "the older pass holds the merge", `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, true, now())
	`, closeCheckRepo, older, merge)
	closeCheckResult(t, handler, issue, "k1", "pass", older)
	closeCheckResult(t, handler, issue, "k1", "pass", merge)
	closeCheckRefuseWrites(t, database, "branch_commits", "new.sha = '"+older+"'")

	if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
		t.Fatalf("comparison stands %+v, want yes at the newest pass", stands)
	}
	if got := countRows(t, database, `select count(*) from branch_commits where sha = $1`, older); got != 0 {
		t.Fatalf("storage holds %d branch answers for the older pass, want none", got)
	}
	requireTaken(t, "first close beside an older pass's request-local branch answer", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestACloseTakesTheAncestryItsReadLearnedWhenStoringItFails(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		side        = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
		landingHead = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
		landed      = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
	)
	for _, when := range []string{checkWhenAfterMerge, checkWhenDefaultBranch} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(base, head string) (int, string) {
					if base == "main" && head == landed || base == landingHead && head == side {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A landing whose ancestry the read learns but cannot store").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="`+when+`"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 70, side, issue, integration, side)
			writeKnownBranchLanding(t, database, 5, integration, "main", landingHead, landed)
			closeCheckResult(t, handler, issue, "k9", "pass", landed)
			closeCheckRefuseWrites(t, database, "commit_holds", "true")
			if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("comparison through the side merge's landing stands %+v, want yes", stands)
			}
			requireTaken(t, "first close on ancestry the read learned", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			closeCheckStatus(t, database, issue, "done", true)
			if got := countRows(t, database, `select count(*) from commit_holds`); got != 0 {
				t.Fatalf("storage holds %d ancestry rows, want none", got)
			}
		})
	}
}
