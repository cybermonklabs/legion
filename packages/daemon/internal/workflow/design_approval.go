package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	core "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) designStarted(ctx context.Context, tx pgx.Tx, issue record.Issue, basis dispatch.DesignStartBasis) error {
	for _, approved := range []struct {
		step     record.DesignStep
		document string
		version  int
		at       time.Time
		verdicts []dispatch.DesignReviewVerdict
	}{
		{record.DesignStepSpec, basis.Spec, basis.SpecApproved, basis.SpecApprovedAt, basis.SpecVerdicts},
		{record.DesignStepCriteria, basis.Verification, basis.VerificationApproved, basis.VerificationApprovedAt, basis.VerificationVerdicts},
	} {
		if approved.document == "" {
			continue
		}
		verdict, err := record.RecordDesignVerdicts(ctx, tx, issue.Key, approved.document, approved.step, basis.ReviewedThrough, approved.verdicts, approved.version)
		if err != nil {
			return err
		}
		if err := e.takeDesignApproval(ctx, tx, issue, approved.step, approved.document, approved.version, record.EventMark{At: approved.at}, verdict); err != nil {
			return err
		}
	}
	return e.decideDesignOpening(ctx, tx, issue, basis.Spec, basis.Verification)
}

func (e *Engine) recordDesignReview(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) error {
	approved := fact.OpensGate()
	if len(e.cfg.Steps) == 0 || (!approved && !fact.PersonChangesRequest()) || fact.Issue == nil || fact.ArtifactID == "" || fact.Version <= 0 {
		return nil
	}
	var step record.DesignStep
	switch fact.ArtifactID {
	case fact.Issue.PrimaryArtifactID:
		step = record.DesignStepSpec
	case fact.Issue.VerificationArtifactID:
		step = record.DesignStepCriteria
	default:
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return err
	}
	var approvalVersion int
	if approved {
		approvalVersion = fact.Version
	}
	verdict, err := record.RecordDesignVerdicts(ctx, tx, issue.Key, fact.ArtifactID, step, fact.Mark.Seq,
		[]dispatch.DesignReviewVerdict{{Version: fact.Version, Approved: approved, At: fact.Mark.At}}, approvalVersion)
	if err != nil || !verdict.ApprovalStands {
		return err
	}
	if err := e.takeDesignApproval(ctx, tx, *issue, step, fact.ArtifactID, fact.Version, fact.Mark, verdict); err != nil {
		return err
	}
	return e.decideDesignOpening(ctx, tx, *issue, fact.Issue.PrimaryArtifactID, fact.Issue.VerificationArtifactID)
}

func (e *Engine) takeDesignApproval(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.DesignStep, doc string, version int, mark record.EventMark, verdict record.DesignVerdictUpdate) error {
	var added bool
	if verdict.ApprovalStands {
		var err error
		added, err = e.store.RecordDesignApproval(ctx, tx, issue.Key, doc, step, version, mark)
		if err != nil {
			return err
		}
	}
	// A restored root approval can release waiting children without adding an approval receipt.
	if record.OutOfWorkflow(issue.Status) || !(added || (verdict.BecameApproved && claim.IsTreeRoot(issue.Key, issue.Tree))) {
		return nil
	}
	now := e.now()
	if err := record.WakeImplementationStarts(ctx, e.store, tx, issue.Key, now); err != nil || !added {
		return err
	}
	if err := record.QueueDesignNews(ctx, e.store, tx, issue.Tree, now); err != nil {
		return err
	}
	trees, err := record.TreesCitingDesign(ctx, tx, issue.Project, issue.Key)
	if err != nil {
		return err
	}
	for _, tree := range trees {
		if tree == issue.Tree {
			continue
		}
		if err := record.QueueDesignNews(ctx, e.store, tx, tree, now); err != nil {
			return err
		}
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "design-approved", Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("Dispatch records approval of version %d of the %s of %s.", version, step.Document(), issue.Key)})
	}
	return nil
}

func (e *Engine) decideDesignOpening(ctx context.Context, tx pgx.Tx, issue record.Issue, spec, verification string) error {
	open, err := record.ReadDesignOpening(ctx, tx, issue.Project, issue.Key)
	if err != nil {
		return err
	}
	opened := open != nil && *open
	requiresApproval := len(e.cfg.Steps) != 0
	var approved bool
	if requiresApproval && issue.WorkStart != nil && !opened && spec != "" && verification != "" {
		approved, err = e.approvedForDesignOpening(ctx, tx, issue, spec, verification)
		if err != nil {
			return err
		}
	}
	_, first := core.DesignOpening(opened, issue.WorkStart != nil, requiresApproval, approved)
	if !first {
		return nil
	}
	return record.PublishChangedGates(ctx, e.store, tx, issue, e.now())
}

func (e *Engine) approvedForDesignOpening(ctx context.Context, tx pgx.Tx, issue record.Issue, spec, verification string) (bool, error) {
	specApproved, verificationApproved, err := e.store.DesignApproved(ctx, tx, issue.Key, spec, verification)
	if err != nil {
		return false, err
	}
	if (specApproved && verificationApproved) || issue.Parent == nil {
		return specApproved && verificationApproved, nil
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	type inherited struct {
		step     record.DesignStep
		document string
		approved *bool
	}
	for _, d := range []inherited{{record.DesignStepSpec, spec, &specApproved}, {record.DesignStepCriteria, verification, &verificationApproved}} {
		if *d.approved {
			continue
		}
		gate := gates[d.step]
		basis, trusted := ApprovedAncestorBasis(gate)
		if !trusted || gate.ArtifactID != d.document {
			continue
		}
		*d.approved, err = e.approvalAncestor(ctx, tx, issue, basis.Issue)
		if err != nil {
			return false, err
		}
	}
	return specApproved && verificationApproved, nil
}

func (e *Engine) approvalAncestor(ctx context.Context, tx pgx.Tx, issue record.Issue, key string) (bool, error) {
	seen := map[string]bool{issue.Key: true}
	for issue.Parent != nil && !seen[*issue.Parent] {
		parent := *issue.Parent
		if parent == key {
			return true, nil
		}
		seen[parent] = true
		above, err := e.store.Issue(ctx, tx, parent)
		if err != nil || above == nil {
			return false, err
		}
		issue = *above
	}
	return false, nil
}
