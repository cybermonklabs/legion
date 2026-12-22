package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/testreport"
)

type testReportRead struct {
	candidates testReportHeads
	heads      []delivery.AttributedHead
	doc        checkapply.Doc
	project    string
}

func reportCheckDoc(checks []displaymodel.CheckBlock) checkapply.Doc {
	blocks := checkapplyChecks(checks)
	for i := range blocks {
		blocks[i].When = docs.CheckWhenBeforeMerge
	}
	return checkapply.DocOf(blocks)
}

func mayUseTestReports(check displaymodel.CheckBlock) bool {
	_, valid := checkapply.RepoScope(check.CIRepo)
	return valid && !readsTheLiveDeploy(check) && !docs.CarriesCICheck(docs.CheckAttributesOfBlock(check))
}

type reportTarget struct {
	repo, commit  string
	exactFormer   bool
	exactEvidence bool
	merged        bool
	open          bool
}

func (r testReportRead) declared(ctx context.Context, q queryer, check displaymodel.CheckBlock, target reportTarget) (testReportCandidate, []string, error) {
	if len(r.candidates) == 0 || !mayUseTestReports(check) {
		return testReportCandidate{}, nil, nil
	}
	// Match the same attributed PR and check scope as the comparison, not just a matching SHA.
	eligible := func(candidate testReportCandidate) bool {
		if target.repo != "" && !strings.EqualFold(candidate.repo, target.repo) {
			return false
		}
		if target.exactFormer {
			if !candidate.former || candidate.commit != target.commit {
				return false
			}
		} else if target.exactEvidence {
			if candidate.commit != target.commit {
				return false
			}
		} else if target.commit != "" && candidate.head.commit != target.commit {
			return false
		}
		return slices.ContainsFunc(r.heads, func(head delivery.AttributedHead) bool {
			return reportHeadKey(head) == candidate.head && testReportBranchScope(r.doc, check.BlockID, head.Repo)(head.ApplicabilityBranch())
		})
	}
	candidate, list, err := r.candidates.declarations(ctx, q, check.IssueKey, r.project, eligible, func(repo string) func(string) bool {
		return testReportBranchScope(r.doc, check.BlockID, repo)
	})
	return candidate, list[check.BlockID], err
}

type testReportEvidence struct {
	declared []string
	answer   testreport.Answer
}

func (r testReportRead) decide(ctx context.Context, q queryer, check displaymodel.CheckBlock, target reportTarget) (testReportEvidence, error) {
	candidate, declared, err := r.declared(ctx, q, check, target)
	if err != nil || len(declared) == 0 {
		return testReportEvidence{}, err
	}
	basis := candidate.basis()
	switch {
	case check.When != docs.CheckWhenBeforeMerge && (target.open || candidate.headOpen || candidate.kind == "pull_request"):
		return testReportEvidence{declared: declared, answer: testreport.Answer{Reason: "No report has tested the merge."}}, nil
	case target.commit != "" && !target.exactEvidence && (!target.merged || candidate.kind == "pull_request"):
		basis = testreport.PullRequestHead(candidate.repo, target.commit)
	}
	answer, err := testreport.Decide(ctx, q, check.IssueKey, check.BlockID, check.Version,
		basis.WithProject(r.project).WithRepositoryIdentity(candidate.repositoryID, candidate.repositoryOwnerID).
			WithBranchScope(testReportBranchScope(r.doc, check.BlockID, candidate.repo)))
	return testReportEvidence{declared: declared, answer: answer}, err
}

func (e testReportEvidence) state(basis model.CheckBasis) (model.PassStandsSubject, string) {
	state := model.PassStandsSubject{Basis: basis, Answer: model.PassStandsNo, Reason: model.PassSubjectReasonNoResult}
	switch e.answer.State {
	case "pass":
		state.Answer, state.Reason, state.Roles = model.PassStandsYes, "", []string{ciResultRole}
		return state, "test_pass"
	case "fail":
		state.Reason = model.PassSubjectReasonFail
		return state, "test_fail"
	case "unknown":
		state.Answer, state.Reason = model.PassStandsUnknown, model.PassStandsReasonPassAndFail
		return state, "test_unknown"
	case "stale":
		return state, "test_stale"
	default:
		return state, "test_not_run"
	}
}

func testReportNotice(tests []string) string {
	return "Dispatch kept this result but does not count it because these tests declare the check: " + strings.Join(tests, ", ") + "."
}

