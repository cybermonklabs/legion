package issues

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type resultDeliveryRead struct {
	repository string
	subjects   []displaymodel.CheckDeliverySubject
}

func readResultDeliverySubjects(ctx context.Context, q core.Queryer, issue, repo string) ([]displaymodel.CheckDeliverySubject, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	return issuekit.CheckDeliverySubjects(workflow, repo), nil
}

func (s *Server) readResultDeliveryProof(ctx context.Context, request *resultRequest, resolution checkResolution) (*resultDeliveryRead, error) {
	input := request.input
	if input.Verdict != "pass" {
		return nil, nil
	}
	attrs := resolution.Attributes
	productionCheck := attrs.When == checkkit.CheckWhenAfterMerge || attrs.When == checkkit.CheckWhenDefaultBranch
	if !productionCheck {
		if len(input.Deliveries) != 0 {
			return nil, core.InputErrorf("deliveries", apicode.ResultInput, "delivery case receipts apply to checks of a tested build after delivery")
		}
		return nil, nil
	}
	repo := resolution.commitRepo
	if repo == nil {
		repo = request.repo
	}
	if repo == nil || *repo == "" {
		if len(input.Deliveries) != 0 {
			return nil, core.InputErrorf("deliveries", apicode.ResultInput, "the tested build must name a repository that holds the claimed deliveries")
		}
		return nil, nil
	}
	if scope := checkkit.CiRepoScopeOf(attrs.CIRepo); scope != "" && !strings.EqualFold(scope, *repo) {
		if len(input.Deliveries) != 0 {
			return nil, core.InputErrorf("deliveries", apicode.ResultInput, "the check does not apply to deliveries in %s", *repo)
		}
		return nil, nil
	}
	subjects, err := readResultDeliverySubjects(ctx, s.Deps.Store.Pool, request.issueKey, *repo)
	if err != nil {
		return nil, err
	}
	read := &resultDeliveryRead{repository: *repo, subjects: subjects}
	comparisons := checkkit.NewComparisonReader(s.Server, checkkit.NoCommitNamed, true, nil)
	if len(input.Deliveries) == 0 {
		if len(subjects) < 2 || slices.ContainsFunc(subjects, func(subject displaymodel.CheckDeliverySubject) bool {
			return subject.MergeCommit == input.Commit
		}) {
			return read, nil
		}
		var covered int
		for _, subject := range subjects {
			if comparisons.BuildContainsDelivery(ctx, input.Commit, subject) {
				covered++
				if covered == 2 {
					return nil, core.InputErrorf("deliveries", apicode.ResultInput, "a pass claiming several deliveries at this build needs the deliveries and their passing case receipts")
				}
			}
		}
		return read, nil
	}
	if !request.namesVersion() || request.check.Pin != resolution.ApprovedDocumentVersion {
		return nil, core.InputErrorf("check", apicode.ResultInput, "delivery receipts require the check reference pinned to the approved Verification version")
	}
	if err := checkkit.RefuseUnapprovedDeliveryCases(input.CheckResultInput, attrs.JointCases); err != nil {
		return nil, err
	}
	for _, claim := range input.Deliveries {
		if !slices.ContainsFunc(subjects, func(subject displaymodel.CheckDeliverySubject) bool {
			return checkkit.SameCheckDelivery(claim, subject)
		}) {
			return nil, core.InputErrorf("deliveries", apicode.ResultInput, "no selected protected delivery matches %s#%d at %s", claim.Repository, claim.PullRequest, claim.MergeCommit)
		}
		if !comparisons.BuildContainsDelivery(ctx, input.Commit, claim) {
			return nil, core.InputErrorf("deliveries", apicode.ResultInput, "cannot prove that build %s contains protected merge %s of %s#%d", input.Commit, claim.MergeCommit, claim.Repository, claim.PullRequest)
		}
	}
	return read, nil
}

func (read *resultDeliveryRead) confirm(ctx context.Context, q core.Queryer, issue string) error {
	if read == nil {
		return nil
	}
	current, err := readResultDeliverySubjects(ctx, q, issue, read.repository)
	if err != nil {
		return err
	}
	if !slices.Equal(current, read.subjects) {
		return core.ErrStaleResolution
	}
	return nil
}
