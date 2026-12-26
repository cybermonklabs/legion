// results_ci_record_reads_test.go holds both results routes (GET /api/v1/issues/{key}/results and
// GET /api/v2/issues/{key}/checks) to what their read of Dispatch's CI record does beside its
// answers: each call the read makes to GitHub counts under the caller kind results, its request
// line counts the heads it read by how whole the record of each was, a gap of the record leaves
// the names it touches unread and decides every other name, and a run Dispatch writes itself
// proves no check.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type ciReadsRoute struct {
	name, pattern string
	path          func(issue string) string
}

var ciReadsRoutes = []ciReadsRoute{
	{"v1 results", "/api/v1/issues/{key}/results", func(issue string) string { return "/api/v1/issues/" + issue + "/results" }},
	{"v2 checks", "/api/v2/issues/{key}/checks", func(issue string) string { return "/api/v2/issues/" + issue + "/checks" }},
}

func (route ciReadsRoute) checks(t *testing.T, handler http.Handler, issue string) map[string]displaymodel.CheckBlock {
	t.Helper()
	var read issueResults
	if route.pattern == ciReadsRoutes[0].pattern {
		read = readResults(t, handler, issue)
	} else {
		read = readChecksV2(t, handler, issue)
	}
	checks := make(map[string]displaymodel.CheckBlock, len(read.Checks))
	for _, check := range read.Checks {
		checks[check.BlockID] = check
	}
	return checks
}

func (route ciReadsRoute) checksLogged(t *testing.T, handler http.Handler, logged *logtest.Buffer, issue string) (map[string]displaymodel.CheckBlock, []map[string]any, string) {
	t.Helper()
	mark := logged.Len()
	checks := route.checks(t, handler, issue)
	lines := logtest.JSONLines(t, logged.String()[mark:])
	for _, line := range lines {
		if id, _ := line["log_id"].(string); line["msg"] == accesslog.Message && line["path"] == route.path(issue) && id != "" {
			return checks, lines, id
		}
	}
	t.Fatalf("%s: the log holds no request line of the read naming a log_id:\n%s", route.name, logged.String()[mark:])
	return nil, nil, ""
}

type gitHubCallKinds struct {
	mu      sync.Mutex
	callers []string
}

func (k *gitHubCallKinds) record(call githubrate.Call) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.callers = append(k.callers, call.Caller)
}

func (k *gitHubCallKinds) since(n int) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.callers[n:])
}

func (k *gitHubCallKinds) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.callers)
}

