package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testreport"
)

func TestAParentPullRequestReadsOnlyItsOwnFormerReportHeads(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, headRuleVerification)
	const parent = "acme-upstream/widgets"
	writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", "")
	rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, ciJobRepository, parent)
	rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ($1, 70, $2, now()), ($3, 70, $4, now())`, parent, testReportCommit, ciJobRepository, testReportOtherCommit)
	for i, sha := range []string{testReportCommit, testReportOtherCommit} {
		readerTestReport(t, rig.database, sha, "legion/work", int64(i+1),
			readerReportBinding{rig.issue, "k1", "//:one", "pass", 1})
	}
	candidates, err := loadTestReportHeads(t.Context(), rig.database.Pool, []delivery.AttributedHead{{
		Repo: ciJobRepository, PullRepo: parent, Number: 70, HeadSHA: eachHeadH1, Open: true,
	}}, rig.issue, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || !candidates[0].former || candidates[0].commit != testReportCommit || candidates[0].repo != ciJobRepository {
		t.Fatalf("former report heads = %+v; want only the parent's former head %s from repository %s", candidates, testReportCommit, ciJobRepository)
	}
}

type readerReportBinding struct {
	issue, block, test, outcome string
	revision                    int
}

// Seed accepted evidence here so these tests isolate the readers from GitHub run authentication.
func readerTestReport(t *testing.T, database *store.Store, commit, branch string, run int64, bindings ...readerReportBinding) {
	t.Helper()
	readerTestReportKind(t, database, commit, branch, "pull_request", run, bindings...)
}

func readerTestReportKind(t *testing.T, database *store.Store, commit, branch, kind string, run int64, bindings ...readerReportBinding) {
	t.Helper()
	readerTestReportFor(t, database, ciJobProject, ciJobRepository, commit, branch, kind, run, bindings...)
}

func readerTestReportFor(t *testing.T, database *store.Store, project, repo, commit, branch, kind string, run int64, bindings ...readerReportBinding) {
	t.Helper()
	readerTestReportForRepositoryIdentity(t, database, project, repo, commit, branch, kind, 42, 8, run, bindings...)
}

func readerTestReportForRepositoryIdentity(t *testing.T, database *store.Store, project, repo, commit, branch, kind string,
	repositoryID, ownerID, run int64, bindings ...readerReportBinding,
) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var id int64
	if err := tx.QueryRow(ctx, `insert into test_reports
		(project, repository, repository_id, repository_owner_id, commit_sha, run_id, run_attempt, run_kind, payload_sha256, branch)
		values ($6, $1, $7, $8, $2, $3, 1, $5, repeat('a', 64), $4) returning id`,
		repo, commit, run, branch, kind, project, repositoryID, ownerID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, b := range bindings {
		if _, err := tx.Exec(ctx, `insert into test_report_bindings
			(report_id, issue_key, block_id, revision, test_id, outcome, branch)
			values ($1, $2, $3, $4, $5, $6, $7)`, id, b.issue, b.block, b.revision, b.test, b.outcome, branch); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `select check_states_owe_pull_request($1, 70)`, repo); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func wantReportEvent(t *testing.T, rig *checkStatesRig, head, answer, reason, ciCase string) []checkStatesEvent {
	t.Helper()
	events := settleOwed(t, rig)
	wantEvents(t, "test report state", events, stateWant{"k1", head, answer, reason})
	row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, head, "k1")
	if !held || row.state != answer || row.reason != reason || row.ciCase != ciCase || events[0].Payload.CICase != ciCase {
		t.Fatalf("event=%+v, stored=%+v (held %v); want %s/%s/%s", events[0].Payload, row, held, answer, reason, ciCase)
	}
	return events
}

func TestAReportMovesTheStateAtTheFormerAndCurrentHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, headRuleVerification)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	settleOwed(t, rig)
	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 99, readerReportBinding{rig.issue, "k1", "//:one", "pass", 2})
	wantReportEvent(t, rig, eachHeadH2, "no", "no_result", "test_stale")
	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 100, readerReportBinding{rig.issue, "k1", "//:one", "pass", 1})
	wantReportEvent(t, rig, eachHeadH2, "yes", "", "test_pass")
	readerTestReport(t, rig.database, eachHeadH1, "legion/work", 101, readerReportBinding{rig.issue, "k1", "//:one", "fail", 1})
	wantReportEvent(t, rig, eachHeadH1, "no", "fail", "test_fail")
	named := checkOf(t, readResultsAt(t, rig.handler, rig.issue, eachHeadH1), "k1")
	if named.PassStands.Answer != "no" || named.PassStands.Reason != "fail" || named.PassStands.Commit != eachHeadH1 {
		t.Fatalf("explicit former head read = %+v, want no/fail at %s", named.PassStands, eachHeadH1)
	}
	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 102, readerReportBinding{rig.issue, "k1", "//:one", "fail", 1})
	wantReportEvent(t, rig, eachHeadH2, "unknown", "pass_and_fail", "test_unknown")
}

func TestADeclaredHeadIsQuietUntilATestReportEnds(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, headRuleVerification)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	settleOwed(t, rig)
	binding := readerReportBinding{rig.issue, "k1", "//:one", "pass", 1}
	readerTestReport(t, rig.database, eachHeadH1, "legion/work", 100, binding)
	wantReportEvent(t, rig, eachHeadH1, "yes", "", "test_pass")

	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	pending := wantReportEvent(t, rig, eachHeadH2, "no", "no_result", "test_not_run")
	wantQuiet(t, "new head inherited a declaration but not a report", pending, true)
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results?at="+eachHeadH2, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the pending report: %d %s", response.Code, response.Body)
	}
	read := decodeBody[struct {
		Checks []struct {
			Report *struct {
				RunURL       *string  `json:"run_url"`
				MissingTests []string `json:"missing_tests"`
			} `json:"report"`
		} `json:"checks"`
	}](t, response)
	if len(read.Checks) != 1 || read.Checks[0].Report == nil || read.Checks[0].Report.RunURL != nil ||
		!slices.Equal(read.Checks[0].Report.MissingTests, []string{"//:one"}) {
		t.Fatalf("pending report must name the missing test without a run link: %s", response.Body)
	}

	rig.settler = rig.newSettler(t, "settlement after the pending state was published")
	binding.outcome = "not_run"
	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 101, binding)
	terminal := wantReportEvent(t, rig, eachHeadH2, "no", "no_result", "test_not_run")
	wantQuiet(t, "an accepted report ended without running the test", terminal, false)

	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 102, binding)
	wantEvents(t, "a later report gives the same terminal state", settleOwed(t, rig))
}

func TestAnOldHeadsReportArrivingLateChangesOnlyThatHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, headRuleVerification)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH2)
	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 100)
	settleOwed(t, rig)
	readerTestReport(t, rig.database, eachHeadH1, "legion/work", 101, readerReportBinding{rig.issue, "k1", "//:former", "fail", 1})
	wantReportEvent(t, rig, eachHeadH1, "no", "fail", "test_fail")
	current := eachHeadRead(t, rig.handler, rig.issue, "k1", "")
	eachHeadWants(t, "current declaration still omits k1", eachHeadAt(t, current, eachHeadH2), "yes", "")
}

func TestAnAgentResultIsKeptButNotCountedWhileDeclared(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	writeBranchCheckHead(t, rig, 70, wholeIssueRef, eachHeadH1, nil)
	readerTestReport(t, rig.database, eachHeadH1, wholeIssueRef, 100, readerReportBinding{rig.issue, "k1", "//:declares-k1", "not_run", 1})
	response := recordResult(t, rig.handler, rig.issue, resultBody("k1", "pass", eachHeadH1, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("agent result status %d: %s", response.Code, response.Body)
	}
	written := decodeBody[struct {
		Result struct {
			ID         string `json:"id"`
			NotCounted string `json:"not_counted"`
		} `json:"result"`
	}](t, response)
	if written.Result.ID == "" || !strings.Contains(written.Result.NotCounted, "//:declares-k1") {
		t.Fatalf("agent result did not name the declaring test: %s", response.Body)
	}
	check := checkOf(t, readResults(t, rig.handler, rig.issue), "k1")
	if !slices.ContainsFunc(check.Results, func(r displaymodel.CheckResult) bool {
		return r.ID == written.Result.ID && strings.Contains(r.NotCounted, "//:declares-k1")
	}) || check.PassStands.Answer != "no" {
		t.Fatalf("agent pass is not visible but non-counting: %+v, results %+v", check.PassStands, check.Results)
	}
}

func TestARemovedDeclarationReturnsTheCheckToAgentEvidence(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	readerTestReport(t, rig.database, eachHeadH1, "legion/work", 100, readerReportBinding{rig.issue, "k1", "//:removed", "pass", 1})
	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	id := eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH2)
	before := eachHeadRead(t, rig.handler, rig.issue, "k1", "")
	eachHeadWants(t, "missing report does not drop the declaration", eachHeadAt(t, before, eachHeadH2), "no", "no_result")
	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 101)
	after := eachHeadAt(t, eachHeadRead(t, rig.handler, rig.issue, "k1", ""), eachHeadH2)
	eachHeadWants(t, "new report removes the declaration", after, "yes", "")
	if !slices.Equal(after.Results, []string{id}) {
		t.Fatalf("check uses results %v, want stored agent result %s", after.Results, id)
	}
}

func TestACrossIssueBindingOnlyDecidesItsOwnIssue(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, headRuleVerification)
	other := rig.fileIssue(t, "A different issue sharing k1")
	otherBranch := "legion/" + other + "-part"
	rig.upload(t, other, ciCheckBlock("k1", `branches="`+otherBranch+`"`))
	first := headRuleRig{handler: rig.handler, database: rig.database, issue: rig.issue}
	second := headRuleRig{handler: rig.handler, database: rig.database, issue: other}
	writeBranchCheckHead(t, first, 70, wholeIssueRef, eachHeadH1, nil)
	writeBranchCheckHead(t, second, 71, "legion/elsewhere", eachHeadH1, nil)
	readerTestReport(t, rig.database, eachHeadH1, otherBranch, 100, readerReportBinding{other, "k1", "//:other", "pass", 1})
	firstRead := eachHeadRead(t, rig.handler, rig.issue, "k1", "")
	eachHeadWants(t, "the other issue's binding cannot pass ACME-1", eachHeadAt(t, firstRead, eachHeadH1), "no", "no_result")
	outside := checkOf(t, readResults(t, rig.handler, other), "k1")
	if outside.PassStands.Answer != "no" || outside.ComparedNothing != "no_pull_request_on_branches" {
		t.Fatalf("binding counted out of branch scope: %+v", outside)
	}
	writeBranchCheckHead(t, second, 72, otherBranch, eachHeadH1, nil)
	inScope := eachHeadRead(t, rig.handler, other, "k1", "")
	eachHeadWants(t, "the binding passes the issue and branch it names", eachHeadAt(t, inScope, eachHeadH1), "yes", "")
}

func TestTheResultsReadNamesTheDecidingRunAndTests(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, headRuleVerification)
	rig.upload(t, rig.issue, strings.ReplaceAll(headRuleVerification, "The server builds at the head.", "The released server builds at the head."))
	initial := checkOf(t, readResults(t, rig.handler, rig.issue), "k1")
	if initial.Version <= 1 {
		t.Fatalf("fixture did not move check revision: %d", initial.Version)
	}
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	settleOwed(t, rig)
	readerTestReport(t, rig.database, eachHeadH1, "legion/work", 101,
		readerReportBinding{rig.issue, "k1", "//:fresh-pass", "pass", initial.Version},
		readerReportBinding{rig.issue, "k1", "//:stale-fail", "fail", initial.Version - 1})
	wantReportEvent(t, rig, eachHeadH1, "no", "fail", "test_fail")
	type reportedTest struct {
		TestID    string `json:"test_id"`
		Outcome   string `json:"outcome"`
		Revision  int    `json:"revision"`
		Freshness string `json:"freshness"`
	}
	type readCheck struct {
		Block      string `json:"block_id"`
		PassStands struct {
			Answer string `json:"answer"`
		} `json:"pass_stands"`
		Report *struct {
			RunID      int64          `json:"run_id"`
			RunAttempt int            `json:"run_attempt"`
			RunKind    string         `json:"run_kind"`
			RunURL     string         `json:"run_url"`
			Tests      []reportedTest `json:"tests"`
			History    []struct {
				RunID int64          `json:"run_id"`
				Tests []reportedTest `json:"tests"`
			} `json:"history"`
		} `json:"report"`
	}
	v1 := "/api/v1/issues/" + rig.issue + "/results"
	readAt := func(path string) readCheck {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s status %d: %s", path, response.Code, response.Body)
		}
		read := decodeBody[struct {
			Checks []readCheck `json:"checks"`
			Items  []readCheck `json:"items"`
		}](t, response)
		if strings.HasPrefix(path, "/api/v2/") {
			read.Checks = read.Items
		}
		if len(read.Checks) != 1 || read.Checks[0].Block != "k1" || read.Checks[0].Report == nil {
			t.Fatalf("%s has no deciding report for k1: %s", path, response.Body)
		}
		return read.Checks[0]
	}
	for _, path := range []string{v1, "/api/v2/issues/" + rig.issue + "/checks"} {
		report := readAt(path).Report
		if report.RunID != 101 || report.RunAttempt != 1 || report.RunKind != "pull_request" || len(report.Tests) != 2 {
			t.Fatalf("%s has wrong deciding report: %+v", path, report)
		}
		if report.RunURL != "https://github.com/example-org/example-repo/actions/runs/101/attempts/1" {
			t.Fatalf("%s links the failed report to %q", path, report.RunURL)
		}
		for _, test := range report.Tests {
			switch test.TestID {
			case "//:fresh-pass":
				if test.Outcome == "pass" && test.Revision == initial.Version && test.Freshness == "fresh" {
					continue
				}
			case "//:stale-fail":
				if test.Outcome == "fail" && test.Revision == initial.Version-1 && test.Freshness == "stale" {
					continue
				}
			}
			t.Errorf("%s has wrong test outcome, revision or freshness: %+v", path, test)
		}
		if report.Tests[0].TestID == report.Tests[1].TestID {
			t.Errorf("%s repeated a test: %+v", path, report.Tests)
		}
	}

	mergedAt := formerSecond(20)
	head := delivery.PullRequestHead{
		Repo: ciJobRepository, Number: 70, HeadRef: "legion/work", HeadSHA: eachHeadH1, BaseRef: "main",
		IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true, State: "merged",
		MergeCommitSHA: eachHeadMerged, MergedAt: &mergedAt, EventAt: &mergedAt, FromEvent: true,
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, head); err != nil {
		t.Fatal(err)
	}
	seedReaderStagingRun(t, rig.database, ciJobRepository, eachHeadH1, eachHeadMerged, 102)
	readerTestReportKind(t, rig.database, eachHeadMerged, "legion/work", "group", 102,
		readerReportBinding{rig.issue, "k1", "//:stale-fail", "fail", initial.Version - 1})
	if staged := readAt(v1); staged.Report.RunID != 102 || staged.Report.RunKind != "group" {
		t.Fatalf("report = %+v, want the staging report before main reports", staged.Report)
	}
	readerTestReportKind(t, rig.database, eachHeadMerged, "legion/work", "main", 99,
		readerReportBinding{rig.issue, "k1", "//:fresh-pass", "pass", initial.Version},
		readerReportBinding{rig.issue, "k1", "//:stale-fail", "pass", initial.Version})
	merged := readAt(v1)
	if merged.PassStands.Answer != "yes" || merged.Report.RunID != 99 || merged.Report.RunKind != "main" ||
		merged.Report.RunURL != "https://github.com/example-org/example-repo/actions/runs/99/attempts/1" {
		t.Fatalf("merged state = %+v, report %+v, want the main pass without a stale veto", merged.PassStands, merged.Report)
	}
	wantHistory := []reportedTest{{TestID: "//:stale-fail", Outcome: "fail", Revision: initial.Version - 1, Freshness: "stale"}}
	if history := merged.Report.History; len(history) != 1 || history[0].RunID != 102 || !slices.Equal(history[0].Tests, wantHistory) {
		t.Fatalf("merged report history = %+v, want the stale failure from run 102", history)
	}
}

func seedReaderStagingRun(t *testing.T, database *store.Store, repository, head, staged string, run int64) {
	t.Helper()
	var staging string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits)
		values ($1, gen_random_uuid(), gen_random_uuid(), $2,
			jsonb_build_array(jsonb_build_object('number', 70, 'head', $3::text)), $4, '[]')
		returning id::text`, repository, eachHeadH2, head, staged).Scan(&staging); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "bind staging run", `
		insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, sent_at, run)
		values ($1, $2::uuid, 1, 'automation/merge-bot/group', 'start', now(), $3)`, repository, staging, run)
}

