package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const cancelledCallSource = "call-cancelled"

func callLimits(cfg config.Config) shimwire.LauncherCallLimits {
	return shimwire.LauncherCallLimits{
		ToolSeconds:  int(cfg.ToolCallLimit / time.Second),
		WaitSeconds:  int(cfg.WaitCallLimit / time.Second),
		ModelSeconds: int(cfg.ModelCallLimit / time.Second),
	}
}

// CallLimits are the limits that the launcher applies by itself, also while no daemon runs.
func (t *taskwayRuns) CallLimits() shimwire.LauncherCallLimits {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.limits
}

func (t *taskwayRuns) tellsCancelledCalls(tell func(ctx context.Context, token claim.Token, end shimwire.LauncherTurnEnd) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tellCancelled = tell
}

// cancelledCall answers with an error until the notice is kept, because the launcher then sends the turn's
// end again.
func (t *taskwayRuns) cancelledCall(ctx context.Context, token claim.Token, end shimwire.LauncherTurnEnd) error {
	if end.Overdue == nil {
		return nil
	}
	t.mu.RLock()
	tell := t.tellCancelled
	t.mu.RUnlock()
	if tell == nil {
		return fmt.Errorf("%w: the cancelled call in turn %s of %s", errTurnEndsUnwired, end.Turn, token)
	}
	return tell(ctx, token, end)
}

// cancelledCalls tells an issue's architect once of each turn of a worker that the launcher cancelled
// because of a call. Nobody is told of a call of the architect itself or of the controller: their next turn
// names it.
func (w *workflowRuntime) cancelledCalls(st *store.Store) func(context.Context, claim.Token, shimwire.LauncherTurnEnd) error {
	records := record.NewStore()
	return func(ctx context.Context, token claim.Token, end shimwire.LauncherTurnEnd) error {
		issue, ofIssue := token.IssueKey()
		slot, _ := token.Slot()
		if !ofIssue || slot == claim.Agent(claim.RoleArchitect) {
			return nil
		}
		call := *end.Overdue
		what := "a call of its model"
		if call.Name != shimwire.LauncherModelCall {
			what = "a call of its tool " + storetext.FarSideError(call.Name)
		}
		row, err := record.NewOutboxRow(issue, record.Notice{Kind: record.MessageRefusedNotice, Role: claim.RoleArchitect, Reason: fmt.Sprintf(
			"The last turn of the %s of %s (agent %s) was cancelled, because %s, which began at %s, did not end within %s. "+
				"The agent goes on in a new turn that names the call, so you need not do anything.",
			slot, issue, token, what, call.Since.UTC().Format(time.RFC3339), time.Duration(call.LimitSeconds)*time.Second)}, w.clockNow().UTC())
		if err != nil {
			return err
		}
		kept := false
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
			if kept, err = records.MarkProcessed(ctx, tx, cancelledCallSource, string(token)+"/"+end.Turn); err != nil || !kept {
				return err
			}
			return records.Enqueue(ctx, tx, row)
		}); err != nil {
			return fmt.Errorf("keep the notice of the cancelled call in turn %s of %s: %w", end.Turn, token, err)
		}
		if kept {
			w.wakeOutbox(issue, row.Kind)
		}
		return nil
	}
}