// Both results routes read CI and head facts from the store. Only a missing comparison of two
// fixed commits can send a request to GitHub, and every send for it counts under results.
func TestEachGitHubCallOfAResultsReadCountsUnderTheResultsKind(t *testing.T) {
	t.Parallel()
	for _, route := range ciReadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			kinds := &gitHubCallKinds{}
			options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "behind" })
			options.githubRate = githubrate.NewCounter()
			options.githubRate.SetRecorder(kinds.record)
			options.ciRecord = newCIRecordRig(t)
			handler, database, _, _ := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "RESCK", "acme/widgets", "The results read's GitHub calls")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("c1", ciCheckKept)+"\n:::check{#k1 when=\"after_merge\"}\nThe branch carries the merge.\n:::\n")
			writeHead(t, database, "acme/widgets", 7, newHeadCommit, "open", issue.Key)
			deliverCIRuns(t, options.ciRecord, "acme/widgets", newHeadCommit, []map[string]any{completedRun(71, ciCheckRun, "success")})

			before := kinds.count()
			sentBefore := len(github.Requests())
			checks := route.checks(t, handler, issue.Key)
			if ci := checks["c1"].CI; ci == nil || ci.State != model.CIStatePass {
				t.Fatalf("%s: c1's ci is %+v, want the pass Dispatch's record holds", route.name, ci)
			}
			if sent, counted := len(github.Requests())-sentBefore, kinds.count()-before; sent != 0 || counted != 0 {
				t.Fatalf("%s: stored heads and CI sent GitHub %d requests and counted %d, want zero of each", route.name, sent, counted)
			}

			keyless, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database})
			recorded := recordStored(t, keyless, issue.Key, "k1", headCommit)
			writeKnownMergeOnBase(t, database, "acme/widgets", 8, newHeadCommit, issue.Key, "main", mergeCommit)
			storeParityBranch(t, database, "acme/widgets", headCommit, true, time.Now())
			if _, found, err := delivery.StoredCommitHolds(t.Context(), database.Pool, "acme/widgets", headCommit, mergeCommit); err != nil || found {
				t.Fatalf("the pair must start unstored: found=%t, err=%v", found, err)
			}
			wantPassAtBasis := func() {
				k1 := route.checks(t, handler, issue.Key)["k1"]
				if len(k1.Results) != 1 || k1.Results[0].ID != recorded.ID || k1.Results[0].CommitStands == nil ||
					k1.Results[0].CommitStands.Answer != model.CommitAtBasis {
					t.Fatalf("%s: fixed comparison did not place k1's pass %s at basis: %+v", route.name, recorded.ID, k1)
				}
			}
			before, sentBefore = kinds.count(), len(github.Requests())
			wantPassAtBasis()
			wantPath := "/repos/acme/widgets/compare/" + headCommit + "..." + mergeCommit
			sent := github.Requests()[sentBefore:]
			compares := 0
			for _, request := range sent {
				switch {
				case request.Method == http.MethodGet && request.Path == wantPath:
					compares++
				case request.Method == http.MethodGet && request.Path == "/repos/acme/widgets/installation":
				case request.Method == http.MethodPost && request.Path == "/app/installations/77/access_tokens":
				default:
					t.Errorf("%s: the comparison sent an unexpected GitHub request: %+v", route.name, request)
				}
			}
			if compares != 1 {
				t.Fatalf("%s: GitHub took %d fixed comparisons, want one GET %s (all requests: %+v)", route.name, compares, wantPath, sent)
			}
			callers := kinds.since(before)
			if len(callers) != len(sent) {
				t.Fatalf("%s: GitHub took %d requests, but the counter saw %d: %q", route.name, len(sent), len(callers), callers)
			}
			for _, caller := range callers {
				if caller != ResultsCaller {
					t.Errorf("%s: the read's calls to GitHub count under %q; want every one under %q", route.name, callers, ResultsCaller)
				}
			}
			before, sentBefore = kinds.count(), len(github.Requests())
			wantPassAtBasis()
			if sent, counted := len(github.Requests())-sentBefore, kinds.count()-before; sent != 0 || counted != 0 {
				t.Fatalf("%s: the second read sent GitHub %d requests and counted %d, want zero of each", route.name, sent, counted)
			}
		})
	}
}

type failingCIEvidence struct{}

func (failingCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, errors.New("the database did not answer")
}

// TestAFailedReadOfTheRecordReadsUnreadInBothRoutes: a read Dispatch could not make is no verdict.
// On a server whose every read of its CI record fails (Deps.CIEvidence), c1, a check CI proves at
// #70's head, reads unread for read_failed in both routes, its detail naming the head and the
// read's error, with no result and a pass that stands unknown, never a pass and never a fail; GitHub
// is asked for no CI in its place; and the read writes the cause line of that read, naming the
// record, the repository, the head and the error. Mutants: a failed read of the record taken for a
// head with no runs (c1 absent; fails); a failed read answered from GitHub (a CI read of GitHub;
// fails); the failed read writing no cause (no cause line; fails).
func TestAFailedReadOfTheRecordReadsUnreadInBothRoutes(t *testing.T) {
	t.Parallel()
	options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.ciEvidence = failingCIEvidence{}
	logged := &logtest.Buffer{}
	options.logger = slog.New(slog.NewJSONHandler(logged, nil))
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, "acme/widgets")
	issue := issueInRepository(t, handler, "RESCU", "acme/widgets", "A record that cannot be read")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	head := ciRecordSHA(70)
	writeHead(t, database, "acme/widgets", 70, head, "open", issue.Key)
	for _, route := range ciReadsRoutes {
		checks, lines, logID := route.checksLogged(t, handler, logged, issue.Key)
		c1 := checks["c1"]
		assertCI(t, c1, ciCheckRun, model.CIStateUnread, ciCaseReadFailed, ciUnconcludedLineOf("c1", ciCheckRun, ciCaseReadFailed))
		for _, words := range []string{"Dispatch could not read its CI record of acme/widgets#70 at " + head, "the database did not answer"} {
			if !strings.Contains(c1.CI.Detail, words) {
				t.Fatalf("%s: c1's detail %q does not carry %q", route.name, c1.CI.Detail, words)
			}
		}
		if len(c1.Results) != 0 || c1.PassStands.Answer != model.PassStandsUnknown {
			t.Fatalf("%s: c1 holds %+v and pass_stands %+v, want no result and pass_stands unknown", route.name, c1.Results, c1.PassStands)
		}
		wantCause(t, lines, logID, causeWant{dependencyCIRecord, map[string]any{"repo": "acme/widgets", "commit": head}, "the database did not answer"})
	}
	requireNoCIReadOfGitHub(t, github, "the reads of a record that cannot be read")
}