func TestAStagingReportLinksItsOwnRepositoryAndNamesMissingTests(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, headRuleVerification)
	const repo = "acme/linked"
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/linked/pull/70")
	writeKnownMergeOnBase(t, rig.database, repo, 70, eachHeadH1, "", "main", eachHeadMerged)
	seedReaderStagingRun(t, rig.database, repo, eachHeadH1, eachHeadMerged, 105)
	testA := testreport.Binding{Issue: rig.issue, Block: "k1", Revision: 1, TestID: "//:a", Outcome: "pass", Branch: "legion/work"}
	testB := testA
	testB.TestID = "//:b"
	for _, row := range []struct {
		attempt int
		digest  string
		tests   []testreport.Binding
	}{
		{1, strings.Repeat("a", 64), []testreport.Binding{testA, testB}},
		{2, strings.Repeat("b", 64), []testreport.Binding{testA}},
	} {
		if _, inserted, err := testreport.Insert(t.Context(), rig.database.Pool, testreport.Report{
			Project: "LINKED", Repository: repo, RepositoryID: 42, RepositoryOwnerID: 8,
			Commit: eachHeadMerged, RunID: 105, RunAttempt: row.attempt, RunKind: "group",
			Branch: "automation/merge-bot/group", PayloadSHA256: row.digest,
		}, row.tests); err != nil || !inserted {
			t.Fatalf("seed staging attempt %d: inserted %t, error %v", row.attempt, inserted, err)
		}
	}
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read linked staging results: %d %s", response.Code, response.Body)
	}
	read := decodeBody[struct {
		Checks []struct {
			PassStands struct {
				Answer string `json:"answer"`
			} `json:"pass_stands"`
			Report *struct {
				RunURL       string   `json:"run_url"`
				MissingTests []string `json:"missing_tests"`
			} `json:"report"`
		} `json:"checks"`
	}](t, response)
	if len(read.Checks) != 1 || read.Checks[0].Report == nil || read.Checks[0].PassStands.Answer != "no" {
		t.Fatalf("partial staging report did not leave the check at no: %s", response.Body)
	}
	report := read.Checks[0].Report
	if report.RunURL != "https://github.com/acme/linked/actions/runs/105/attempts/2" ||
		!slices.Equal(report.MissingTests, []string{"//:b"}) {
		t.Fatalf("partial staging report = %+v, want its exact linked run attempt and missing //:b", report)
	}
}

