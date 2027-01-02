package checkkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestReportsDecide reports whether CI's test reports decide a check with these attributes where
// a test declares it: a `before_merge` check of code that names no CI job. A check that names a CI
// job keeps that job's evidence, and one that reads a live system keeps its deploy's.
func TestReportsDecide(check docs.CheckAttributes) bool {
	return (check.When == "" || check.When == docs.CheckWhenBeforeMerge) && !docs.CarriesCICheck(check) &&
		check.Subject != "production" && check.Subject != "graph"
}

// TestReportHead is one commit a pull request has held as its head. Repo is the repository the
// pull request's row is keyed under, where its CI runs and reports, and Number its number. Current
// says that Commit is the pull request's head now, and not only a head a push replaced. ScopeRepo
// and Branch are the repository and branch that decide which checks apply to the pull request
// (checkapply.ChecksForPR): a report tested its own pull request's merge, so it decides only a
// check that applies to that pull request.
type TestReportHead struct {
	Repo      string
	Number    int
	Commit    string
	Current   bool
	ScopeRepo string
	Branch    string
}

// TestReports reads what CI's test reports say of an issue's checks at its pull request heads,
// through one querier, and keeps each read for the rest of the read: the checks of an issue that
// any report binds, the reports of a pull request's commit (cireport.ReadEvidence), a head's
// declaration list, a pull request's former heads, an issue's project and a check's answer at a
// head are each read once. So a settle or a results read reads each commit's reports once, however
// many heads and checks ask for them, and reads nothing more of an issue whose checks no report
// binds. Each reader learns the checks of each issue it asks about (Learn), and the one scope rule
// of applies holds for all of them.
type TestReports struct {
	q        cireport.Querier
	docs     map[string]checkapply.Doc
	bound    map[string]map[string]bool
	projects map[string]string
	former   map[testReportPull][]string
	read     map[testReportCommit]cireport.Evidence
	lists    map[testReportList]map[string][]string
	answers  map[testReportAnswer]cireport.Answer
}

type testReportPull struct {
	repo   string
	number int
}

type testReportCommit struct {
	issue  string
	pull   testReportPull
	commit string
}

type testReportList struct {
	issue string
	head  TestReportHead
}

type testReportAnswer struct {
	block    string
	revision int
	at       testReportCommit
}

// NewTestReports reads test reports through q.
func NewTestReports(q cireport.Querier) *TestReports {
	return &TestReports{
		q: q, docs: map[string]checkapply.Doc{}, bound: map[string]map[string]bool{}, projects: map[string]string{}, former: map[testReportPull][]string{},
		read:  map[testReportCommit]cireport.Evidence{},
		lists: map[testReportList]map[string][]string{}, answers: map[testReportAnswer]cireport.Answer{},
	}
}

// Learn gives the TestReports the checks of issue's Verification document, from which it answers
// which of them apply to a head's pull request (applies). A reader learns an issue's document before
// it asks for the issue's evidence.
func (r *TestReports) Learn(issue string, doc checkapply.Doc) {
	r.docs[issue] = doc
}

// VerificationDocOf answers the checks of issue's Verification document at its approved version
// (CheckBlocksOf), as a reader of test reports learns them (TestReports.Learn), and no checks where
// the issue has no Verification document.
func VerificationDocOf(ctx context.Context, q core.Queryer, documents docs.API, issue string) (checkapply.Doc, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, VerificationDocumentQuery, issue, ""))
	if errors.Is(err, pgx.ErrNoRows) {
		return checkapply.Doc{}, nil
	}
	if err != nil {
		return checkapply.Doc{}, fmt.Errorf("read the Verification document of %s: %w", issue, err)
	}
	blocks, err := CheckBlocksOf(ctx, q, documents, artifact, nil)
	if err != nil {
		return checkapply.Doc{}, fmt.Errorf("read the checks of %s: %w", issue, err)
	}
	return checkapply.DocOf(CheckapplyChecks(blocks)), nil
}

// applies reports whether check block of issue applies to head's pull request, by the repository
// and branch of the pull request (checkapply.ChecksForPR). A report tested its own pull request's
// merge, so a pull request that the check does not apply to decides nothing of it, although it
// holds the commit of one that the check applies to. An issue whose document the reader did not
// learn is an error, not a check that applies nowhere.
func (r *TestReports) applies(issue, block string, head TestReportHead) (bool, error) {
	doc, learned := r.docs[issue]
	if !learned {
		return false, fmt.Errorf("read the test reports of %s: the checks of its Verification document were not learned", issue)
	}
	return slices.Contains(checkapply.ChecksForPR(doc, head.ScopeRepo, head.Branch), block), nil
}