type gapCIEvidence struct {
	gap cievents.Gap
}

func (e gapCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{
		Known: true,
		Runs: []cievidence.CheckRun{{
			ID: 411, AppID: 15368, AppSlug: "github-actions", Name: ciCheckRun, Status: cievidence.RunCompleted,
			Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: 41,
		}},
		Missing: []cievents.Gap{e.gap},
	}, nil
}

// TestAFailedReadOfGitHubTheRecordHoldsIsTheCauseOfTheUnreadItLeaves: at #70's head Dispatch's CI
// record holds a passing go-test run of GitHub Actions suite 41 and a gap of that suite. Where the
// gap is a read of GitHub the record holds as failed, GitHub's 404 or 410 to a read of the suite or
// the CI repair's read of it given up, c1 reads unread for read_failed in both routes and the read
// writes a cause line naming the head's check runs, acme/widgets, the head and that failed read.
// Control: where the gap is no failed read (suite 41 has not completed), c1 reads unread alike and
// the read writes no such line. Mutant: the selection dropping the failed read (no line; fails).
func TestAFailedReadOfGitHubTheRecordHoldsIsTheCauseOfTheUnreadItLeaves(t *testing.T) {
	t.Parallel()
	head := ciRecordSHA(70)
	for _, row := range []struct {
		reason, says string
		failedRead   bool
	}{
		{cievents.GapGone, "GitHub answered 404 or 410 to a read of check suite 41", true},
		{cievents.GapRepairGaveUp, "the CI repair gave up its read of check suite 41", true},
		{cievents.GapSuiteRunning, "", false},
	} {
		t.Run(row.reason, func(t *testing.T) {
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.ciEvidence = gapCIEvidence{gap: cievents.Gap{SuiteID: 41, Reason: row.reason}}
			logged := &logtest.Buffer{}
			options.logger = slog.New(slog.NewJSONHandler(logged, nil))
			handler, database, _, _ := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "RESGF", "acme/widgets", "A failed read the record holds")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
			writeHead(t, database, "acme/widgets", 70, head, "open", issue.Key)
			fields := map[string]any{"repo": "acme/widgets", "commit": head}
			for _, route := range ciReadsRoutes {
				checks, lines, logID := route.checksLogged(t, handler, logged, issue.Key)
				assertCI(t, checks["c1"], ciCheckRun, model.CIStateUnread, ciCaseReadFailed, ciUnconcludedLineOf("c1", ciCheckRun, ciCaseReadFailed))
				if row.failedRead {
					wantCause(t, lines, logID, causeWant{dependencyCheckRuns, fields, row.says})
					continue
				}
				if found := causeLines(lines, logID, causeWant{dependencyCheckRuns, fields, ""}); len(found) != 0 {
					t.Errorf("%s: a gap that is no failed read wrote the cause lines %v", route.name, found)
				}
			}
		})
	}
}

