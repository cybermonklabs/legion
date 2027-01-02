package results

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const resultCarryDescription = "Record a pass carried from an earlier commit. Send check, commit, carried_from, reason (one nonblank line of at most 300 characters), and optionally actor and screenshots. Other members and malformed carries are 400 RESULT_INPUT. " +
	"Dispatch logs each refusal of a body that names role. " +
	"Both distinct commits must be heads or former heads of the same open or merged pull request of the issue (409 CARRY_SOURCE_NOT_IN_PULL_REQUEST). The target must be its current recorded head. " +
	"The earlier commit must have a standing pass that the caller sees at the current check revision (409 CARRY_SOURCE_HAS_NO_PASS). " +
	"A CI job check is 409 CHECK_PROVED_BY_CI, and a live check is 409 CHECK_CANNOT_BE_CARRIED. " +
	"The agent whose accepted report delivered the work at the source head, directly or through an earlier destination merge, cannot carry its pass (409 CARRY_BY_IMPLEMENTER). " +
	"The conflict worker must confirm that only merges of the destination branch separate the two heads and that Git can recreate each merge from its parents without a conflict or extra edits (409 CARRY_RANGE_NOT_CONFIRMED). The carry copies the earlier pass's run, surface and negative control. " +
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
		{Condition: apicode.CarryWithoutConfirmedRange, Code: apicode.CarryRangeNotConfirmed},
		{Condition: apicode.CarryOfLiveCheck, Code: apicode.CheckCannotBeCarried},
		{Condition: apicode.CarryByItsImplementer, Code: apicode.CarryByImplementer},
	}...), more...)
}

type resultCarryRange struct {
	pull       report.ResultPullRequest
	shared     []report.ResultPullRequest
	resultRepo string
	branch     string
	base       string
}

func (r resultCarryRange) same(other resultCarryRange) bool {
	return r.pull == other.pull && slices.Equal(r.shared, other.shared) && r.resultRepo == other.resultRepo &&
		r.branch == other.branch && r.base == other.base
}

func (r resultCarryRange) pulls() []report.ResultPullRequest {
	return append([]report.ResultPullRequest{r.pull}, r.shared...)
}

type resultCarryProof struct {
	resultCarryRange
	unreachableAuthorCommits map[string]bool
}

func (p resultCarryProof) containsHistoricalCommit(commit string) (bool, error) {
	if p.unreachableAuthorCommits[commit] {
		return false, nil
	}
	return false, core.ErrStaleResolution
}

func (s *Server) readResultCarryRange(ctx context.Context, q core.Queryer, issue, from, head string) (resultCarryRange, error) {
	pulls, err := s.Deps.Attributor.CurrentPullRequestsForCarry(ctx, q, issue, from, head)
	if err != nil {
		return resultCarryRange{}, err
	}
	if len(pulls) == 0 {
		repo, err := s.Deps.Attributor.SharedPullRequestHeadRepo(ctx, q, issue, from, head)
		return resultCarryRange{resultRepo: repo}, err
	}
	pull := pulls[0]
	for _, other := range pulls[1:] {
		if other.RowRepo() != pull.RowRepo() || other.BaseRef != pull.BaseRef {
			return resultCarryRange{}, core.Errorf(apicode.CarryRangeNotConfirmed,
				"cannot carry %s to %s: the target is the head of multiple pull requests with different destinations", from, head)
		}
	}
	r := resultCarryRange{
		pull:       report.ResultPullRequest{Repository: pull.RowRepo(), Number: pull.Number},
		resultRepo: pull.Repo, branch: pull.BaseRef,
	}
	err = q.QueryRow(ctx, carryPullAtHead, r.pull.Repository, r.pull.Number, head, r.branch).Scan(&r.base, &r.pull.RepositoryID, &r.pull.PullID)
	if errors.Is(err, pgx.ErrNoRows) {
		return resultCarryRange{resultRepo: r.resultRepo}, nil
	}
	if err != nil {
		return resultCarryRange{}, err
	}
	for _, other := range pulls[1:] {
		shared := report.ResultPullRequest{Repository: other.RowRepo(), Number: other.Number}
		var base string
		err := q.QueryRow(ctx, carryPullAtHead, shared.Repository, shared.Number, head, r.branch).Scan(&base, &shared.RepositoryID, &shared.PullID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return resultCarryRange{}, err
		}
		r.shared = append(r.shared, shared)
	}
	return r, nil
}

const carryPullAtHead = `
	select case when not base_sha_unordered and base_sha_head = head_sha and base_sha_ref = base_ref
	                   and base_sha_event_at is not distinct from event_at
	            then coalesce(base_sha, '') else '' end,
	       coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
	from pull_request_heads
	where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4
	  and state in ('open', 'merged')`

