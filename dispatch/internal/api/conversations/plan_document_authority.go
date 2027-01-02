package conversations

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

// LockSuggestionPlanHolder takes the owner lock of the issue whose team holds the plan that
// comment's suggestion changes. A write that decides or deletes the suggestion takes it in the
// opening of its transaction, because RequirePlanDocumentWrite asks for it after that.
func LockSuggestionPlanHolder(ctx context.Context, tx pgx.Tx, comment model.Comment) error {
	if comment.Suggestion == nil || comment.Anchor == nil {
		return nil
	}
	artifact, err := core.LoadArtifactRowByID(ctx, tx, comment.Anchor.ArtifactID)
	if documentkit.IsArtifactNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	managed, err := documentkit.ManagedPlanDocument(ctx, tx, artifact)
	if err != nil || !managed {
		return err
	}
	_, err = documentkit.LockPlanHolder(ctx, tx, *artifact.IssueKey)
	return err
}