// Declares reports whether any stored report binds a test to check block of issue. Where none
// does, no head's list declares the check, so a caller needs no other read to know that CI's test
// reports do not decide it.
func (r *TestReports) Declares(ctx context.Context, issue, block string) (bool, error) {
	bound, err := r.boundChecks(ctx, issue)
	return bound[block], err
}

func (r *TestReports) boundChecks(ctx context.Context, issue string) (map[string]bool, error) {
	if bound, held := r.bound[issue]; held {
		return bound, nil
	}
	rows, err := r.q.Query(ctx, `select distinct block_id from test_report_bindings where issue_key = $1`, issue)
	var blocks []string
	if err == nil {
		blocks, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s that test reports bind: %w", issue, err)
	}
	bound := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		bound[block] = true
	}
	r.bound[issue] = bound
	return bound, nil
}

// HeadsAt are the heads at commit of those of pulls, pull requests of one issue, that hold commit
// as their head now (Current) or held it before a push, one for each pull request, in the order of
// pulls.
func (r *TestReports) HeadsAt(ctx context.Context, pulls []delivery.AttributedHead, commit string) ([]TestReportHead, error) {
	var heads []TestReportHead
	for _, pull := range pulls {
		head := TestReportHead{Repo: strings.ToLower(pull.RowRepo()), Number: pull.Number, Commit: commit, Current: pull.HeadSHA == commit,
			ScopeRepo: pull.Repo, Branch: pull.ApplicabilityBranch()}
		if slices.ContainsFunc(heads, func(held TestReportHead) bool { return held.Repo == head.Repo && held.Number == head.Number }) {
			continue
		}
		if !head.Current {
			former, err := r.formerHeads(ctx, testReportPull{repo: head.Repo, number: head.Number})
			if err != nil {
				return nil, err
			}
			if !slices.Contains(former, commit) {
				continue
			}
		}
		heads = append(heads, head)
	}
	return heads, nil
}

// Declarations answers the declaration list of issue's checks that holds at head: the lists of the
// reports of its pull request at head and at each head a push replaced before it, folded from the
// oldest to the newest (cireport.FoldDeclarations). A later head's list never holds at an earlier
// head. Keys are check block IDs and values their declaring tests. Nil means that none of those
// heads has a report that binds one of the issue's checks, and an empty list a report that declares
// none of them.
func (r *TestReports) Declarations(ctx context.Context, issue string, head TestReportHead) (map[string][]string, error) {
	head.Repo = strings.ToLower(head.Repo)
	key := testReportList{issue: issue, head: head}
	if list, held := r.lists[key]; held {
		return list, nil
	}
	if bound, err := r.boundChecks(ctx, issue); err != nil || len(bound) == 0 {
		return nil, err
	}
	older, err := r.olderHeads(ctx, head)
	if err != nil {
		return nil, err
	}
	candidates := make([]cireport.Evidence, 0, 1+len(older))
	for _, commit := range append([]string{head.Commit}, older...) {
		evidence, err := r.at(ctx, issue, head, commit)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, evidence)
	}
	list := cireport.FoldDeclarations(candidates)
	r.lists[key] = list
	return list, nil
}

// Evidence answers what decides check block of issue, at revision, at head where a test declares
// it there: the declaring tests of the list that holds at head (Declarations), and the answer of
// the reports at head's commit, which must hold each of those tests (cireport.Evidence.Decide). So
// a report whose list leaves out a test that an earlier head's list declared, at a file that did
// not change, gives no pass (spec R11b). It answers nil where no test declares the check at head,
// and where the check does not apply to head's pull request (applies).
func (r *TestReports) Evidence(ctx context.Context, issue, block string, revision int, head TestReportHead) (*TestReportEvidence, error) {
	head.Repo = strings.ToLower(head.Repo)
	if applies, err := r.applies(issue, block, head); err != nil || !applies {
		return nil, err
	}
	list, err := r.Declarations(ctx, issue, head)
	if err != nil || len(list[block]) == 0 {
		return nil, err
	}
	key := testReportAnswer{block: block, revision: revision, at: testReportCommitOf(issue, head, head.Commit)}
	answer, held := r.answers[key]
	if !held {
		evidence, err := r.at(ctx, issue, head, head.Commit)
		if err != nil {
			return nil, err
		}
		answer = evidence.Decide(block, revision, list[block])
		r.answers[key] = answer
	}
	return &TestReportEvidence{Head: head, Declared: list[block], Answer: answer}, nil
}