func testReportTests(tests []testreport.Test) []model.CheckReportTest {
	wire := make([]model.CheckReportTest, len(tests))
	for i, test := range tests {
		wire[i] = model.CheckReportTest{TestID: test.TestID, Outcome: test.Outcome, Revision: test.Revision, Freshness: test.Freshness}
	}
	return wire
}

func (e testReportEvidence) report() *model.CheckReport {
	a := e.answer
	report := &model.CheckReport{
		RunID: a.RunID, RunAttempt: a.RunAttempt, RunKind: a.RunKind,
		Tests: testReportTests(a.Tests), MissingTests: a.MissingTests, Reason: a.Reason,
	}
	if a.RunID > 0 && a.RunAttempt > 0 {
		owner, name, err := refs.ParseGitHubRepo(a.Repository)
		if err == nil {
			report.RunURL = fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/attempts/%d", owner, name, a.RunID, a.RunAttempt)
		}
	}
	if a.State == "none" && len(report.MissingTests) == 0 {
		report.MissingTests = e.declared
	}
	for _, observation := range a.Observations {
		if !observation.AttemptConflict && observation.RunID == a.RunID && observation.RunAttempt == a.RunAttempt && observation.RunKind == a.RunKind && slices.Equal(observation.Tests, a.Tests) {
			continue
		}
		report.History = append(report.History, model.CheckReportObservation{
			ReportID: observation.ReportID, RunID: observation.RunID, RunAttempt: observation.RunAttempt,
			RunKind: observation.RunKind, State: observation.State,
			Tests: testReportTests(observation.Tests), Applicable: observation.Applicable, AttemptConflict: observation.AttemptConflict,
		})
	}
	return report
}

func (r testReportRead) targetAt(repo, commit string) (reportTarget, bool) {
	target := reportTarget{repo: repo, commit: commit}
	for _, head := range r.heads {
		if strings.EqualFold(head.Repo, repo) && head.HeadSHA == commit {
			return target, true
		}
	}
	for _, candidate := range r.candidates {
		if candidate.commit == commit && strings.EqualFold(candidate.repo, repo) {
			target.exactEvidence = true
			return target, true
		}
	}
	return reportTarget{repo: repo}, false
}

func (r testReportRead) recordNotice(ctx context.Context, q queryer, check displaymodel.CheckBlock, repo, commit string) (string, error) {
	target, _ := r.targetAt(repo, commit)
	_, tests, err := r.declared(ctx, q, check, target)
	if len(tests) != 0 {
		return testReportNotice(tests), err
	}
	return "", err
}

func (r testReportRead) compare(ctx context.Context, q queryer, check *displaymodel.CheckBlock, compared *comparison, ownRepo string) error {
	if len(r.candidates) == 0 || !mayUseTestReports(*check) {
		return nil
	}
	if named, ok := compared.namedCommit(); ok {
		target := reportTarget{commit: named.Commit}
		target.exactEvidence = check.When != docs.CheckWhenBeforeMerge || !slices.ContainsFunc(r.heads, func(head delivery.AttributedHead) bool {
			return head.HeadSHA == named.Commit && testReportBranchScope(r.doc, check.BlockID, head.Repo)(head.ApplicabilityBranch())
		})
		evidence, err := r.decide(ctx, q, *check, target)
		if err != nil {
			return err
		}
		if len(evidence.declared) != 0 {
			compared.report = evidence
		}
	} else if check.When != docs.CheckWhenBeforeMerge {
		evidence, err := r.decide(ctx, q, *check, reportTarget{})
		if err != nil {
			return err
		}
		if len(evidence.declared) != 0 {
			compared.report = evidence
		}
	} else {
		for _, head := range compared.subjects {
			evidence, err := r.decide(ctx, q, *check, reportTarget{repo: head.repo, commit: head.basis.Commit, merged: head.basis.Merged})
			if err != nil {
				return err
			}
			if len(evidence.declared) == 0 {
				continue
			}
			if compared.subjectReports == nil {
				compared.subjectReports = make(map[ciHeadKey]testReportEvidence)
			}
			compared.subjectReports[ciHeadKeyOf(head.repo, head.basis.Commit)] = evidence
			if len(compared.report.declared) == 0 || (compared.report.answer.State == "pass" && evidence.answer.State != "pass") {
				compared.report = evidence
			}
		}
	}
	if len(compared.report.declared) != 0 {
		check.Report = compared.report.report()
	}
	return r.markReportResults(ctx, q, check, compared, ownRepo)
}