// TestAResultsReadLogsTheCIHeadsItRead: c1, a check CI proves, is read at three open heads: #70 at
// H1, whose record is whole; #71 at H2, whose record holds a passing run of a suite that never
// completed, a gap; and #72 at H3, which the record holds no row of. Each route's request line names
// ci_heads_whole=1, ci_heads_not_whole=1, ci_heads_unknown=1 and ci_heads_failed=0
// (accesslog.NoteCIHeads). On a server whose every read of the record fails, the line of a read of
// one head names ci_heads_failed=1 and 0 for the rest. Mutants: readCIRecordAt not calling
// accesslog.NoteCIHeads (no such field on the line; fails); a head with a gap counted whole, or a
// head with no row counted not whole (fails).
func TestAResultsReadLogsTheCIHeadsItRead(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	logged := captureLog(t)
	lineOf := func(t *testing.T, handler http.Handler, route ciReadsRoute, issue string) []string {
		t.Helper()
		before := len(accessLines(t, logged))
		if response := dispatchRequest(t, handler, http.MethodGet, route.path(issue), nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", route.name, response.Code, response.Body.String())
		}
		return strings.Fields(requestLineSince(t, logged, before, http.MethodGet, route.pattern))
	}
	wantFields := func(t *testing.T, route ciReadsRoute, fields []string, want ...string) {
		t.Helper()
		for _, field := range want {
			if !slices.Contains(fields, field) {
				t.Errorf("%s: the request line names no %s: %s", route.name, field, strings.Join(fields, " "))
			}
		}
	}

	t.Run("a whole head, a head with a gap and a head with no row", func(t *testing.T) {
		handler, database, rig, _ := resultsGitHubCI(t)
		issue := issueInRepository(t, handler, "RESCH", "acme/widgets", "The CI heads a read logs")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
		h1, h2, h3 := ciRecordSHA(70), ciRecordSHA(71), ciRecordSHA(72)
		writeHead(t, database, "acme/widgets", 70, h1, "open", issue.Key)
		writeHead(t, database, "acme/widgets", 71, h2, "open", issue.Key)
		writeHead(t, database, "acme/widgets", 72, h3, "open", issue.Key)
		deliverCIRuns(t, rig, "acme/widgets", h1, []map[string]any{completedRun(701, ciCheckRun, "success")})
		deliverCIRunsAlone(t, rig, "acme/widgets", h2, []map[string]any{completedRun(711, ciCheckRun, "success")})
		for _, route := range ciReadsRoutes {
			wantFields(t, route, lineOf(t, handler, route, issue.Key),
				"ci_heads_whole=1", "ci_heads_not_whole=1", "ci_heads_unknown=1", "ci_heads_failed=0")
		}
	})

	t.Run("a head whose record read fails", func(t *testing.T) {
		options, _ := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
			func(string, string) (int, string) { return http.StatusOK, "diverged" })
		options.ciEvidence = failingCIEvidence{}
		handler, database, _, _ := newRegisteredTestServer(t, options)
		issue := issueInRepository(t, handler, "RESCF", "acme/widgets", "A failed read of the record")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
		writeHead(t, database, "acme/widgets", 70, ciRecordSHA(70), "open", issue.Key)
		for _, route := range ciReadsRoutes {
			wantFields(t, route, lineOf(t, handler, route, issue.Key),
				"ci_heads_whole=0", "ci_heads_not_whole=0", "ci_heads_unknown=0", "ci_heads_failed=1")
		}
	})
}

// TestAGapReadsUnreadAtTheNamesItTouchesAlone: at #7's head Dispatch's record holds a passing
// go-test run of GitHub Actions suite 41, whole, and a passing lint run of suite 42, whose suite
// never completed: a gap of suite 42. In both routes c2 (ci_check lint) reads unread for
// read_failed, its detail naming the gap (Dispatch's CI record does not hold every fact of the runs
// named lint, as check suite 42 has not completed), with no result, while c1 (ci_check go-test),
// whose name only the whole suite holds, passes from its run. Mutants: a gap read head-wide, every
// name of the head unread (c1 fails to pass; fails); the gap left out of the selection (c2 passes
// from lint's run; fails).
func TestAGapReadsUnreadAtTheNamesItTouchesAlone(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESGP", "acme/widgets", "A gap of one name")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("c1", ciCheckKept)+"\n"+ciCheckBlock("c2", `negative_control="`+ciCheckNegativeControl+`" ci_check="lint"`))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	suite := func(run map[string]any, id int64) map[string]any {
		run["check_suite"] = map[string]any{"id": id}
		return run
	}
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{suite(completedRun(411, ciCheckRun, "success"), 41)})
	deliverCIRunsAlone(t, rig, "acme/widgets", headCommit, []map[string]any{suite(completedRun(421, "lint", "success"), 42)})
	for _, route := range ciReadsRoutes {
		checks := route.checks(t, handler, issue.Key)
		c1, c2 := checks["c1"], checks["c2"]
		assertCI(t, c1, ciCheckRun, model.CIStatePass, "success", ciVerdictLineOf("c1", ciCheckRun, "pass", headCommit))
		if len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:411" {
			t.Fatalf("%s: c1 holds %+v, want the one result derived from go-test's run 411", route.name, c1.Results)
		}
		assertCI(t, c2, "lint", model.CIStateUnread, ciCaseReadFailed, ciUnconcludedLineOf("c2", "lint", ciCaseReadFailed))
		for _, words := range []string{"does not hold every fact of the runs named lint", "check suite 42 has not completed"} {
			if !strings.Contains(c2.CI.Detail, words) {
				t.Fatalf("%s: c2's detail %q does not name the gap (%q)", route.name, c2.CI.Detail, words)
			}
		}
		if len(c2.Results) != 0 || c2.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("%s: c2 holds %+v and pass_stands %+v, want no result and no pass", route.name, c2.Results, c2.PassStands)
		}
	}
	requireNoCIReadOfGitHub(t, github, "the reads of a head with a gap")
}

