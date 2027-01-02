package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const outOfTriesSource = "architect-out-of-tries"

// architectOutOfTries tells the architect above an issue that the launcher of the issue's own architect tries no more after a
// model error. It tells each run of failed turns once, so a message that starts one more try tells nothing when that fails too.
func (w *workflowRuntime) architectOutOfTries(st *store.Store) func(context.Context, supervise.Claim, supervise.NewTriesSpent) error {
	records := record.NewStore()
	return func(ctx context.Context, c supervise.Claim, spent supervise.NewTriesSpent) error {
		if c.Issue == "" || claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
			return nil
		}
		reason := fmt.Sprintf("The turns of the architect of %s (agent %s) end in an error of its model, and its launcher tries no more by itself. "+
			"The last error: %s. The architect keeps its process and its session, and the next message to it starts one more try. "+
			"You hear this once, until one of its turns goes well.", c.Issue, c.Token, storetext.FarSideError(spent.Detail))
		kept := false
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			run, err := store.FailedRunOf(ctx, tx, c.Token, spent.Turn)
			if err != nil {
				return err
			}
			if kept, err = records.MarkProcessed(ctx, tx, outOfTriesSource, string(c.Token)+"/"+run); err != nil || !kept {
				return err
			}
			row, err := record.NewOutboxRow(c.Issue, record.Notice{Kind: record.ProviderErrorsNotice, Role: c.Role, Reason: reason}, w.clockNow().UTC())
			if err != nil {
				return err
			}
			return records.Enqueue(ctx, tx, row)
		}); err != nil {
			return fmt.Errorf("keep the notice that the launcher of %s tries no more: %w", c.Token, err)
		}
		if kept {
			w.wakeOutbox(c.Issue, record.OutboxKindNotice)
		}
		return nil
	}
}