func (r testReportRead) markReportResults(ctx context.Context, q queryer, check *displaymodel.CheckBlock, compared *comparison, ownRepo string) error {
	if len(check.Results) == 0 {
		return nil
	}
	notices := make(map[ciHeadKey]string)
	for i := range check.Results {
		result := &check.Results[i]
		repo := ownRepo
		if result.CommitRepo != nil {
			repo = *result.CommitRepo
		}
		key := ciHeadKeyOf(repo, result.CommitSHA)
		notice, known := notices[key]
		if !known {
			if evidence, held := compared.subjectReports[key]; held {
				notice = testReportNotice(evidence.declared)
			} else if target, exact := r.targetAt(repo, result.CommitSHA); exact {
				_, tests, err := r.declared(ctx, q, *check, target)
				if err != nil {
					return err
				}
				if len(tests) != 0 {
					notice = testReportNotice(tests)
				}
			}
			notices[key] = notice
		}
		if notice != "" {
			result.NotCounted = notice
		}
	}
	return nil
}

// An empty inventory can replace declarations, but only for a check some report has bound.
// Without such a binding, ordinary results do not depend on pull request attribution.
func hasTestReportBindings(ctx context.Context, q queryer, issue, repo string, blocks []string) (bool, error) {
	if len(blocks) == 0 {
		return false, nil
	}
	var held bool
	err := q.QueryRow(ctx, `select exists (
		select from test_report_bindings b
		where b.issue_key = $1 and b.block_id = any($2::text[])
		and ($3::text = '' or exists (
			select from test_reports r where r.id = b.report_id and lower(r.repository) = lower($3)
		))
	)`, issue, blocks, repo).Scan(&held)
	return held, err
}

func (c *comparisonReader) readTestReports(ctx context.Context, issue string, checks []displaymodel.CheckBlock) (testReportRead, error) {
	var blocks []string
	for _, check := range checks {
		if mayUseTestReports(check) {
			blocks = append(blocks, check.BlockID)
		}
	}
	q := c.server.deps.Store.Pool
	held, err := hasTestReportBindings(ctx, q, issue, "", blocks)
	if err != nil || !held {
		return testReportRead{}, err
	}
	heads, err := c.attributedHeads(ctx, issue)
	if err != nil {
		return testReportRead{}, err
	}
	candidates, project, err := testReportHeadsForIssue(ctx, q, issue, heads)
	if err != nil || len(candidates) == 0 {
		return testReportRead{}, err
	}
	return testReportRead{candidates: candidates, heads: heads, doc: reportCheckDoc(checks), project: project}, nil
}

func (s *server) resultTestReportNotice(ctx context.Context, request resultRequest) (string, error) {
	attributes := request.check.Attributes
	if docs.CarriesCICheck(attributes) || readsTheLiveDeploy(displaymodel.CheckBlock{When: attributes.When, Subject: attributes.Subject}) {
		return "", nil
	}
	if _, valid := checkapply.RepoScope(attributes.CIRepo); !valid {
		return "", nil
	}
	repo := request.repo
	if request.linkedCommitRepo != nil {
		repo = request.linkedCommitRepo
	}
	if repo == nil {
		return "", nil
	}
	q := s.deps.Store.Pool
	held, err := hasTestReportBindings(ctx, q, request.check.IssueKey, *repo, []string{request.check.BlockID})
	if err != nil || !held {
		return "", err
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, q, request.check.IssueKey, delivery.HeadAnswers{})
	if err != nil {
		return "", err
	}
	candidates, project, err := testReportHeadsForIssue(ctx, q, request.check.IssueKey, repositoryHeads(heads, *repo))
	if err != nil || len(candidates) == 0 {
		return "", err
	}
	checks, err := s.checkBlocksIn(ctx, request.check.ArtifactID, nil)
	if err != nil {
		return "", err
	}
	read := testReportRead{candidates: candidates, heads: heads, doc: reportCheckDoc(checks), project: project}
	for _, check := range checks {
		if check.BlockID == request.check.BlockID {
			check.IssueKey = request.check.IssueKey
			return read.recordNotice(ctx, q, check, *repo, request.input.Commit)
		}
	}
	return "", nil
}
