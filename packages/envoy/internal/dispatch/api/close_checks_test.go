package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// A dry run answers from its one read and confirms nothing, so inputs that change while a close
// would confirm leave its answer as its read gave it.
func TestAStatusChangeDryRunConfirmsNothing(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A dry run answers from its one read").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
	fake.answers(openPullAt(91, issue))
	forgetCommitPullReads(t, served)
	var confirmations atomic.Int64
	served.closeConfirming = func(context.Context, string) func() {
		confirmations.Add(1)
		closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
		return nil
	}
	preview := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue),
		map[string]any{"status": "done", "dry_run": true}, "alice")
	requireTaken(t, "a dry run whose inputs change at each confirmation", preview, http.StatusOK)
	if got := confirmations.Load(); got != 0 {
		t.Errorf("the dry run confirmed %d reads, want none", got)
	}
	closeCheckStatus(t, database, issue, "triage", false)
}

// A status change confirms every issue it closes before it writes any: once one issue's read
// again stores a pull request that other issues' reads can read, each issue confirmed before that
// store is confirmed again before the first write.
func TestAStatusChangeConfirmsEachClosingIssueAgainAfterAnotherStoresAHead(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
	parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A group close whose named issue stores a head again").Key
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CLOSE", "title": "The child the group close closes first", "parent": parent}, "alice")
	requireTaken(t, "create the child", created, http.StatusCreated)
	child := decodeBody[model.Issue](t, created).Key
	closeCheckDocument(t, handler, parent, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckStoredMerge(t, database, parent)
	closeCheckResult(t, handler, parent, "k1", "pass", headCommit)
	fake.answers(openPullAt(91, parent))
	forgetCommitPullReads(t, served)
	var mu sync.Mutex
	confirmed := map[string]int{}
	served.closeConfirming = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		first := key == parent && confirmed[key] == 1
		mu.Unlock()
		if first {
			closeCheckResult(t, handler, parent, "k1", "pass", headCommit)
			seedExec(t, database, "the named issue's discovered head goes before its first confirmation", `
				delete from pull_request_heads where repo = $1 and number = 91
			`, closeCheckRepo)
			forgetCommitPullReads(t, served)
		}
		return nil
	}
	childAtFirstWrite := -1
	served.statusChangeAfterStep = func(_ context.Context, index int) {
		if index == 0 {
			mu.Lock()
			childAtFirstWrite = confirmed[child]
			mu.Unlock()
		}
	}
	answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	requireTaken(t, "the group close", answer, http.StatusOK)
	mu.Lock()
	atFirstWrite := childAtFirstWrite
	mu.Unlock()
	if atFirstWrite != 3 {
		t.Errorf("the child was confirmed %d times when its write committed, want 3: before the named issue's read again "+
			"stored #91, after it, and in its write", atFirstWrite)
	}
	closeCheckStatus(t, database, child, "done", true)
	closeCheckStatus(t, database, parent, "done", true)
	if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, closeCheckRepo, parent); got != 1 {
		t.Errorf("the reads stored %d heads #91 of %s, want one", got, parent)
	}
}

// A fact the close's snapshot does not hold moves the stored decision only towards not known: a
// landing set no statement read is unread rather than empty, a read of another issue's facts or
// of the newest head fails, and a commit no statement asked about reads as a discovery that
// failed. Such a miss alone keeps the decision from agreeing with any answers, so the close fills
// it and decides again.
func TestACloseSnapshotThatLacksAFactAnswersItNotKnown(t *testing.T) {
	t.Parallel()
	const issue, other, branch = "CLOSE-1", "CLOSE-2", "integration/work"
	lacking := func() *viewFacts {
		view := &closeView{}
		return view.factsOf(issue, false, false, nil, nil, time.Now())
	}
	t.Run("a landing set", func(t *testing.T) {
		t.Parallel()
		facts := lacking()
		if pulls, err := facts.Landings(t.Context(), closeCheckRepo, branch); !errors.Is(err, errCloseFactMissing) || pulls != nil {
			t.Errorf("the landings of a set no statement read = %v, %v; want the set unread", pulls, err)
		}
		if facts.misses.keys.size() != 1 {
			t.Errorf("the read recorded misses %+v, want the one landing set", facts.misses.keys)
		}
		reader := newReader(&server{}, noCommitNamed, lacking(), map[string]repositoryAnswer{})
		if _, state := reader.landingOf(t.Context(), closeCheckRepo, branch, headCommit); state != mergeUnknown {
			t.Errorf("the landing on a branch whose set no statement read is %v, want not known (%v)", state, mergeUnknown)
		}
	})
	t.Run("another issue's facts and the newest head", func(t *testing.T) {
		t.Parallel()
		facts := lacking()
		reads := map[string]error{}
		_, reads["Heads"] = facts.Heads(t.Context(), other)
		_, reads["Merges"] = facts.Merges(t.Context(), other)
		_, reads["MergesIn"] = facts.MergesIn(t.Context(), other, closeCheckRepo)
		_, reads["LinkedRepositories"] = facts.LinkedRepositories(t.Context(), other)
		_, _, reads["NewestHead"] = facts.NewestHead(t.Context(), issue)
		for read, err := range reads {
			if !errors.Is(err, errCloseFactMissing) {
				t.Errorf("%s answered %v, want the snapshot's missing fact", read, err)
			}
		}
		if !facts.misses.other {
			t.Error("the reads recorded no miss")
		}
	})
	t.Run("a commit's discovery", func(t *testing.T) {
		t.Parallel()
		facts := lacking()
		if answer := facts.Predicate(t.Context(), closeCheckRepo, headCommit, issue); !answer.failed {
			t.Errorf("the discovery at a commit no statement asked about = %+v, want failed", answer)
		}
		if facts.misses.keys.size() != 1 {
			t.Errorf("the read recorded misses %+v, want the one commit", facts.misses.keys)
		}
		askedFacts := delivery.CloseFacts{Predicates: []delivery.CloseHeadFact{{Repo: closeCheckRepo, Commit: headCommit}}}
		key := [2]string{strings.ToLower(closeCheckRepo), headCommit}
		for _, row := range []struct {
			name   string
			remote *closeRemote
			want   predicateAnswer
		}{
			{"no live discovery", nil, predicateAnswer{failed: true}},
			{"a live discovery that failed", &closeRemote{predicates: map[[2]string]predicateAnswer{key: {failed: true}}}, predicateAnswer{failed: true}},
			{"a live discovery that answered", &closeRemote{predicates: map[[2]string]predicateAnswer{key: {}}}, predicateAnswer{}},
			{"a live discovery that learned the head", &closeRemote{predicates: map[[2]string]predicateAnswer{key: {learned: true}}}, predicateAnswer{}},
		} {
			view := &closeView{closeStatement: closeStatement{snapshot: delivery.CloseSnapshot{Stored: askedFacts}}}
			asked := view.factsOf(issue, false, false, row.remote, nil, time.Now())
			if answer := asked.Predicate(t.Context(), closeCheckRepo, headCommit, issue); answer != row.want {
				t.Errorf("the discovery at an asked commit storage holds no head of, with %s, = %+v, want %+v", row.name, answer, row.want)
			}
		}
	})
	t.Run("a decision whose answers all pass", func(t *testing.T) {
		t.Parallel()
		decided := storedDecision{answers: map[string]string{"k1": model.PassStandsYes}}
		if !decided.agrees(map[string]string{"k1": model.PassStandsYes}) {
			t.Error("a decision with no miss whose every answer is yes refused")
		}
		decided.misses.other = true
		if decided.agrees(map[string]string{"k1": model.PassStandsYes}) {
			t.Error("a decision with a miss agreed")
		}
		decided.misses.other = false
		decided.answers["k2"] = model.PassStandsUnknown
		if decided.agrees(map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes}) {
			t.Error("a decision with a check not known passed")
		}
	})
}