func TestALiveCheckIsNotProvedByAReportOfItsMergeCommit(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{"production", "graph"} {
		t.Run(subject, func(t *testing.T) {
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "A program that has not deployed",
				ciCheckBlock("k1", `when="after_merge" subject="`+subject+`" program="renderer"`))
			writeKnownMergeOnBase(t, rig.database, "acme/widgets", 70, headCommit, issue, "main", afterMergeM)
			rig.github.carry("main", afterMergeC0, afterMergeM, afterMergeC1)
			rig.github.hold(afterMergeM, afterMergeC1)
			readerTestReportFor(t, rig.database, "ACME", "acme/widgets", afterMergeM, "legion/work", "main", 100,
				readerReportBinding{issue, "k1", "//:code", "pass", 1})
			response := recordResult(t, rig.handler, issue, resultBody("k1", "pass", afterMergeM, map[string]any{"role": "tester"}))
			if response.Code != http.StatusCreated {
				t.Fatalf("record a live agent result: %d %s", response.Code, response.Body)
			}
			recorded := decodeBody[checkResultRecorded](t, response).Result
			if recorded.ID == "" || recorded.NotCounted != "" {
				t.Fatalf("write reported the live result as suppressed: %+v", recorded)
			}
			check := checkOf(t, readResults(t, rig.handler, issue), "k1")
			if check.PassStands.Reason != "no_deploy" || check.PassStands.Answer != "unknown" || check.Report != nil {
				t.Fatalf("live check with no deploy = %+v, report %+v", check.PassStands, check.Report)
			}
			if !slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
				return result.ID == recorded.ID && result.NotCounted == ""
			}) {
				t.Fatalf("live agent result omitted or suppressed by test declaration: %+v", check.Results)
			}
		})
	}
}

