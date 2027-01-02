package daemon

import (
	"context"
	"fmt"
	"strings"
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

func (t *taskwayRuns) CallLimits() shimwire.LauncherCallLimits {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.limits
}

func (t *taskwayRuns) tellsCancelledCalls(tell func(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tellCancelled = tell
}

func (t *taskwayRuns) cancelledCall(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded) error {
	if ended.End.Overdue == nil {
		return nil
	}
	t.mu.RLock()
	tell := t.tellCancelled
	t.mu.RUnlock()
	if tell == nil {
		return fmt.Errorf("%w: the cancelled call in turn %s of %s", errTurnEndsUnwired, ended.End.Turn, token)
	}
	return tell(ctx, token, ended)
}

func evidenceText(evidence *shimwire.LauncherOverdueEvidence) string {
	if evidence == nil {
		return ""
	}
	var said strings.Builder
	if evidence.Arguments != "" {
		fmt.Fprintf(&said, "\n\nThe arguments of the call: %s", storetext.FarSideError(evidence.Arguments))
	}
	if evidence.Unread != "" {
		fmt.Fprintf(&said, "\n\nThe launcher did not read the processes of the agent: %s", storetext.FarSideError(evidence.Unread))
	}
	if len(evidence.Processes) == 0 {
		return said.String()
	}
	said.WriteString("\n\nThe processes of the agent just before the cancel:")
	for _, process := range evidence.Processes {
		fmt.Fprintf(&said, "\n- process %d (parent %d): %s; started %s, state %s, processor time %s", process.PID, process.Parent,
			storetext.FarSideError(process.Command), process.Since.UTC().Format(time.RFC3339), storetext.FarSideError(process.State),
			time.Duration(process.CPUMillis)*time.Millisecond)
		if process.Call != "" {
			fmt.Fprintf(&said, ", tool call %s", storetext.FarSideError(process.Call))
		}
	}
	if evidence.More > 0 {
		fmt.Fprintf(&said, "\n- and %d more", evidence.More)
	}
	return said.String()
}

func (w *workflowRuntime) cancelledCalls(st *store.Store) func(context.Context, claim.Token, shimwire.LauncherTurnEnded) error {
	records := record.NewStore()
	return func(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded) error {
		end := ended.End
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
		reason := fmt.Sprintf(
			"The last turn of the %s of %s (agent %s) was cancelled, because %s, which began at %s, did not end within %s. "+
				"The agent goes on in a new turn that names the call, so you need not do anything.",
			slot, issue, token, what, call.Since.UTC().Format(time.RFC3339), time.Duration(call.LimitSeconds)*time.Second) + evidenceText(ended.Evidence)
		kept := false
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
			if kept, err = records.MarkProcessed(ctx, tx, cancelledCallSource, string(token)+"/"+end.Turn); err != nil || !kept {
				return err
			}
			row, err := record.NewWorkerWarningRow(ctx, tx, records, token, issue, reason, w.clockNow().UTC())
			if err != nil {
				return err
			}
			return records.Enqueue(ctx, tx, row)
		}); err != nil {
			return fmt.Errorf("keep the notice of the cancelled call in turn %s of %s: %w", end.Turn, token, err)
		}
		if kept {
			w.wakeOutbox(issue, record.OutboxKindNotice)
		}
		return nil
	}
}