// HeldEvidence answers what decides check block of issue, at revision, at the one commit that each
// of heads holds, a head of each pull request of the issue that holds it: each head's evidence
// (Evidence), asked of every pull request the check applies to, since each reads only its own
// reports. The answer that ranks first answers for the commit (heldRank): a fail over reports that
// disagree, those over a stale report, that over a test not run, that over no report, and a pass
// only where every pull request's reports pass; of two that rank alike, the first. So one pull
// request's pass hides no other's fail, nor a lesser answer a greater one. Declared holds each test
// that any of their lists gives the check. It answers nil where no head's list declares the check.
func (r *TestReports) HeldEvidence(ctx context.Context, issue, block string, revision int, heads []TestReportHead) (*TestReportEvidence, error) {
	var held *TestReportEvidence
	var declared []string
	for _, head := range heads {
		evidence, err := r.Evidence(ctx, issue, block, revision, head)
		if err != nil {
			return nil, err
		}
		if evidence == nil {
			continue
		}
		declared = append(declared, evidence.Declared...)
		if held == nil || heldRank(evidence.Answer.State) < heldRank(held.Answer.State) {
			held = evidence
		}
	}
	if held == nil {
		return nil, nil
	}
	answer := *held
	answer.Declared = slices.Compact(slices.Sorted(slices.Values(declared)))
	return &answer, nil
}

// heldRank orders the answers of the pull requests that hold one commit (HeldEvidence): the lowest
// answers for the commit.
func heldRank(state string) int {
	switch state {
	case "fail":
		return 0
	case "unknown":
		return 1
	case "stale":
		return 2
	case "not_run":
		return 3
	case "pass":
		return 5
	}
	return 4
}

// DeclaredAt answers the tests that declare check block of issue at the one commit that each of
// heads holds, in the lists of those of their pull requests that the check applies to
// (Declarations, applies), sorted.
func (r *TestReports) DeclaredAt(ctx context.Context, issue, block string, heads []TestReportHead) ([]string, error) {
	var declared []string
	for _, head := range heads {
		if applies, err := r.applies(issue, block, head); err != nil {
			return nil, err
		} else if !applies {
			continue
		}
		list, err := r.Declarations(ctx, issue, head)
		if err != nil {
			return nil, err
		}
		declared = append(declared, list[block]...)
	}
	return slices.Compact(slices.Sorted(slices.Values(declared))), nil
}

// at reads the reports of head's pull request at commit, with their bindings to issue's checks,
// once for the TestReports.
func (r *TestReports) at(ctx context.Context, issue string, head TestReportHead, commit string) (cireport.Evidence, error) {
	key := testReportCommitOf(issue, head, commit)
	if evidence, held := r.read[key]; held {
		return evidence, nil
	}
	project, err := r.project(ctx, issue)
	if err != nil {
		return cireport.Evidence{}, err
	}
	evidence, err := cireport.ReadEvidence(ctx, r.q, issue, cireport.PullRequestHead(head.Repo, int64(head.Number), commit).WithProject(project))
	if err != nil {
		return cireport.Evidence{}, fmt.Errorf("read the test reports of %s at %s#%d@%s: %w", issue, head.Repo, head.Number, commit, err)
	}
	r.read[key] = evidence
	return evidence, nil
}

func testReportCommitOf(issue string, head TestReportHead, commit string) testReportCommit {
	return testReportCommit{issue: issue, pull: testReportPull{repo: strings.ToLower(head.Repo), number: head.Number}, commit: commit}
}

func (r *TestReports) project(ctx context.Context, issue string) (string, error) {
	if project, held := r.projects[issue]; held {
		return project, nil
	}
	var project string
	if err := r.q.QueryRow(ctx, `select project_key from issues where key = $1`, issue).Scan(&project); err != nil {
		return "", fmt.Errorf("read the project of %s: %w", issue, err)
	}
	r.projects[issue] = project
	return project, nil
}

// formerHeads are the heads that pushes replaced in pull, newest first, read once.
func (r *TestReports) formerHeads(ctx context.Context, pull testReportPull) ([]string, error) {
	if former, held := r.former[pull]; held {
		return former, nil
	}
	rows, err := r.q.Query(ctx, `
		select head_sha from pull_request_former_heads
		where lower(repo) = $1 and number = $2
		order by event_at desc nulls last, left_at desc, head_sha`, pull.repo, pull.number)
	var former []string
	if err == nil {
		former, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return nil, fmt.Errorf("read the former heads of %s#%d: %w", pull.repo, pull.number, err)
	}
	r.former[pull] = former
	return former, nil
}