func TestAHistoricalAgentResultNamesItsOwnDeclaringTests(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	old := eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	readerTestReport(t, rig.database, eachHeadH1, "legion/work", 100, readerReportBinding{rig.issue, "k1", "//:former", "pass", 1})
	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	readerTestReport(t, rig.database, eachHeadH2, "legion/work", 101, readerReportBinding{rig.issue, "k1", "//:current", "pass", 1})
	check := checkOf(t, readResults(t, rig.handler, rig.issue), "k1")
	if !slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.ID == old && strings.Contains(result.NotCounted, "//:former") && !strings.Contains(result.NotCounted, "//:current")
	}) {
		t.Fatalf("former result %s must name its own declaring tests, got %+v", old, check.Results)
	}
}

func TestAPrivateIssueUsesOnlyItsProjectsTestReports(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	readerTestReport(t, rig.database, eachHeadH1, "legion/work", 100, readerReportBinding{rig.issue, "k1", "//:own", "pass", 1})
	readerTestReportFor(t, rig.database, "OTHER", ciJobRepository, eachHeadH1, "legion/work", "pull_request", 101,
		readerReportBinding{rig.issue, "k1", "//:foreign", "fail", 1})
	readerTestReportFor(t, rig.database, "OTHER", ciJobRepository, eachHeadH1, "legion/work", "pull_request", 102)
	seedExec(t, rig.database, "now-private issue project", `update projects set owner = 'alice', visibility = 'private' where key = 'ACME'`)
	check := checkOf(t, readResults(t, rig.handler, rig.issue), "k1")
	if check.PassStands.Answer != "yes" || check.Report == nil || check.Report.RunID != 100 || len(check.Report.History) != 0 {
		t.Fatalf("private issue uses a foreign declaration, veto, or history row: %+v, report %+v", check.PassStands, check.Report)
	}
}

