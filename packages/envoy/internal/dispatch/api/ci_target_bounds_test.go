package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

// formerRepository is a former name of actionsRepository. A run GitHub names by it is a run of a
// repository made under that name after the rename, never of actionsRepository
// (specresults.IsProjectsDefaultRepository).
const formerRepository = "sjawhar/legion"

// mixedCaseRepository is actionsRepository as an owner may spell it.
const mixedCaseRepository = "CyberMonkLabs/Legion"

// renamedProcess is a second Dispatch process on rig's store whose boot read the rename pair
// formerRepository -> actionsRepository, beside rig's own process, which read none: two
// processes of one deployment whose rename maps differ. It verifies the same GitHub Actions
// tokens and reads the same GitHub.
func renamedProcess(t *testing.T, rig *actionsResultsRig) http.Handler {
	t.Helper()
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{
		store:         rig.database,
		renames:       refs.NewRenames([]store.RepoRename{{From: formerRepository, To: actionsRepository}}),
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: rig.github.serve(t),
		actionsTokens: oidc.NewLazyVerifier(rig.issuer.URL(), actionsAudience),
	})
	return handler
}

// setCIReportDefaultRepository sets the project's default repository as a person does, through
// rig's own process, which read no rename pairs and so stores the name as given.
func setCIReportDefaultRepository(t *testing.T, rig *actionsResultsRig, repository string) {
	t.Helper()
	if set := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+actionsProject+"/default-repository", map[string]any{"repo": repository}); set.Code != http.StatusOK {
		t.Fatalf("set %s's default repository to %s: %d %s", actionsProject, repository, set.Code, set.Body.String())
	}
}

// reportWriter is one process and the token of one verified run it is sent.
type reportWriter struct {
	handler http.Handler
	token   string
}

func (w reportWriter) targets(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, w.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, w.token)
}

// keyedTargets is targets under the Idempotency-Key key, as the reporter's client sends each write.
func (w reportWriter) keyedTargets(t *testing.T, body map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the keyed target batch: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+w.token)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	w.handler.ServeHTTP(response, request)
	return response
}

func (w reportWriter) selection(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, w.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, w.token)
}

// storedTargetRows is how many target rows of target at commit are stored under repository's
// exact name, compared without case.
func storedTargetRows(t *testing.T, rig *actionsResultsRig, repository, commit, target string) int64 {
	t.Helper()
	return countRows(t, rig.database, `select count(*) from ci_target_reports h join ci_target_rows r on r.report_id=h.id
		where lower(h.repository)=lower($1) and h.commit_sha=$2 and r.target=$3`, repository, commit, target)
}

// targetBatch is one invocation's complete batch at commit that reports each of labels once:
// PASSED, but for failing, which FAILED.
func targetBatch(commit, invocation string, labels []string, failing string) map[string]any {
	records, summaries := make([]any, 0, len(labels)), make([]any, 0, len(labels))
	for _, label := range labels {
		status := "PASSED"
		if label == failing {
			status = "FAILED"
		}
		records = append(records, map[string]any{
			"id":     map[string]any{"label": label, "configuration": map[string]any{"id": "config"}, "run": 1, "shard": 1, "attempt": 1},
			"status": status, "execution": "executed", "tags": []string{}, "cases": []any{},
		})
		summaries = append(summaries, map[string]any{"label": label, "configuration": "config", "status": status, "runs": 1, "shards": 1, "total": 1})
	}
	return map[string]any{"commit": commit, "unit": "checks", "configuration": "ci", "invocation": invocation, "records": records, "summaries": summaries}
}

func postTargets(t *testing.T, rig *actionsResultsRig, token string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, token)
}

func postSelection(t *testing.T, rig *actionsResultsRig, token string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
}

func requireCIReportStored(t *testing.T, response *httptest.ResponseRecorder, what string) {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: %d %s", what, response.Code, response.Body.String())
	}
}

// requireBoundRefusal requires the refusal of a batch past a stored bound: CAP_EXCEEDED, naming
// the bound's value and the commit.
func requireBoundRefusal(t *testing.T, response *httptest.ResponseRecorder, bound int, commit string) {
	t.Helper()
	code, text := refusalOf(t, response)
	if response.Code != http.StatusBadRequest || code != "CAP_EXCEEDED" || !strings.Contains(text, fmt.Sprint(bound)) || !strings.Contains(text, commit) {
		t.Fatalf("a batch past the %d bound at %s: %d %s", bound, commit, response.Code, response.Body.String())
	}
}