func (r *TestReports) olderHeads(ctx context.Context, head TestReportHead) ([]string, error) {
	former, err := r.formerHeads(ctx, testReportPull{repo: head.Repo, number: head.Number})
	if err != nil {
		return nil, err
	}
	if head.Current {
		return slices.DeleteFunc(slices.Clone(former), func(commit string) bool { return commit == head.Commit }), nil
	}
	index := slices.Index(former, head.Commit)
	if index < 0 {
		return nil, nil
	}
	return former[index+1:], nil
}

// TestReportEvidence is what decides a check that a test declares at one head: the head, the
// tests that declare the check there and the answer of the reports at that commit.
type TestReportEvidence struct {
	Head     TestReportHead
	Declared []string
	Answer   cireport.Answer
}

// Subject is the state of the check at basis, the head of the evidence, as the reports decide
// it: a pass stands from the role "ci" where they pass, a failing declaring test is a fail,
// reports that disagree leave it unknown, and a stale, incomplete or missing report is no result.
func (e TestReportEvidence) Subject(basis model.CheckBasis) model.PassStandsSubject {
	subject := model.PassStandsSubject{Basis: basis, Answer: model.PassStandsNo, Reason: model.PassSubjectReasonNoResult}
	switch e.Answer.State {
	case "pass":
		subject.Answer, subject.Reason, subject.Roles = model.PassStandsYes, "", []string{"ci"}
	case "fail":
		subject.Reason = model.PassSubjectReasonFail
	case "unknown":
		subject.Answer, subject.Reason = model.PassStandsUnknown, model.PassStandsReasonPassAndFail
	}
	return subject
}

// The CI cases of a check that a test declares, which name the report's answer
// (contracts.CheckCICasesTestReportEnded, and test_not_run of contracts.CheckCICasesNotEnded).
const (
	ciCaseTestPass    = "test_pass"
	ciCaseTestFail    = "test_fail"
	ciCaseTestUnknown = "test_unknown"
	ciCaseTestStale   = "test_stale"
	ciCaseTestNotRun  = "test_not_run"
)

// CICase is the CI case of the check's state at the evidence's head, which names the report's
// answer: test_pass, test_fail, test_unknown where reports disagree, test_stale where a declaring
// test names another revision, and test_not_run where no report holds each declaring test run.
func (e TestReportEvidence) CICase() string {
	switch e.Answer.State {
	case "pass":
		return ciCaseTestPass
	case "fail":
		return ciCaseTestFail
	case "unknown":
		return ciCaseTestUnknown
	case "stale":
		return ciCaseTestStale
	}
	return ciCaseTestNotRun
}