func (s *Server) confirmResultCarry(ctx context.Context, q core.Queryer, issue string, actor model.Actor, check ResolvedCheck, input *checkkit.ResultWrite, recording bool) (resultCarryProof, error) {
	if err := refuseUncarryableCheck(check, input.Commit); err != nil {
		return resultCarryProof{}, err
	}
	from, head := *input.CarriedFrom, input.Commit
	r, err := s.readResultCarryRange(ctx, q, check.IssueKey, from, head)
	if err != nil {
		return resultCarryProof{}, err
	}
	proof := resultCarryProof{resultCarryRange: r, unreachableAuthorCommits: make(map[string]bool)}
	contains := func(commit string) (bool, error) {
		if proof.unreachableAuthorCommits[commit] {
			return false, nil
		}
		reaches, err := s.carrySourceContains(ctx, r.pull, commit, from)
		if err == nil && !reaches {
			proof.unreachableAuthorCommits[commit] = true
		}
		return reaches, err
	}
	if _, err := s.prepareResultCarry(ctx, q, issue, actor, check, r, input, contains); err != nil {
		return resultCarryProof{}, err
	}
	if recording {
		recordingOpen, checkOpen, err := IssuesOpenForResult(ctx, q, issue, check.IssueKey)
		if err != nil {
			return resultCarryProof{}, err
		}
		if err := RefuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, check.Attributes.When); err != nil {
			return resultCarryProof{}, err
		}
	}
	if err := RefuseMissingNegativeControl(check.BlockID, *input); err != nil {
		return resultCarryProof{}, err
	}
	return proof, s.confirmDestinationMerges(ctx, r, from, head)
}

func (s *Server) confirmDestinationMerges(ctx context.Context, r resultCarryRange, from, head string) error {
	refuse := func(reason string) error {
		return core.Errorf(apicode.CarryRangeNotConfirmed, "cannot carry %s to %s: %s", from, head, reason)
	}
	if r.pull.Number == 0 {
		return refuse("the target is no longer the recorded head of the pull request")
	}
	if r.branch == "" || !commitid.Valid(r.base) || commitid.Zero(r.base) {
		return refuse("the destination commit for this head is unknown")
	}
	if s.Deps.ConflictWorker == nil || s.Deps.GitHub == nil {
		return refuse("the destination range cannot be checked")
	}
	owner, name, err := refs.SplitGitHubRepo(r.pull.Repository)
	if err != nil {
		return refuse("the pull request repository is unknown")
	}
	token, _, err := s.Deps.GitHub.RepositoryContentsToken(ctx, owner, name)
	if err != nil {
		return refuse("the pull request repository could not be read")
	}
	pairs := []conflicts.ForwardMergePair{{From: from, To: head}, {From: head, To: r.base}}
	got, err := s.Deps.ConflictWorker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{
		Repo: r.pull.Repository, FetchToken: token, Base: r.base, Pairs: pairs,
	})
	if err != nil || len(got.Answers) != len(pairs) {
		return refuse("the conflict worker did not confirm the range")
	}
	for i, answer := range got.Answers {
		if answer.Pair != pairs[i] || answer.Error != "" || answer.ConflictMerges == nil {
			return refuse("the conflict worker did not confirm the range")
		}
	}
	rangeAnswer, destination := got.Answers[0], got.Answers[1]
	if destination.ForwardMergeOnly || destination.BaseMergesOnly || !destination.DecidesBaseMergesOnly() {
		return refuse("the worker could not establish that the head is outside the destination history")
	}
	switch {
	case rangeAnswer.ForwardMergeOnly:
		return nil
	case !rangeAnswer.DecidesBaseMergesOnly():
		return refuse("the conflict worker did not confirm the range")
	case rangeAnswer.BaseMergesOnly:
		return refuse("Git could not recreate a destination merge from its parents without a conflict or extra edits; run the check at the target head")
	default:
		return refuse("the range includes ordinary work or omits the source commit; run the check at the target head")
	}
}

func (s *Server) carrySourceContains(ctx context.Context, pull report.ResultPullRequest, commit, source string) (bool, error) {
	unreadable := core.Errorf(apicode.CarryRangeNotConfirmed, "cannot confirm whether the earlier report at %s contributed work to %s", commit, source)
	owner, repo, err := refs.SplitGitHubRepo(pull.Repository)
	if err != nil || !commitid.Valid(commit) || commitid.Zero(commit) || s.Deps.GitHub == nil {
		return false, unreadable
	}
	token, _, err := s.Deps.GitHub.RepositoryContentsToken(ctx, owner, repo)
	if err != nil {
		return false, unreadable
	}
	base, err := s.Deps.GitHub.MergeBase(ctx, token, owner, repo, commit, source)
	if err != nil || commitid.Zero(base) {
		return false, unreadable
	}
	return strings.EqualFold(base, commit), nil
}

func refuseUncarryableCheck(check ResolvedCheck, commit string) error {
	if docs.CarriesCICheck(check.Attributes) {
		return core.Errorf(apicode.CheckProvedByCI, "check %s names CI job %q, so its pass does not carry; obtain a new result at %s", check.BlockID, check.Attributes.CICheck, commit)
	}
	if check.Attributes.Subject == "production" || check.Attributes.Subject == "graph" {
		return core.Errorf(apicode.CheckCannotBeCarried, "check %s reads a live system; run it again and record a new result", check.BlockID)
	}
	return nil
}