// overflowMarks is every overflow mark of kind at commit stored under repository's exact name,
// compared without case, by target, in order.
func overflowMarks(t *testing.T, rig *actionsResultsRig, kind, repository, commit string) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select target from ci_report_overflow
		where kind=$1 and lower(repository)=lower($2) and commit_sha=$3 order by target`, kind, repository, commit)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var marks []string
	for rows.Next() {
		var target string
		if err := rows.Scan(&target); err != nil {
			t.Fatal(err)
		}
		marks = append(marks, target)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return marks
}

// raceCIReportBound sends count requests at once, each made by send with its index, and returns
// how many were stored; every other one must be refused at bound at commit.
func raceCIReportBound(t *testing.T, count, bound int, commit string, send func(index int) *httptest.ResponseRecorder) int {
	t.Helper()
	start := make(chan struct{})
	var wait sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, count)
	for index := range responses {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			responses[index] = send(index)
		}()
	}
	close(start)
	wait.Wait()
	stored := 0
	for _, response := range responses {
		if response.Code == http.StatusCreated {
			stored++
			continue
		}
		requireBoundRefusal(t, response, bound, commit)
	}
	return stored
}

// targetCapacityRows hold the target route to MaxTargetRows rows of one target at one commit
// under each name GitHub gives a verified run: concurrent batches through two processes whose
// rename maps differ, under the name's case variants, store exactly up to the bound, and a batch
// past it is refused whole and marks every target it carried, once. A former name of the
// repository is another repository, with a capacity and marks of its own.
func targetCapacityRows(t *testing.T) {
	t.Helper()
	t.Run("A8 one name's per-target bound holds exactly across its case variants and two processes with different rename maps, and one more batch is refused whole, marking each target it carried", func(t *testing.T) {
		const full, keyed, carried, room, racing = "//example:checks_test", "//example:keyed_test", "//example:other_test", 4, 12
		rig := newActionsResultsRig(t)
		renamed := renamedProcess(t, rig)
		lower := repositoryTargetToken(t, rig, actionsRepository, actionsPullHead, targetRun{job: "checks", display: "checks", checkRun: 811, runID: targetProbeRun, attempt: 1})
		mixed := repositoryTargetToken(t, rig, mixedCaseRepository, actionsPullHead, targetRun{job: "checks", display: "checks", checkRun: 812, runID: targetProbeRun, attempt: 1})
		writers := []reportWriter{{rig.handler, lower}, {renamed, mixed}, {renamed, lower}, {rig.handler, mixed}}
		send := func(index int, invocation string, labels ...string) *httptest.ResponseRecorder {
			return writers[index%len(writers)].targets(t, targetBatch(actionsPullHead, invocation, labels, ""))
		}
		for index := range citarget.MaxTargetRows - room {
			requireCIReportStored(t, send(index, fmt.Sprintf("bound-%d", index), full), "a batch within the bound")
		}
		stored := raceCIReportBound(t, racing, citarget.MaxTargetRows, actionsPullHead, func(index int) *httptest.ResponseRecorder {
			return send(index, fmt.Sprintf("race-%d", index), full)
		})
		if rows := storedTargetRows(t, rig, actionsRepository, actionsPullHead, full); stored != room || rows != citarget.MaxTargetRows {
			t.Fatalf("racing batches stored %d of %d free rows; the target holds %d rows, want %d", stored, room, rows, citarget.MaxTargetRows)
		}
		for index := range writers {
			requireBoundRefusal(t, send(index, "past-the-bound", full, carried), citarget.MaxTargetRows, actionsPullHead)
			headers := countRows(t, rig.database, "select count(*) from ci_target_reports")
			rows := countRows(t, rig.database, "select count(*) from ci_target_rows")
			if headers != citarget.MaxTargetRows || rows != citarget.MaxTargetRows {
				t.Fatalf("a refused batch partially stored: headers=%d rows=%d, want %d each", headers, rows, citarget.MaxTargetRows)
			}
			if marks := overflowMarks(t, rig, "target", actionsRepository, actionsPullHead); !slices.Equal(marks, []string{full, carried}) {
				t.Fatalf("overflow marks %v, want one for each target the refused batch carried", marks)
			}
		}
		// The reporter's client sends each write under an Idempotency-Key. The keyed layer keeps a
		// refusal past the bound beside the marks its transaction committed: a repeat under the key
		// answers the stored refusal, marks no target again and stores no report.
		keyedBatch := targetBatch(actionsPullHead, "keyed-past-the-bound", []string{full, keyed}, "")
		first := writers[0].keyedTargets(t, keyedBatch, "target-bound-refusal-1")
		requireBoundRefusal(t, first, citarget.MaxTargetRows, actionsPullHead)
		again := writers[0].keyedTargets(t, keyedBatch, "target-bound-refusal-1")
		requireBoundRefusal(t, again, citarget.MaxTargetRows, actionsPullHead)
		if again.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || again.Body.String() != first.Body.String() {
			t.Fatalf("a repeat under the key was not the stored refusal: %s=%q %s, first %s", contracts.IdempotencyReplayedHeader, again.Header().Get(contracts.IdempotencyReplayedHeader), again.Body.String(), first.Body.String())
		}
		headers := countRows(t, rig.database, "select count(*) from ci_target_reports")
		rows := countRows(t, rig.database, "select count(*) from ci_target_rows")
		if headers != citarget.MaxTargetRows || rows != citarget.MaxTargetRows {
			t.Fatalf("a keyed refusal or its repeat stored a report: headers=%d rows=%d, want %d each", headers, rows, citarget.MaxTargetRows)
		}
		marked := []string{full, keyed, carried}
		if marks := overflowMarks(t, rig, "target", actionsRepository, actionsPullHead); !slices.Equal(marks, marked) {
			t.Fatalf("overflow marks %v after a keyed refusal and its repeat, want each target once: %v", marks, marked)
		}
		requireCIReportStored(t, send(1, "later", carried), "a later batch of a marked target under the bound")
		if marks := overflowMarks(t, rig, "target", actionsRepository, actionsPullHead); !slices.Equal(marks, marked) {
			t.Fatalf("a stored batch changed the permanent marks: %v", marks)
		}
		// The default still stored under the former name, as a process that read no rename pairs
		// keeps it, admits that name's runs there. Their rows count, lock and mark under the former
		// name alone, and the process that read the pair refuses them.
		setCIReportDefaultRepository(t, rig, formerRepository)
		former := reportWriter{rig.handler, repositoryTargetToken(t, rig, formerRepository, actionsPullHead, targetRun{job: "checks", display: "checks", checkRun: 813, runID: targetProbeRun, attempt: 1})}
		for index := range citarget.MaxTargetRows {
			requireCIReportStored(t, former.targets(t, targetBatch(actionsPullHead, fmt.Sprintf("former-%d", index), []string{full}, "")), "a former name's batch within its own bound")
		}
		requireBoundRefusal(t, former.targets(t, targetBatch(actionsPullHead, "former-past-the-bound", []string{full}, "")), citarget.MaxTargetRows, actionsPullHead)
		renamedFormer := reportWriter{renamed, former.token}.targets(t, targetBatch(actionsPullHead, "former-renamed", []string{full}, ""))
		if code, _ := refusalOf(t, renamedFormer); renamedFormer.Code != http.StatusForbidden || code != "REPOSITORY_NOT_THE_PROJECTS" {
			t.Fatalf("the process that read the pair took a former name's run: %d %s", renamedFormer.Code, renamedFormer.Body.String())
		}
		for _, repository := range []string{actionsRepository, formerRepository} {
			if rows := storedTargetRows(t, rig, repository, actionsPullHead, full); rows != citarget.MaxTargetRows {
				t.Fatalf("%s holds %d rows of %s, want its own %d", repository, rows, full, citarget.MaxTargetRows)
			}
		}
		if marks := overflowMarks(t, rig, "target", formerRepository, actionsPullHead); !slices.Equal(marks, []string{full}) {
			t.Fatalf("former-name overflow marks %v, want the one target its refused batch carried", marks)
		}
		if marks := overflowMarks(t, rig, "target", actionsRepository, actionsPullHead); !slices.Equal(marks, marked) {
			t.Fatalf("a former name's refusal changed the current name's marks: %v", marks)
		}
	})
}

// selectionCapacityRows hold the selection route to MaxSelectionReports reports at one commit
// under each name GitHub gives a verified run, across configurations: concurrent reports through
// two processes whose rename maps differ, under the name's case variants, store exactly up to
// the bound, and one past it is refused whole and marks the commit, once.
func selectionCapacityRows(t *testing.T) {
	t.Helper()
	t.Run("A8 one name's per-commit selection bound holds exactly across its case variants and two processes with different rename maps, and one more report is refused whole, marking the commit", func(t *testing.T) {
		const room, racing = 4, 12
		rig := newActionsResultsRig(t)
		renamed := renamedProcess(t, rig)
		lowerLink := targetLink{head: actionsPullHead, base: actionsScheduleCommit, tags: []string{}, checkRun: 146600003001}
		mixedLink := lowerLink
		mixedLink.checkRun = 146600003002
		lower := repositorySelectionToken(t, rig, actionsRepository, lowerLink)
		mixed := repositorySelectionToken(t, rig, mixedCaseRepository, mixedLink)
		writers := []reportWriter{{rig.handler, lower}, {renamed, mixed}, {renamed, lower}, {rig.handler, mixed}}
		links := []targetLink{lowerLink, mixedLink, lowerLink, mixedLink}
		send := func(index int) *httptest.ResponseRecorder {
			body := selectionLinkBody(links[index%len(links)])
			body["configuration"] = []string{"", "race", "natslive"}[index%3]
			return writers[index%len(writers)].selection(t, body)
		}
		for index := range citarget.MaxSelectionReports - room {
			requireCIReportStored(t, send(index), "a selection report within the bound")
		}
		stored := raceCIReportBound(t, racing, citarget.MaxSelectionReports, actionsPullHead, send)
		if headers := countRows(t, rig.database, "select count(*) from ci_selection_reports"); stored != room || headers != citarget.MaxSelectionReports {
			t.Fatalf("racing reports stored %d of %d free reports; the commit holds %d, want %d", stored, room, headers, citarget.MaxSelectionReports)
		}
		for index := range writers {
			requireBoundRefusal(t, send(index), citarget.MaxSelectionReports, actionsPullHead)
			headers := countRows(t, rig.database, "select count(*) from ci_selection_reports")
			rows := countRows(t, rig.database, "select count(*) from ci_selection_rows")
			if headers != citarget.MaxSelectionReports || rows != citarget.MaxSelectionReports {
				t.Fatalf("a refused selection partially stored: headers=%d rows=%d, want %d each", headers, rows, citarget.MaxSelectionReports)
			}
			if marks := overflowMarks(t, rig, "selection", actionsRepository, actionsPullHead); !slices.Equal(marks, []string{""}) {
				t.Fatalf("selection overflow marks %q, want the commit's one", marks)
			}
		}
	})
}

// targetChecks is the issue's checks, by block id, as the results route answers a person at the
// pull request's head.
func targetChecks(t *testing.T, rig *actionsResultsRig, issue string) map[string]displaymodel.CheckBlock {
	t.Helper()
	response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read target results: %d %s", response.Code, response.Body.String())
	}
	checks := map[string]displaymodel.CheckBlock{}
	for _, check := range decodeBody[issueCheckResults](t, response).Checks {
		if check.CI == nil || check.CI.Commit != actionsPullHead {
			t.Fatalf("check %s has no target read at the head: %s", check.BlockID, response.Body.String())
		}
		checks[check.BlockID] = check
	}
	return checks
}

func requireTargetState(t *testing.T, check displaymodel.CheckBlock, want string, reasons ...string) {
	t.Helper()
	if check.CI.State != want || (check.PassStands.Answer == "yes") != (want == "pass") {
		t.Fatalf("check %s: %+v (pass stands %q), want %s", check.BlockID, check.CI, check.PassStands.Answer, want)
	}
	for _, reason := range reasons {
		if !strings.Contains(check.CI.Detail, reason) {
			t.Fatalf("check %s's reason omits %q: %+v", check.BlockID, reason, check.CI)
		}
	}
}

// targetBoundRows derive checks from stored evidence at exactly each bound and past it: a refused
// batch's marks give no pass at the head or at a base, but a stored newest failure there still
// decides, and a head report still decides at a commit whose selections are marked.
func targetBoundRows(t *testing.T) {
	t.Helper()
	const passed, failing, carried = "//example:checks_test", "//example:failing_test", "//example:carried_test"
	boundedIssue := func(t *testing.T, rig *actionsResultsRig) string {
		t.Helper()
		var verification strings.Builder
		for _, check := range [][2]string{{"passed", passed}, {"failing", failing}, {"carried", carried}} {
			verification.WriteString(ciCheckBlock(check[0], `ci_target="`+check[1]+`" negative_control="Fail the target."`) + "\n")
		}
		issue := issueOfProject(t, rig.handler, actionsProject, "Bounded target evidence", verification.String())
		writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
		return issue
	}
	bound := fmt.Sprint(citarget.MaxTargetRows)
	t.Run("D14 the per-target bound derives at exactly its rows, and a refused batch leaves each target it carried no pass but keeps a stored failure", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		issue := boundedIssue(t, rig)
		token := targetToken(t, rig, actionsPullHead, targetRun{job: "checks", display: "checks", checkRun: 801, runID: targetProbeRun, attempt: 1})
		for index := range citarget.MaxTargetRows {
			failed := ""
			if index == 0 {
				failed = failing
			}
			requireCIReportStored(t, postTargets(t, rig, token, targetBatch(actionsPullHead, fmt.Sprintf("bound-%d", index), []string{passed, failing}, failed)), "a batch within the bound")
		}
		checks := targetChecks(t, rig, issue)
		requireTargetState(t, checks["passed"], "pass")
		requireTargetState(t, checks["failing"], "fail")
		requireTargetState(t, checks["carried"], "no_result")
		requireBoundRefusal(t, postTargets(t, rig, token, targetBatch(actionsPullHead, "past-the-bound", []string{passed, failing, carried}, "")), citarget.MaxTargetRows, actionsPullHead)
		requireCIReportStored(t, postTargets(t, rig, token, targetBatch(actionsPullHead, "later", []string{carried}, "")), "a later batch of a marked target under the bound")
		checks = targetChecks(t, rig, issue)
		requireTargetState(t, checks["passed"], "no_result", bound, actionsPullHead)
		requireTargetState(t, checks["carried"], "no_result", bound, actionsPullHead)
		requireTargetState(t, checks["failing"], "fail")
	})
	t.Run("D14 a marked base lends no pass, and its stored failure still denies one", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		issue := boundedIssue(t, rig)
		base := fmt.Sprintf("%040x", 4001)
		link := targetLink{head: actionsPullHead, base: base, tags: []string{}, checkRun: 146600004001}
		selection := selectionLinkBody(link)
		selection["universe"] = []any{map[string]any{"label": passed, "tags": []string{}}, map[string]any{"label": failing, "tags": []string{}}}
		selection["not_selected"] = []string{passed, failing}
		requireCIReportStored(t, postSelection(t, rig, selectionToken(t, rig, link), selection), "the head's explicit nonselection")
		token := targetToken(t, rig, base, targetRun{job: "checks", display: "checks", checkRun: 802, runID: targetProbeRun, attempt: 1})
		for index := range citarget.MaxTargetRows {
			failed := ""
			if index == 0 {
				failed = failing
			}
			requireCIReportStored(t, postTargets(t, rig, token, targetBatch(base, fmt.Sprintf("bound-%d", index), []string{passed, failing}, failed)), "a base batch within the bound")
		}
		checks := targetChecks(t, rig, issue)
		requireTargetState(t, checks["passed"], "pass")
		requireTargetState(t, checks["failing"], "no_result", "base target failed")
		if checks["passed"].CI.SelectionBase != base || checks["passed"].CI.SourceCommit != base {
			t.Fatalf("the exact-bound base pass lost its provenance: %+v", checks["passed"].CI)
		}
		requireBoundRefusal(t, postTargets(t, rig, token, targetBatch(base, "past-the-bound", []string{passed, failing}, "")), citarget.MaxTargetRows, base)
		checks = targetChecks(t, rig, issue)
		requireTargetState(t, checks["passed"], "no_result", bound, base)
		requireTargetState(t, checks["failing"], "no_result", "base target failed")
		if checks["passed"].CI.SelectionBase != base {
			t.Fatalf("the marked base's refusal lost its immediate base: %+v", checks["passed"].CI)
		}
	})
	t.Run("D14 the per-commit selection bound derives at exactly its reports, and a refused report blocks borrowing but not a head report", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		issue := targetIssue(t, rig, "")
		base := fmt.Sprintf("%040x", 5001)
		postTargetObservation(t, rig, completeTargetReportBody(base), targetRun{job: "checks", display: "checks", checkRun: 803, runID: targetProbeRun, attempt: 1})
		link := targetLink{head: actionsPullHead, base: base, tags: []string{}, checkRun: 146600005001}
		token := selectionToken(t, rig, link)
		for range citarget.MaxSelectionReports {
			requireCIReportStored(t, postSelection(t, rig, token, selectionLinkBody(link)), "a selection report within the bound")
		}
		if check := readTargetOutcome(t, rig, issue, "pass"); check.CI.SelectionBase != base || check.CI.SourceCommit != base {
			t.Fatalf("the exact-bound selection lost its borrowed pass: %+v", check.CI)
		}
		requireBoundRefusal(t, postSelection(t, rig, token, selectionLinkBody(link)), citarget.MaxSelectionReports, actionsPullHead)
		check := readTargetOutcome(t, rig, issue, "no_result")
		if !strings.Contains(check.CI.Detail, fmt.Sprint(citarget.MaxSelectionReports)) || !strings.Contains(check.CI.Detail, actionsPullHead) {
			t.Fatalf("the marked head's reason omits its bound or commit: %+v", check.CI)
		}
		postTargetObservation(t, rig, completeTargetReportBody(actionsPullHead), targetRun{job: "checks", display: "checks", checkRun: 804, runID: targetProbeRun, attempt: 1})
		if check := readTargetOutcome(t, rig, issue, "pass"); check.CI.SourceCommit != actionsPullHead || check.CI.SelectionBase != "" {
			t.Fatalf("a head report at a selection-marked head did not decide: %+v", check.CI)
		}
	})
	t.Run("D14 a former name's reports, selections and overflow marks neither prove, fail nor block the current repository's head in either process", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		renamed := renamedProcess(t, rig)
		issue := targetIssue(t, rig, "")
		processes := map[string]http.Handler{"the process that read no pair": rig.handler, "the process that read the pair": renamed}
		// The default still stored under the former name admits that name's runs in the process
		// that read no rename pairs: a failing report and a full set of rows at the head, a refused
		// batch's marks there, and an explicit link to a base the former name passed.
		setCIReportDefaultRepository(t, rig, formerRepository)
		former := reportWriter{rig.handler, repositoryTargetToken(t, rig, formerRepository, actionsPullHead, targetRun{job: "checks", display: "checks", checkRun: 821, runID: targetProbeRun, attempt: 1})}
		for index := range citarget.MaxTargetRows {
			failed := ""
			if index == 0 {
				failed = passed
			}
			requireCIReportStored(t, former.targets(t, targetBatch(actionsPullHead, fmt.Sprintf("former-%d", index), []string{passed}, failed)), "a former name's batch within its own bound")
		}
		requireBoundRefusal(t, former.targets(t, targetBatch(actionsPullHead, "former-past-the-bound", []string{passed}, "")), citarget.MaxTargetRows, actionsPullHead)
		formerBase := fmt.Sprintf("%040x", 7001)
		link := targetLink{head: actionsPullHead, base: formerBase, tags: []string{}, checkRun: 146600007001}
		requireCIReportStored(t, reportWriter{rig.handler, repositorySelectionToken(t, rig, formerRepository, link)}.selection(t, selectionLinkBody(link)), "a former name's explicit link")
		formerAtBase := reportWriter{rig.handler, repositoryTargetToken(t, rig, formerRepository, formerBase, targetRun{job: "checks", display: "checks", checkRun: 822, runID: targetProbeRun, attempt: 1})}
		requireCIReportStored(t, formerAtBase.targets(t, completeTargetReportBody(formerBase)), "a former name's base pass")
		for name, process := range processes {
			check := readTargetOutcomeOn(t, process, issue, "no_result")
			if len(check.CI.Reports) != 0 || check.CI.SelectionBase != "" || check.CI.SourceCommit != "" || strings.Contains(check.CI.Detail, fmt.Sprint(citarget.MaxTargetRows)) {
				t.Fatalf("%s read a former name's evidence at the current head: %+v", name, check.CI)
			}
		}
		// The current name's own pass, written through the process that read the pair, decides
		// alone in both processes: no former failure fails it and no former mark withholds it.
		setCIReportDefaultRepository(t, rig, actionsRepository)
		current := reportWriter{renamed, targetToken(t, rig, actionsPullHead, targetRun{job: "checks", display: "checks", checkRun: 823, runID: targetProbeRun, attempt: 1})}
		written := current.targets(t, completeTargetReportBody(actionsPullHead))
		requireCIReportStored(t, written, "the current name's pass")
		id := decodeBody[ciReportStored](t, written).ID
		for name, process := range processes {
			check := readTargetOutcomeOn(t, process, issue, "pass")
			if !slices.Equal(check.CI.Reports, []string{id}) || check.CI.SourceCommit != actionsPullHead || check.CI.SelectionBase != "" || check.CI.CheckRunID != 823 {
				t.Fatalf("%s mixed a former name's evidence into the current pass: %+v", name, check.CI)
			}
		}
	})
}
