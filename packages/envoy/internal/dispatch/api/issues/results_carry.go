package issues

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const resultCarryDescription = "Record a pass carried from an earlier commit. Send check, commit, carried_from, reason (one nonblank line of at most 300 characters), and optionally actor and screenshots. Other members and malformed carries are 400 RESULT_INPUT. " +
	"Dispatch logs each refusal of a body that names role. " +
	"Both distinct commits must be heads or former heads of the same open or merged pull request of the issue (409 CARRY_SOURCE_NOT_IN_PULL_REQUEST). " +
	"The earlier commit must have a standing pass that the caller sees at the current check revision (409 CARRY_SOURCE_HAS_NO_PASS). " +
	"A CI job check is 409 CHECK_PROVED_BY_CI, and a live check is 409 CHECK_CANNOT_BE_CARRIED. " +
	"A check that a test declares at either commit is 409 CHECK_DECLARED_BY_TEST: CI's test reports decide it at each commit. " +
	"The session whose accepted report delivered the earlier commit to its pull request does not carry its pass (409 CARRY_BY_IMPLEMENTER): an implementer does not authorize reuse for its own merge. " +
	"Unlike a fresh result, a carry uses only Dispatch's stored pull request and result records, not GitHub, and copies the earlier pass's run, surface and negative control. " +
	"The copied negative_control must be nonblank (400 NEGATIVE_CONTROL_REQUIRED). " +
	"Dispatch records an ordinary pass at commit, with carried_from and the observed text carried from <earlier commit>: <reason>."

func (s *Server) recordResultCarry(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if write, ok := s.readResultCarry(w, r); ok {
		s.recordCheckResultFrom(w, r, write)
	}
}

func (s *Server) dryRunResultCarry(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if write, ok := s.readResultCarry(w, r); ok {
		s.dryRunCheckResultFrom(w, r, write)
	}
}

func (s *Server) readResultCarry(w http.ResponseWriter, r *http.Request) (checkkit.ResultWrite, bool) {
	input := core.V2Body[checkkit.CarryCheckResultInput](r)
	body := core.V2BodyBytes(r)
	if s.RefuseResultRole(w, r, body, input.Actor, "issue") {
		return checkkit.ResultWrite{}, false
	}
	write, err := input.ResultWrite(body)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return checkkit.ResultWrite{}, false
	}
	return write, true
}

func carryResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.DocumentRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, resultInputInvalidRefusal,
		{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
		{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
		{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
		{Condition: apicode.CarrySourceWithoutStandingPass, Code: apicode.CarrySourceHasNoPass},
		{Condition: apicode.CarryCommitsNotOnSamePullRequest, Code: apicode.CarrySourceNotInPullRequest},
		{Condition: apicode.CarryOfLiveCheck, Code: apicode.CheckCannotBeCarried},
		{Condition: apicode.CarryOfTestDeclaredCheck, Code: apicode.CheckDeclaredByTest},
		{Condition: apicode.CarryByItsImplementer, Code: apicode.CarryByImplementer},
	}...), more...)
}