var ciApprovalCheck = mergewindow.ApprovalCheck{Name: "Legion verification", AppID: 5341240}

// TestTheApprovalChecksOwnRunIsNoCIEvidence: c1's ci_check is Legion verification, and the CI
// checks map of acme/widgets gives that name App 5341240 (apps), so a run of that App is the one
// the selection reads for it. At #7's head Dispatch's record holds a Legion verification success of
// App 5341240, whole. On a server whose Dispatch checks name that App's run as the approval check
// (testServerOptions.dispatchChecks), both routes read c1 absent, no result and no pass, its detail
// ending "a run Dispatch writes proves no check."; on a server that names none, the same record
// passes c1 from that run, so the absence is the list's alone. Mutant: SelectionInput keeping the
// runs Dispatch writes (c1 passes on the first server; fails).
func TestTheApprovalChecksOwnRunIsNoCIEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		dispatch cievents.DispatchChecks
		written  bool
	}{
		{"the approval check named as Dispatch's", cievents.DispatchChecks{Approval: ciApprovalCheck}, true},
		{"no check named as Dispatch's", cievents.DispatchChecks{}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.ciRecord, options.dispatchChecks = newCIRecordRig(t), row.dispatch
			handler, database, _, served := newRegisteredTestServer(t, options)
			probeGitHubOf(t, served, "acme/widgets")
			issue := issueInRepository(t, handler, "RESAP", "acme/widgets", "The approval check's own run")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+ciApprovalCheck.Name+`"`))
			storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, map[string]int64{ciApprovalCheck.Name: ciApprovalCheck.AppID}, nil)
			writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
			run := completedRun(81, ciApprovalCheck.Name, "success")
			run["app"] = map[string]any{"id": ciApprovalCheck.AppID, "slug": "legion-verification"}
			deliverCIRuns(t, options.ciRecord, "acme/widgets", headCommit, []map[string]any{run})
			for _, route := range ciReadsRoutes {
				c1 := route.checks(t, handler, issue.Key)["c1"]
				if !row.written {
					if c1.CI == nil || c1.CI.State != model.CIStatePass || len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:81" {
						t.Fatalf("%s: c1 reads ci %+v with results %+v, want the pass of App %d's run 81",
							route.name, c1.CI, c1.Results, ciApprovalCheck.AppID)
					}
					continue
				}
				assertCI(t, c1, ciApprovalCheck.Name, model.CIStateNoResult, ciCaseAbsent, ciUnconcludedLineOf("c1", ciApprovalCheck.Name, ciCaseAbsent))
				if !strings.HasSuffix(c1.CI.Detail, "a run Dispatch writes proves no check.") {
					t.Fatalf("%s: c1's detail %q does not end saying a run Dispatch writes proves no check", route.name, c1.CI.Detail)
				}
				if len(c1.Results) != 0 || c1.PassStands.Answer == model.PassStandsYes {
					t.Fatalf("%s: c1 holds %+v and pass_stands %+v, want no result and no pass", route.name, c1.Results, c1.PassStands)
				}
			}
			requireNoCIReadOfGitHub(t, github, "the reads of the approval check's own run")
		})
	}
}
