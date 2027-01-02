package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) tellOverduePostMergeChecks(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open || snapshot.Project != w.dispatchProject || record.OutOfWorkflow(snapshot.Status) ||
		(!snapshot.Labeled && snapshot.Parent == nil) {
		return nil
	}
	now := w.clockNow()
	var due []dispatch.WorkflowPull
	for _, pull := range snapshot.PullRequests {
		if pull.State == "merged" && pull.Protected && pull.Merge != "" && pull.MergedAt != nil &&
			!now.Before(pull.MergedAt.Add(24*time.Hour)) {
			due = append(due, pull)
		}
	}
	if len(due) == 0 {
		return nil
	}
	// INFRA-9487 spec v20 (dispatch://INFRA-9487/artifact/spec@v20) calls for a notice
	// about an agreed check. The ordinary results of an ungated root can include a draft.
	results, err := w.dispatch.ApprovedIssueResults(ctx, snapshot.Issue)
	if err != nil {
		return fmt.Errorf("read the post-merge checks of %s: %w", snapshot.Issue, err)
	}
	if results.Issue != snapshot.Issue {
		return fmt.Errorf("read the post-merge checks of %s: Dispatch answered for %s", snapshot.Issue, results.Issue)
	}
	if results.ApprovedVerificationVersion == 0 {
		return nil
	}
	queued := false
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, snapshot.Issue)
		if err != nil || issue == nil || issue.Project != snapshot.Project || !record.InWorkflow(*issue) || issue.LastDispatchSeq > snapshot.Revision {
			return err
		}
		for _, pull := range due {
			checks := workflow.UnpassedChecksOfMerge(snapshot.Repository, results.Checks, pull)
			if len(checks) == 0 {
				continue
			}
			source := string(record.PostMergeCheckOverdueNotice) + ":" + snapshot.Project
			id := record.PostMergeCheckReceipt(issue.Key, pull.Repository, pull.Number, pull.PullID, pull.Merge)
			first, err := w.records.MarkProcessed(ctx, tx, source, id)
			if err != nil {
				return err
			}
			if !first {
				continue
			}
			notice := record.Notice{Kind: record.PostMergeCheckOverdueNotice, Role: claim.RoleArchitect,
				Reason: fmt.Sprintf("Approved Verification checks %s of %s still have no standing pass 24 hours after %s#%d merged at %s. Read their results in Dispatch.",
					strings.Join(checks, ", "), issue.Key, pull.Repository, pull.Number, pull.Merge)}
			row, err := record.NewOutboxRow(issue.Key, notice, now)
			if err != nil {
				return err
			}
			_ = row // E control c-routed-actions overdue: the route to the issue's architect is deleted.
		}
		return nil
	})
	if err == nil && queued {
		w.wakeOutbox(snapshot.Issue, record.OutboxKindNotice)
	}
	return err
}
