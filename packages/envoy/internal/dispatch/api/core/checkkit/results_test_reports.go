package checkkit

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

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
// says that Commit is the pull request's head now, and not only a head a push replaced.
type TestReportHead struct {
	Repo    string
	Number  int
	Commit  string
	Current bool
}

// TestReports reads what CI's test reports say of an issue's checks at its pull request heads,
// through one querier, and keeps each answer for the rest of the read: a head's declaration list,
// a pull request's former heads, an issue's project and a check's answer at a head are each read
// once.
type TestReports struct {
	q        cireport.Querier
	projects map[string]string
	former   map[testReportPull][]string
	lists    map[testReportList]map[string][]string
	answers  map[testReportAnswer]cireport.Answer
}

type testReportPull struct {
	repo   string
	number int
}

type testReportList struct {
	issue string
	head  TestReportHead
}

type testReportAnswer struct {
	issue, block string
	revision     int
	head         TestReportHead
}

// NewTestReports reads test reports through q.
func NewTestReports(q cireport.Querier) *TestReports {
	return &TestReports{
		q: q, projects: map[string]string{}, former: map[testReportPull][]string{},
		lists: map[testReportList]map[string][]string{}, answers: map[testReportAnswer]cireport.Answer{},
	}
}

// Declarations answers the declaration list of issue's checks that holds at head: the list of the
// newest head of its pull request that has a report of the issue's project, in push order, head
// itself first and then each head a push replaced before it, newest first. A later head's list
// never holds at an earlier head. Keys are check block IDs and values their declaring tests. Nil
// means that none of those heads has a report, and an empty list a report that declares none of
// the issue's checks.
func (r *TestReports) Declarations(ctx context.Context, issue string, head TestReportHead) (map[string][]string, error) {
	head.Repo = strings.ToLower(head.Repo)
	key := testReportList{issue: issue, head: head}
	if list, held := r.lists[key]; held {
		return list, nil
	}
	project, err := r.project(ctx, issue)
	if err != nil {
		return nil, err
	}
	older, err := r.olderHeads(ctx, head)
	if err != nil {
		return nil, err
	}
	candidates := make([]cireport.Basis, 0, 1+len(older))
	for _, commit := range append([]string{head.Commit}, older...) {
		candidates = append(candidates, cireport.PullRequestHead(head.Repo, int64(head.Number), commit).WithProject(project))
	}
	list, err := cireport.SelectDeclarations(ctx, r.q, issue, candidates)
	if err != nil {
		return nil, fmt.Errorf("read the test declarations of %s at %s#%d@%s: %w", issue, head.Repo, head.Number, head.Commit, err)
	}
	r.lists[key] = list
	return list, nil
}

// Evidence answers what decides check block of issue, at revision, at head where a test declares
// it there: the declaring tests of the list that holds at head (Declarations) and the answer of
// the reports at head's commit alone. It answers nil where no test declares the check at head.
func (r *TestReports) Evidence(ctx context.Context, issue, block string, revision int, head TestReportHead) (*TestReportEvidence, error) {
	list, err := r.Declarations(ctx, issue, head)
	if err != nil || len(list[block]) == 0 {
		return nil, err
	}
	head.Repo = strings.ToLower(head.Repo)
	key := testReportAnswer{issue: issue, block: block, revision: revision, head: TestReportHead{Repo: head.Repo, Number: head.Number, Commit: head.Commit}}
	answer, held := r.answers[key]
	if !held {
		project, err := r.project(ctx, issue)
		if err != nil {
			return nil, err
		}
		basis := cireport.PullRequestHead(head.Repo, int64(head.Number), head.Commit).WithProject(project)
		if answer, err = cireport.Decide(ctx, r.q, issue, block, revision, basis); err != nil {
			return nil, fmt.Errorf("decide check %s of %s at %s#%d@%s: %w", block, issue, head.Repo, head.Number, head.Commit, err)
		}
		r.answers[key] = answer
	}
	return &TestReportEvidence{Head: head, Declared: list[block], Answer: answer}, nil
}