// PrepareResultCarry checks a carry recorded on issueKey by actor and fills the copied fields of
// input from the earlier commit's standing pass.
func (s *Server) PrepareResultCarry(ctx context.Context, q core.Queryer, issueKey string, actor model.Actor, check ResolvedCheck, input *checkkit.ResultWrite) (*string, error) {
	if docs.CarriesCICheck(check.Attributes) {
		return nil, core.Errorf(apicode.CheckProvedByCI, "check %s names CI job %q, so its pass does not carry; obtain a new result at %s", check.BlockID, check.Attributes.CICheck, input.Commit)
	}
	if check.Attributes.Subject == "production" || check.Attributes.Subject == "graph" {
		return nil, core.Errorf(apicode.CheckCannotBeCarried, "check %s reads a live system; run it again and record a new result", check.BlockID)
	}
	from := *input.CarriedFrom
	shared, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, check.IssueKey, delivery.HeadAnswers{}, nil, &[2]string{from, input.Commit})
	if err != nil {
		return nil, err
	}
	if len(shared) == 0 {
		return nil, core.Errorf(apicode.CarrySourceNotInPullRequest,
			"%s and %s are not known heads of the same open or merged pull request of %s; run the check and record a new result", from, input.Commit, check.IssueKey)
	}
	repo := shared[0].Repo
	if err := s.refuseCarryOfTestDeclaredCheck(ctx, q, check, from, input.Commit); err != nil {
		return nil, err
	}

	atSource := displaymodel.CheckBlock{
		ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256,
		When: docs.CheckWhenBeforeMerge,
	}
	rows, err := q.Query(ctx, checkkit.CheckResultSelect+`
		where check_artifact_id = $1 and check_block_id = $2 and commit_sha = $3
		  and not exists (select from check_result_retractions where result_id = check_results.id)
		order by coalesce(check_results.recorded_at, check_results.created_at) desc, id desc`, check.ArtifactID, check.BlockID, from)
	if err != nil {
		return nil, err
	}
	basis := model.ResultCommitStands{Answer: model.CommitAtBasis}
	for rows.Next() {
		result, err := checkkit.ScanCheckResult(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		result.CommitStands = &basis
		atSource.Results = append(atSource.Results, result)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var words checkkit.CheckWordsMemo
	if err := words.Annotate(ctx, q, &atSource); err != nil {
		return nil, err
	}
	judge := func(at displaymodel.CheckBlock) model.PassStandsSubject {
		return checkkit.SubjectState(at, model.CheckBasis{Commit: from}, repo, false, checkkit.PassAndFailCommits(at), nil)
	}
	state := judge(atSource)
	if seen := core.SeenResults(ctx, atSource.Results); state.Answer == model.PassStandsYes && len(seen) < len(atSource.Results) {
		atSource.Results = seen
		state = judge(atSource)
	}
	if state.Answer != model.PassStandsYes {
		return nil, core.Errorf(apicode.CarrySourceHasNoPass,
			"check %s has no standing pass at %s for its current revision (state %s: %s)", check.BlockID, from, state.Answer, state.Reason)
	}
	if err := refuseCarryByItsImplementer(ctx, q, []string{issueKey, check.IssueKey}, from, core.SessionOf(actor)); err != nil {
		return nil, err
	}
	var source *displaymodel.CheckResult
	if len(state.Results) > 0 {
		for i := range atSource.Results {
			if atSource.Results[i].ID == state.Results[0] {
				source = &atSource.Results[i]
				break
			}
		}
	}
	if source == nil {
		return nil, fmt.Errorf("standing pass of %s at %s was not found in its source rows", check.BlockID, from)
	}
	input.Run, input.Surface, input.NegativeControl = source.Run, source.Surface, source.NegativeControl
	input.Observed = "carried from " + from + ": " + input.Reason
	ownRepo, err := refs.IssueRepository(ctx, q, check.IssueKey)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(repo, core.Deref(ownRepo)) {
		return &repo, nil
	}
	return nil, nil
}

// refuseCarryOfTestDeclaredCheck refuses the carry of a check that a test declares at any of
// commits, in the list of any pull request of the issue that holds the commit and that the check
// applies to: each reads only its own reports, so each is asked.
func (s *Server) refuseCarryOfTestDeclaredCheck(ctx context.Context, q core.Queryer, check ResolvedCheck, commits ...string) error {
	if !checkkit.TestReportsDecide(check.Attributes) {
		return nil
	}
	declared, err := s.declaringTests(ctx, q, check, commits...)
	if err != nil {
		return err
	}
	for index, tests := range declared {
		if len(tests) > 0 {
			return core.Errorf(apicode.CheckDeclaredByTest,
				"check %s is declared at %s by %s, so CI's test reports decide it at each commit and its pass does not carry",
				check.BlockID, commits[index], strings.Join(tests, ", "))
		}
	}
	return nil
}

func (s *Server) declaredNotCounted(ctx context.Context, check ResolvedCheck, commit string) string {
	if !checkkit.TestReportsDecide(check.Attributes) || s.Deps.Store == nil || s.Deps.Attributor == nil {
		return ""
	}
	declared, err := s.declaringTests(ctx, s.Deps.Store.Pool, check, commit)
	if err != nil {
		slog.Warn("dispatch: read the test declarations of a recorded result's check",
			"issue", check.IssueKey, "check", check.BlockID, "commit", commit, "error", err)
		return ""
	}
	if len(declared) == 0 || len(declared[0]) == 0 {
		return ""
	}
	return checkkit.TestReportEvidence{Declared: declared[0]}.NotCounted()
}

// declaringTests answers, for each of commits, the tests that declare check there in the list of
// any pull request of its issue that holds the commit as its head or held it before a push, and
// that the check applies to (checkkit.TestReports.DeclaredAt). It reads the issue's pull requests
// and its Verification document once, and only where some report binds the check at all; else it
// answers nil.
func (s *Server) declaringTests(ctx context.Context, q core.Queryer, check ResolvedCheck, commits ...string) ([][]string, error) {
	reports := checkkit.NewTestReports(q)
	if declares, err := reports.Declares(ctx, check.IssueKey, check.BlockID); err != nil || !declares {
		return nil, err
	}
	doc, err := checkkit.VerificationDocOf(ctx, q, s.Deps.Docs, check.IssueKey)
	if err != nil {
		return nil, err
	}
	reports.Learn(check.IssueKey, doc)
	pulls, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return nil, err
	}
	declared := make([][]string, len(commits))
	for index, commit := range commits {
		heads, err := reports.HeadsAt(ctx, pulls, commit)
		if err != nil {
			return nil, err
		}
		if declared[index], err = reports.DeclaredAt(ctx, check.IssueKey, check.BlockID, heads); err != nil {
			return nil, err
		}
	}
	return declared, nil
}

// refuseCarryByItsImplementer refuses a carry from from when the carrying session filed the accepted
// report that delivered from to a pull request: the report of an attempt of a task that produces
// the work (an implementer or a joiner) in the task workflow of one of issues, at from, on a pull
// request (the one the report names, or else the one its launch was placed on). The implementer of
// the work does not authorize reuse of a pass for its own merge. The session comes from Dispatch's
// stored launch of that report, never from the call. A checker's report at the same commit
// delivered nothing, so its session carries.
func refuseCarryByItsImplementer(ctx context.Context, q core.Queryer, issues []string, from, session string) error {
	if session == "" {
		return nil
	}
	for _, issue := range slices.Compact(slices.Sorted(slices.Values(issues))) {
		w, err := workflowstore.ReadTaskWorkflow(ctx, q, issue)
		if err != nil {
			return fmt.Errorf("read whether session %s delivered %s on %s: %w", session, from, issue, err)
		}
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if a.Report == nil || !(workflowstore.PlanTask{Role: a.Definition.Role, Type: a.Definition.Type}).ProducesWork() || a.Report.Session != session ||
				!strings.EqualFold(a.Report.Commit, from) || workflowstore.ResultPullRequest(a) == nil {
				continue
			}
			return core.Errorf(apicode.CarryByImplementer,
				"session %s filed the accepted report of attempt %s of task %s that delivered %s to its pull request, so it does not carry a pass from %s to its own merge; the tester decides, or the reviewer where there is no tester, or the merger for its merge of the base",
				session, a.ID, a.TaskKey, from, from)
		}
	}
	return nil
}