// RunURL is the address of the run attempt that decides the check, and empty where no run does.
func (e TestReportEvidence) RunURL() string {
	if e.Answer.RunID == 0 || e.Answer.Repository == "" {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", e.Answer.Repository, e.Answer.RunID, e.Answer.RunAttempt)
}

// FailedTests names the declaring tests that fail in the report that decides the check, sorted and
// joined by commas. A failed state names them where a failed CI job's state names its job
// (ci_job_name), so a fix task's brief says which tests failed, and its log link names the run.
func (e TestReportEvidence) FailedTests() string {
	var failed []string
	for _, test := range e.Answer.Tests {
		if test.Outcome == "fail" {
			failed = append(failed, test.TestID)
		}
	}
	return strings.Join(slices.Compact(slices.Sorted(slices.Values(failed))), ", ")
}

// NotCounted says why an agent's result of the check at the evidence's head does not count.
func (e TestReportEvidence) NotCounted() string {
	return "tests declare this check at this commit, so CI's test report decides it: " + strings.Join(e.Declared, ", ")
}

// Report is the evidence as the results read shows it (displaymodel.CheckReport).
func (e TestReportEvidence) Report() *displaymodel.CheckReport {
	answer := e.Answer
	report := &displaymodel.CheckReport{
		Commit: e.Head.Commit, PullRequest: e.Head.Number, State: answer.State, Reason: answer.Reason,
		RunID: answer.RunID, RunAttempt: answer.RunAttempt, RunKind: answer.RunKind,
		Workflow: answer.Workflow, Publisher: answer.Publisher, TestedCommit: answer.TestedCommit,
		Tests: make([]displaymodel.CheckReportTest, 0, len(answer.Tests)), MissingTests: answer.MissingTests, RunURL: e.RunURL(),
	}
	for _, test := range answer.Tests {
		report.Tests = append(report.Tests, displaymodel.CheckReportTest{
			TestID: test.TestID, Outcome: test.Outcome, Revision: test.Revision, Freshness: test.Freshness,
		})
	}
	if answer.State == "none" {
		report.MissingTests = slices.Clone(e.Declared)
	}
	return report
}

func (c *ComparisonReader) readTestReports(ctx context.Context, check *displaymodel.CheckBlock, compared *comparison) error {
	if c.testReports == nil || compared.live || !TestReportsDecide(docs.CheckAttributesOfBlock(*check)) {
		return nil
	}
	if declared, err := c.testReports.Declares(ctx, check.IssueKey, check.BlockID); err != nil || !declared {
		return err
	}
	var held []*TestReportEvidence
	if named, atCommit := compared.namedCommit(); atCommit {
		heads, err := c.testReportHeadsAt(ctx, check, named.Commit)
		if err != nil {
			return err
		}
		evidence, err := c.testReports.HeldEvidence(ctx, check.IssueKey, check.BlockID, check.Version, heads)
		if err != nil || evidence == nil {
			return err
		}
		compared.namedReport = evidence
		held = append(held, evidence)
	}
	for _, subject := range compared.subjects {
		evidence, err := c.testReports.Evidence(ctx, check.IssueKey, check.BlockID, check.Version, subjectTestReportHead(subject))
		if err != nil {
			return err
		}
		if evidence == nil {
			continue
		}
		if compared.reports == nil {
			compared.reports = map[testReportSubject]*TestReportEvidence{}
		}
		compared.reports[testReportSubjectOf(subject)] = evidence
		held = append(held, evidence)
	}
	if len(held) != 0 {
		shown := held[0]
		for _, evidence := range held[1:] {
			if heldRank(evidence.Answer.State) < heldRank(shown.Answer.State) {
				shown = evidence
			}
		}
		check.Report = shown.Report()
	}
	return c.markDeclaredResults(ctx, check, held)
}

// markDeclaredResults says of each of check's results why it does not count where tests declare the
// check at its commit: at a head the read decided (held), or at any other commit that a pull request
// of the issue holds or held as its head (TestReports.DeclaredAt), so a result at a former head keeps
// the reason that a read at that commit gives it.
func (c *ComparisonReader) markDeclaredResults(ctx context.Context, check *displaymodel.CheckBlock, held []*TestReportEvidence) error {
	if len(held) > 0 {
		return nil
	}
	declaredAt := make(map[string][]string, len(held))
	for _, evidence := range held {
		declaredAt[evidence.Head.Commit] = append(declaredAt[evidence.Head.Commit], evidence.Declared...)
	}
	for index := range check.Results {
		result := &check.Results[index]
		if result.NotCounted != "" || result.CommitSHA == "" {
			continue
		}
		declared, read := declaredAt[result.CommitSHA]
		if !read {
			heads, err := c.testReportHeadsAt(ctx, check, result.CommitSHA)
			if err != nil {
				return err
			}
			if declared, err = c.testReports.DeclaredAt(ctx, check.IssueKey, check.BlockID, heads); err != nil {
				return err
			}
			declaredAt[result.CommitSHA] = declared
		}
		if len(declared) > 0 {
			result.NotCounted = TestReportEvidence{Declared: slices.Compact(slices.Sorted(slices.Values(declared)))}.NotCounted()
		}
	}
	return nil
}

// testReportHeadsAt are the heads at commit of the pull requests of check's issue that hold it
// (TestReports.HeadsAt), from the one read of the issue's heads that the results read makes. The
// TestReports asks which of them the check applies to.
func (c *ComparisonReader) testReportHeadsAt(ctx context.Context, check *displaymodel.CheckBlock, commit string) ([]TestReportHead, error) {
	heads, err := c.attributedHeads(ctx, check.IssueKey)
	if err != nil {
		return nil, err
	}
	return c.testReports.HeadsAt(ctx, heads, commit)
}

// testReportSubject keys the evidence of a subject of the results read by its pull request as well
// as its repository and commit: two pull requests of one issue can hold one commit, and each reads
// only its own reports.
type testReportSubject struct {
	repo   string
	number int
	commit string
}

func testReportSubjectOf(subject headSubject) testReportSubject {
	head := subjectTestReportHead(subject)
	return testReportSubject{repo: strings.ToLower(head.Repo), number: head.Number, commit: head.Commit}
}

func subjectTestReportHead(subject headSubject) TestReportHead {
	head := TestReportHead{Repo: subject.repo, Commit: subject.basis.Commit, Current: true, ScopeRepo: subject.repo, Branch: subject.branch}
	if subject.basis.HeadRepo != "" {
		head.Repo = subject.basis.Repo
	}
	if subject.basis.PullRequest != nil {
		head.Number = *subject.basis.PullRequest
	}
	return head
}