// HeldEvidence answers the evidence of check block of issue, at revision, at the first of heads,
// all at one commit, whose pull request has a declaration list there, and nil where none of them
// has one or that list does not declare the check.
func (r *TestReports) HeldEvidence(ctx context.Context, issue, block string, revision int, heads []TestReportHead) (*TestReportEvidence, error) {
	for _, head := range heads {
		list, err := r.Declarations(ctx, issue, head)
		if err != nil {
			return nil, err
		}
		if list != nil {
			return r.Evidence(ctx, issue, block, revision, head)
		}
	}
	return nil, nil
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

func (r *TestReports) olderHeads(ctx context.Context, head TestReportHead) ([]string, error) {
	pull := testReportPull{repo: head.Repo, number: head.Number}
	former, held := r.former[pull]
	if !held {
		rows, err := r.q.Query(ctx, `
			select head_sha from pull_request_former_heads
			where lower(repo) = $1 and number = $2
			order by event_at desc nulls last, left_at desc, head_sha`, pull.repo, pull.number)
		if err == nil {
			former, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			return nil, fmt.Errorf("read the former heads of %s#%d: %w", pull.repo, pull.number, err)
		}
		r.former[pull] = former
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
		Tests: make([]displaymodel.CheckReportTest, 0, len(answer.Tests)), MissingTests: answer.MissingTests,
	}
	if answer.RunID != 0 && answer.Repository != "" {
		report.RunURL = fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", answer.Repository, answer.RunID, answer.RunAttempt)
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
	var held []*TestReportEvidence
	if named, atCommit := compared.namedCommit(); atCommit {
		heads, err := c.testReportHeadsAt(ctx, check.IssueKey, named.Commit)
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
			compared.reports = map[CiHeadKey]*TestReportEvidence{}
		}
		compared.reports[ciHeadKeyOf(subject.repo, subject.basis.Commit)] = evidence
		held = append(held, evidence)
	}
	if len(held) == 0 {
		return nil
	}
	shown := held[0]
	if index := slices.IndexFunc(held, func(evidence *TestReportEvidence) bool { return evidence.Answer.State != "pass" }); index >= 0 {
		shown = held[index]
	}
	check.Report = shown.Report()
	for index := range check.Results {
		result := &check.Results[index]
		if result.NotCounted != "" {
			continue
		}
		if at := slices.IndexFunc(held, func(evidence *TestReportEvidence) bool { return evidence.Head.Commit == result.CommitSHA }); at >= 0 {
			result.NotCounted = held[at].NotCounted()
		}
	}
	return nil
}

func (c *ComparisonReader) testReportHeadsAt(ctx context.Context, issue, commit string) ([]TestReportHead, error) {
	if held, read := c.reportHeadsAt[issue]; read {
		return held, nil
	}
	heads, err := c.server.Deps.Attributor.HeadsAttributedTo(ctx, c.server.Deps.Store.Pool, issue, delivery.HeadAnswers{}, nil, &[2]string{commit, commit})
	if err != nil {
		return nil, err
	}
	held := make([]TestReportHead, 0, len(heads))
	for _, head := range heads {
		held = append(held, TestReportHead{Repo: head.RowRepo(), Number: head.Number, Commit: commit, Current: head.HeadSHA == commit})
	}
	if c.reportHeadsAt == nil {
		c.reportHeadsAt = map[string][]TestReportHead{}
	}
	c.reportHeadsAt[issue] = held
	return held, nil
}

func subjectTestReportHead(subject headSubject) TestReportHead {
	head := TestReportHead{Repo: subject.repo, Commit: subject.basis.Commit, Current: true}
	if subject.basis.HeadRepo != "" {
		head.Repo = subject.basis.Repo
	}
	if subject.basis.PullRequest != nil {
		head.Number = *subject.basis.PullRequest
	}
	return head
}