// A closing read whose live refusal is dropped, as done-reads-checks' failing-check control drops
// it, still does not close: the confirmation requires every stored answer to be yes, so the stored
// decision, which still refuses, sends the close to read again.
func TestTheStoredDecisionRefusesAClosingReadWhoseLiveRefusalIsDropped(t *testing.T) {
	t.Parallel()
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Merged with a failing check whose live refusal is dropped").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckResult(t, handler, issue, "k1", "fail", closeCheckStoredMerge(t, database, issue))
	ctx := withCloseRequest(t.Context())
	read, err := served.readCloseChecks(ctx, issue, nil, anyCloseCaller)
	if err != nil || read == nil || read.run == nil || read.refusal == nil {
		t.Fatalf("the close's read = %+v, %v; want a refusal with a stored run", read, err)
	}
	read.refusal = nil
	if _, err := served.confirmCloseCheckRead(ctx, database.Pool, issue, read); !errors.Is(err, errStaleCloseChecks) {
		t.Fatalf("the confirmation of a read whose live answers %v do not pass, with its refusal dropped, answered %v; want the close to read again",
			read.run.answers, err)
	}
}

func anyCloseCaller(context.Context) error {
	return nil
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
	var injectOnce sync.Once
	inject := func() {
		injectOnce.Do(func() {
			writeBrowserDocument(t, documents, artifact, initial+"\n"+ciCheckBlock("k2", ciCheckOrdinary))
			if got := len(documentVersions(t, rig.handler, artifact)); got != len(versions) {
				t.Fatalf("before settlement, Verification has %d saved versions, want %d", got, len(versions))
			}
		})
	}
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

// copylockorder.OwnTransactionFunctions lists readVerifiedCloseChecks, so the rule does not count
// the event append it reaches (comparisonReader.storeClaimed through delivery.StoreCommitPulls) as
// held when closeIssue then calls writeIssue, which takes the copy lock. That holds only while
// nothing of its caller's transaction reaches it: its writes go through the pool, each in a
// transaction it commits before it returns. Any parameter beyond the context and the issue key
// could carry a transaction (a pointer to one, a struct or a function holding one), and the
// listing would then hide the deadlock the rule is for, so the test holds the read to that
// signature.
func TestTheVerifiedCloseReadTakesNoTransactionOfItsCaller(t *testing.T) {
	t.Parallel()
	read := reflect.TypeOf((*server).readVerifiedCloseChecks)
	if read.NumIn() != 3 || read.In(1) != reflect.TypeFor[context.Context]() || read.In(2) != reflect.TypeFor[string]() {
		t.Errorf("readVerifiedCloseChecks is %s, want func(*server, context.Context, string) …: copylockorder.OwnTransactionFunctions lists it as writing only in transactions of its own, which holds only while its caller can hand it nothing but the context and the issue key; take it off that list, or read through the pool alone", read)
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
	// The leader is the other issue's read: the closing issue's scoped check never asks about a
	// commit outside its repository, so only a check that applies there takes this claim.
	closeCheckDocument(t, handler, other, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckResult(t, handler, other, "k1", "pass", headCommit)
	fake.answers(func(repo, sha string) string {
		if repo == linked && sha == headCommit {
			return openPullAt(91, other)(repo, sha)
		}
		return "[]"
	})
	forgetCommitPullReads(t, served)
	finish := closeCheckHoldDiscovery(t, handler, served, other, linked, headCommit)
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
