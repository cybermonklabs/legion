package documents

import (
	"context"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func taskApprovalRequestChanged(ctx context.Context, tx pgx.Tx, previous, current []model.AskApprovalDocument) error {
	for _, document := range current {
		if slices.ContainsFunc(previous, func(before model.AskApprovalDocument) bool {
			return before.ArtifactID == document.ArtifactID && before.RequestedVersion == document.RequestedVersion
		}) {
			continue
		}
		basis, err := core.ReadTaskApprovalBasis(ctx, tx, document.ArtifactID)
		if err != nil {
			return err
		}
		if document.RequestedVersion > basis.Version {
			if err := core.AdvanceTaskApprovalBasis(ctx, tx, document.ArtifactID, core.TaskApprovalReadinessChange{Standing: true}); err != nil {
				return err
			}
		}
	}
	return nil
}