func (s *Server) prepareResultCarry(ctx context.Context, q core.Queryer, issueKey string, actor model.Actor, check ResolvedCheck, r resultCarryRange,
	input *checkkit.ResultWrite, containsHistoricalCommit func(string) (bool, error),
) (*string, error) {
	from := *input.CarriedFrom
	repo := r.resultRepo
	if repo == "" {
		return nil, core.Errorf(apicode.CarrySourceNotInPullRequest,
			"%s and %s are not known heads of the same open or merged pull request of %s; run the check and record a new result", from, input.Commit, check.IssueKey)
	}

	atSource := displaymodel.CheckBlock{
		ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256,
		When: docs.CheckWhenBeforeMerge,
	}
	every, err := checkkit.LoadResultsOfCheck(ctx, q, check.ArtifactID, check.BlockID)
	if err != nil {
		return nil, err
	}
	retracted, err := checkkit.LoadCheckResultRetractions(ctx, q, check.ArtifactID)
	if err != nil {
		return nil, err
	}
	basis := model.ResultCommitStands{Answer: model.CommitAtBasis}
	for _, result := range every {
		if _, withdrawn := retracted[result.ID]; result.CommitSHA == from && !withdrawn {
			result.CommitStands = &basis
			atSource.Results = append(atSource.Results, result)
		}
	}
	var words checkkit.CheckWordsMemo
	if err := words.Annotate(ctx, q, &atSource); err != nil {
		return nil, err
	}
	judge := func(at displaymodel.CheckBlock) model.PassStandsSubject {
		return checkkit.SubjectState(at, model.CheckBasis{Commit: from}, repo, false, checkkit.PassAndFailCommits(at), nil)
	}
	state := judge(atSource)
	if withheld := core.WithheldResults(ctx, every); state.Answer == model.PassStandsYes && len(withheld) != 0 {
		atSource.Results = slices.DeleteFunc(atSource.Results, func(source displaymodel.CheckResult) bool { return withheld[source.ID] })
		state = judge(atSource)
	}
	if state.Answer != model.PassStandsYes {
		return nil, core.Errorf(apicode.CarrySourceHasNoPass,
			"check %s has no standing pass at %s for its current revision (state %s: %s)", check.BlockID, from, state.Answer, state.Reason)
	}
	if err := refuseCarryByItsImplementer(ctx, q, []string{issueKey, check.IssueKey}, r.pulls(), from, core.SessionOf(actor), containsHistoricalCommit); err != nil {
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

func refuseCarryByItsImplementer(ctx context.Context, q core.Queryer, issues []string, pulls []report.ResultPullRequest, from, session string,
	containsHistoricalCommit func(string) (bool, error),
) error {
	if session == "" {
		return nil
	}
	for _, issue := range slices.Compact(slices.Sorted(slices.Values(issues))) {
		w, err := workflowstore.ReadTaskWorkflow(ctx, q, issue)
		if err != nil {
			return fmt.Errorf("read whether session %s delivered %s on %s: %w", session, from, issue, err)
		}
		var carried []string
		for _, pull := range pulls {
			if pull.Number == 0 {
				continue
			}
			rows, err := q.Query(ctx, `select receipt_id::text from workflow_task_carried_heads
				where issue_key = $1 and repository = lower($2) and pull_request = $3
				  and head_sha = $4 and not joined_withdrawn`, issue, pull.Repository, pull.Number, from)
			if err != nil {
				return err
			}
			receipts, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			carried = append(carried, receipts...)
		}
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if a.Report == nil {
				continue
			}
			historical := !strings.EqualFold(a.Report.Commit, from) && !slices.Contains(carried, a.Report.ID)
			if historical {
				reported := w.RecordedResultPull(a)
				if reported == nil || !slices.ContainsFunc(pulls, func(pull report.ResultPullRequest) bool { return sameReportedCarryPull(*reported, pull) }) {
					continue
				}
			}
			same, err := w.ReportAuthorMatches(ctx, q, a, session)
			if err != nil {
				return err
			}
			if !same {
				continue
			}
			if historical {
				contains, err := containsHistoricalCommit(a.Report.Commit)
				if err != nil {
					return err
				}
				if !contains {
					continue
				}
			}
			return core.Errorf(apicode.CarryByImplementer,
				"session %s belongs to the agent that may have delivered %s in attempt %s of task %s, so it cannot carry a pass over that work; an independent agent decides",
				session, from, a.ID, a.TaskKey)
		}
	}
	return nil
}

func sameReportedCarryPull(reported, current report.ResultPullRequest) bool {
	if current.Number <= 0 {
		return false
	}
	knownRepo := reported.RepositoryID > 0 && current.RepositoryID > 0
	knownPull := reported.PullID > 0 && current.PullID > 0
	if knownRepo && reported.RepositoryID != current.RepositoryID || knownPull && reported.PullID != current.PullID {
		return false
	}
	if knownRepo && knownPull {
		return true
	}
	return reported.Number == current.Number && strings.EqualFold(reported.Repository, current.Repository)
}
