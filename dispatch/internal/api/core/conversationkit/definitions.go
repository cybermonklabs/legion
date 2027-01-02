package conversationkit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
)

// refuseDeletedAskDocument checks the document an ask's record reads: the one it is held in,
func RefuseDeletedAskDocument(ctx context.Context, q core.Queryer, documentID string) error {
	if documentID == "" {
		return nil
	}
	_, err := documentkit.LoadLiveArtifactRowByID(ctx, q, documentID)
	return err
}