func TestARepositoryRepinKeepsOldTestReportsOnlyAsHistory(t *testing.T) {
	t.Parallel()
	t.Run("repository ID changes", func(t *testing.T) {
		testRepositoryRepin(t, 84, 8)
	})
	t.Run("only owner ID changes", func(t *testing.T) {
		testRepositoryRepin(t, 42, 9)
	})
}

func testRepositoryRepin(t *testing.T, newRepositoryID, newOwnerID int64) {
	t.Helper()
	rig := newCheckStatesRig(t, headRuleVerification)
	pin := func(project string, id, owner int64) {
		t.Helper()
		seedExec(t, rig.database, "pin the default repository", `
			insert into project_default_repo_ids (project, repo, repo_id, owner_id)
			values ($1, lower($2), $3, $4)
			on conflict (project, repo) do update set repo_id = excluded.repo_id, owner_id = excluded.owner_id`,
			project, ciJobRepository, id, owner)
	}
	const issuer = "OTHER"
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": issuer, "name": "Other report issuer"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the report issuer's project: %d %s", created.Code, created.Body)
	}
	setDefaultRepository(t, rig.handler, issuer, ciJobRepository)
	pin(issuer, 42, 8)
	pin(ciJobProject, 42, 8)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	settleOwed(t, rig)
	binding := readerReportBinding{rig.issue, "k1", "//:one", "fail", 1}
	readerTestReportFor(t, rig.database, issuer, ciJobRepository, eachHeadH1, "legion/work", "pull_request", 103, binding)
	wantReportEvent(t, rig, eachHeadH1, "no", "fail", "test_fail")

	pin(ciJobProject, newRepositoryID, newOwnerID)
	inherited := checkOf(t, readResults(t, rig.handler, rig.issue), "k1")
	if inherited.Report != nil || inherited.PassStands.Answer != "no" {
		t.Fatalf("the old repository still declares the check after the re-pin: %+v, report %+v", inherited.PassStands, inherited.Report)
	}
	binding.outcome = "pass"
	readerTestReportForRepositoryIdentity(t, rig.database, ciJobProject, ciJobRepository, eachHeadH1, "legion/work", "pull_request",
		newRepositoryID, newOwnerID, 101, binding)
	wantReportEvent(t, rig, eachHeadH1, "yes", "", "test_pass")

	requireNewPass := func() {
		t.Helper()
		check := checkOf(t, readResults(t, rig.handler, rig.issue), "k1")
		if check.PassStands.Answer != "yes" || check.Report == nil || check.Report.RunID != 101 {
			t.Fatalf("the re-pinned repository did not decide the pass: %+v, report %+v", check.PassStands, check.Report)
		}
		if !slices.ContainsFunc(check.Report.History, func(old model.CheckReportObservation) bool {
			return old.RunID == 103 && !old.Applicable && len(old.Tests) == 1 && old.Tests[0].Outcome == "fail"
		}) {
			t.Fatalf("the old repository failure must remain non-applicable history: %+v", check.Report.History)
		}
	}
	requireNewPass()

	readerTestReportFor(t, rig.database, issuer, ciJobRepository, eachHeadH1, "legion/work", "pull_request", 104)
	wantEvents(t, "an empty inventory from the old repository cannot remove the declaration", settleOwed(t, rig))
	requireNewPass()
}

