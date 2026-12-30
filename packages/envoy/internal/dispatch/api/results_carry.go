package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const resultCarryDescription = "Record a pass carried from an earlier commit. Send check, commit, carried_from, reason (one nonblank line of at most 300 characters), and optionally actor and screenshots. Other members and malformed carries are 400 RESULT_INPUT. " +
	"Both distinct commits must be heads or former heads of the same open or merged pull request of the issue (409 CARRY_SOURCE_NOT_IN_PULL_REQUEST). " +
	"The earlier commit must have a standing pass at the current check revision (409 CARRY_SOURCE_HAS_NO_PASS). " +
	"A CI job check is 409 CHECK_PROVED_BY_CI, and a live check is 409 CHECK_CANNOT_BE_CARRIED. " +
	"Unlike a fresh result, a carry uses only Dispatch's stored pull request and result records, not GitHub, and copies the earlier pass's run, surface and negative control. " +
	"The copied negative_control must be nonblank (400 NEGATIVE_CONTROL_REQUIRED). " +
	"Dispatch records an ordinary pass at commit, with carried_from and the observed text carried from <earlier commit>: <reason>."

func (s *server) recordResultCarry(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if write, ok := s.readResultCarry(w, r); ok {
		s.recordCheckResultFrom(w, r, write)
	}
}

func (s *server) dryRunResultCarry(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if write, ok := s.readResultCarry(w, r); ok {
		s.dryRunCheckResultFrom(w, r, write)
	}
}

func (s *server) readResultCarry(w http.ResponseWriter, r *http.Request) (core.ResultWrite, bool) {
	input := core.V2Body[core.CarryCheckResultInput](r)
	write, err := input.ResultWrite(core.V2BodyBytes(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.ResultWrite{}, false
	}
	return write, true
}

func carryResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.DocumentRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, resultInputInvalidRefusal,
		{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
		{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
		{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
		{Condition: apicode.CarrySourceWithoutStandingPass, Code: apicode.CarrySourceHasNoPass},
		{Condition: apicode.CarryCommitsNotOnSamePullRequest, Code: apicode.CarrySourceNotInPullRequest},
		{Condition: apicode.CarryOfLiveCheck, Code: apicode.CheckCannotBeCarried},
	}...), more...)
}

func (s *server) prepareResultCarry(ctx context.Context, q core.Queryer, check resolvedCheck, input *core.ResultWrite) (*string, error) {
	if docs.CarriesCICheck(check.Attributes) {
		return nil, core.Errorf(apicode.CheckProvedByCI, "check %s names CI job %q, so its pass does not carry; obtain a new result at %s", check.BlockID, check.Attributes.CICheck, input.Commit)
	}
	if check.Attributes.Subject == "production" || check.Attributes.Subject == "graph" {
		return nil, core.Errorf(apicode.CheckCannotBeCarried, "check %s reads a live system; run it again and record a new result", check.BlockID)
	}
	from := *input.CarriedFrom
	repo, err := s.Deps.Attributor.SharedPullRequestHeadRepo(ctx, q, check.IssueKey, from, input.Commit)
	if err != nil {
		return nil, err
	}
	if repo == "" {
		return nil, core.Errorf(apicode.CarrySourceNotInPullRequest,
			"%s and %s are not known heads of the same open or merged pull request of %s; run the check and record a new result", from, input.Commit, check.IssueKey)
	}

	atSource := displaymodel.CheckBlock{
		ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256,
		When: docs.CheckWhenBeforeMerge,
	}
	basis := model.ResultCommitStands{Answer: model.CommitAtBasis}
	if err := store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		rows, err := q.Query(ctx, core.CheckResultSelect+`
			where check_artifact_id = $1 and check_block_id = $2 and commit_sha = $3
			  and not exists (select from check_result_retractions where result_id = check_results.id)
			order by coalesce(check_results.recorded_at, check_results.created_at) desc, id desc`, check.ArtifactID, check.BlockID, from)
		if err != nil {
			return err
		}
		atSource.Results, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (displaymodel.CheckResult, error) {
			result, err := core.ScanCheckResult(row)
			result.CommitStands = &basis
			return result, err
		})
		return err
	}); err != nil {
		return nil, err
	}
	var words core.CheckWordsMemo
	if err := words.Annotate(ctx, q, &atSource); err != nil {
		return nil, err
	}
	judge := func() model.PassStandsSubject {
		return core.SubjectState(atSource, model.CheckBasis{Commit: from}, repo, false, core.PassAndFailCommits(atSource), nil)
	}
	state := judge()
	if state.Answer == model.PassStandsYes {
		seen, err := core.CheckResultsSeen(ctx, q, core.ResultIDsOf(atSource.Results))
		if err != nil {
			return nil, err
		}
		atSource.Results = slices.DeleteFunc(atSource.Results, func(result displaymodel.CheckResult) bool {
			_, held := seen[result.ID]
			return !held
		})
		state = judge()
	}
	if state.Answer != model.PassStandsYes {
		return nil, core.Errorf(apicode.CarrySourceHasNoPass,
			"check %s has no standing pass at %s for its current revision (state %s: %s)", check.BlockID, from, state.Answer, state.Reason)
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
