package api

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const resultCarryDescription = "To carry a pass, send carried_from (the earlier commit), reason (one nonblank line of at most 300 characters), and verdict pass. Omit run, surface, observed and negative_control. Dispatch refuses malformed carries with 400 RESULT_INPUT. " +
	"Both distinct commits must be heads or former heads of the same open or merged pull request of the issue (409 CARRY_SOURCE_NOT_IN_PULL_REQUEST). " +
	"The earlier commit must have a standing pass at the current check revision (409 CARRY_SOURCE_HAS_NO_PASS). " +
	"A CI job check is 409 CHECK_PROVED_BY_CI, and a live check is 409 CHECK_CANNOT_BE_CARRIED. " +
	"Unlike a fresh result, a carry uses only Dispatch's stored pull request and result records, not GitHub, and copies the earlier pass's run, surface and negative control. " +
	"Dispatch records an ordinary pass at commit, with carried_from and the observed text carried from <earlier commit>: <reason>."

func (input checkResultInput) refuseCarryInput() error {
	if input.CarriedFrom == nil {
		if input.Reason != "" {
			return errorf(apicode.ResultInput, "reason requires carried_from on a result write")
		}
		return nil
	}
	if !commitid.Valid(*input.CarriedFrom) || *input.CarriedFrom == input.Commit {
		return errorf(apicode.ResultInput, "carried_from must differ from commit and must be a full commit: "+commitid.Words)
	}
	if input.Verdict != "pass" {
		return errorf(apicode.ResultInput, "verdict must be pass with carried_from")
	}
	for _, field := range []struct {
		name  string
		value *string
	}{{"run", input.Run}, {"surface", input.Surface}, {"observed", input.Observed}, {"negative_control", input.NegativeControl}} {
		if field.value != nil {
			return errorf(apicode.ResultInput, "%s must be omitted with carried_from", field.name)
		}
	}
	if strings.TrimSpace(input.Reason) == "" || strings.ContainsAny(input.Reason, "\r\n\u0085\u2028\u2029") || utf8.RuneCountInString(input.Reason) > contracts.ResultCarryReasonMax {
		return errorf(apicode.ResultInput, "reason must be one nonblank line of at most %d characters", contracts.ResultCarryReasonMax)
	}
	return nil
}

// prepareResultCarry uses only stored evidence, so the record can check it under the same locks
// that protect the check revision and retractions. The dry run uses the same rule without locks.
func prepareResultCarry(ctx context.Context, q queryer, check resolvedCheck, input *checkResultInput) (*string, error) {
	if docs.CarriesCICheck(check.Attributes) {
		return nil, errorf(apicode.CheckProvedByCI, "check %s names CI run %q; record fresh CI evidence at %s", check.BlockID, check.Attributes.CICheck, input.Commit)
	}
	if check.Attributes.Subject == "production" || check.Attributes.Subject == "graph" {
		return nil, errorf(apicode.CheckCannotBeCarried, "check %s reads a live system; run it again and record a new result", check.BlockID)
	}
	from := *input.CarriedFrom
	repo, err := delivery.SharedPullRequestHeadRepo(ctx, q, check.IssueKey, from, input.Commit)
	if err != nil {
		return nil, err
	}
	if repo == "" {
		return nil, errorf(apicode.CarrySourceNotInPullRequest,
			"%s and %s are not known heads of the same open or merged pull request of %s; run the check and record a new result", from, input.Commit, check.IssueKey)
	}

	// Carry always compares a named commit, never a branch or a deployment's current state.
	atSource := displaymodel.CheckBlock{
		ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256,
		When: docs.CheckWhenBeforeMerge,
	}
	rows, err := q.Query(ctx, `
		select `+checkResultColumns+`
		from check_results
		where check_artifact_id = $1 and check_block_id = $2 and commit_sha = $3
		  and not exists (select from check_result_retractions where result_id = check_results.id)
		order by created_at desc, id desc`, check.ArtifactID, check.BlockID, from)
	if err != nil {
		return nil, err
	}
	basis := model.ResultCommitStands{Answer: model.CommitAtBasis}
	for rows.Next() {
		result, err := scanCheckResult(rows)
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
	var words checkWordsMemo
	if err := words.annotate(ctx, q, &atSource); err != nil {
		return nil, err
	}
	state := subjectState(atSource, model.CheckBasis{Commit: from}, passAndFailCommits(atSource), nil)
	if state.Answer != model.PassStandsYes {
		return nil, errorf(apicode.CarrySourceHasNoPass,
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
	input.Run, input.Surface, input.NegativeControl = &source.Run, &source.Surface, &source.NegativeControl
	observed := fmt.Sprintf("carried from %s: %s", from, input.Reason)
	input.Observed = &observed
	ownRepo, err := refs.IssueRepository(ctx, q, check.IssueKey)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(repo, deref(ownRepo)) {
		return &repo, nil
	}
	return nil, nil
}