func TestAnIssuerRepinResettlesOnlyConsumersOfItsPin(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name          string
		pinned        bool
		state, ciCase string
	}{
		{"consumer uses issuer pin", false, "no", ""},
		{"consumer uses its own pin", true, "yes", "test_pass"},
	} {
		t.Run(example.name, func(t *testing.T) {
			rig := newCheckStatesRig(t, headRuleVerification)
			const issuer = "OTHER"
			if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
				map[string]string{"key": issuer, "name": "Other report issuer"}, "alice"); created.Code != http.StatusCreated {
				t.Fatalf("create issuer: %d %s", created.Code, created.Body)
			}
			setDefaultRepository(t, rig.handler, issuer, ciJobRepository)
			seedExec(t, rig.database, "pin the issuer's default repository",
				`insert into project_default_repo_ids (project, repo, repo_id, owner_id) values ($1, lower($2), 42, 8)`,
				issuer, ciJobRepository)
			if example.pinned {
				seedExec(t, rig.database, "pin the consumer's default repository",
					`insert into project_default_repo_ids (project, repo, repo_id, owner_id) values ($1, lower($2), 42, 8)`,
					ciJobProject, ciJobRepository)
			}
			pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
			settleOwed(t, rig)
			readerTestReportFor(t, rig.database, issuer, ciJobRepository, eachHeadH1, "legion/work", "pull_request", 100,
				readerReportBinding{rig.issue, "k1", "//:one", "pass", 1})
			wantReportEvent(t, rig, eachHeadH1, "yes", "", "test_pass")

			if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
				return specresults.RecordDefaultRepositoryIDs(t.Context(), tx, issuer, ciJobRepository,
					specresults.RepositoryIDs{ID: 42, OwnerID: 9}, true)
			}); err != nil {
				t.Fatal(err)
			}
			if example.pinned {
				wantEvents(t, "the consumer's own pin has not changed", settleOwed(t, rig))
			} else {
				wantReportEvent(t, rig, eachHeadH1, "no", "no_result", "")
			}
			if state, found := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !found ||
				state.state != example.state || state.ciCase != example.ciCase {
				t.Fatalf("stored state after issuer re-pin = %+v (present %v), want %s/%s", state, found, example.state, example.ciCase)
			}
			if check := checkOf(t, readResults(t, rig.handler, rig.issue), "k1"); check.PassStands.Answer != example.state {
				t.Fatalf("direct result after issuer re-pin = %+v, want %s", check.PassStands, example.state)
			}
		})
	}
}
