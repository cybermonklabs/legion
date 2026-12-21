package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readVerificationBranches executes a record.VerificationBranchesRead row: it applies the checks of
// the issue's newest person-approved Verification version as intake.VerificationBranchesRead, and
// applies nothing where the issue has no such document or no person approved one.
func (r *outbox) readVerificationBranches(ctx context.Context, row record.OutboxRow) error {
	if r.dispatch == nil {
		return errors.New("verification branches read executor has no Dispatch client")
	}
	artifacts, err := r.dispatch.Artifacts(ctx, row.Issue)
	if err != nil {
		return fmt.Errorf("list the documents of %s for its approved Verification checks: %w", row.Issue, err)
	}
	for _, artifact := range artifacts {
		if !artifact.Document() || artifact.Role != dispatch.ArtifactRoleVerification || artifact.LatestVersion < 1 {
			continue
		}
		version, _, err := r.dispatch.ApprovedVersionBefore(ctx, artifact.ID, artifact.LatestVersion+1)
		if err != nil {
			return fmt.Errorf("read approvals of Verification %s: %w", artifact.ID, err)
		}
		if version == 0 {
			return nil
		}
		branches, err := intake.ReadVerificationBranches(ctx, r.dispatch, row.Issue, artifact.ID, version)
		if err != nil {
			return err
		}
		fact := intake.VerificationBranchesRead{Issue: row.Issue, ArtifactID: artifact.ID, Version: version, Branches: branches}
		id := fmt.Sprintf("verification-branches-read:%d:%s:%d", row.ID, artifact.ID, version)
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...); err != nil {
			return fmt.Errorf("apply the approved Verification checks of %s: %w", row.Issue, err)
		}
		return nil
	}
	return nil
}
