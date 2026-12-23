package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestFlowReadingIsUnknownForEachExistingRule(t *testing.T) {
	t.Parallel()
	const otherRepo = "acme/other"
	for _, tc := range []struct {
		reason string
		all    bool
		mark   func(*flowDeliveryRig, *workflowRuntime)
	}{
		{"repository-change-pending", false, func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return r.records.NoteIssueRepositoryChange(ctx, tx, r.issue.Key, &record.RepositoryChange{Pending: otherRepo, Reason: "the current workspace is still in use"})
			})
		}},
		{"repository-unread", false, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.followOwed = map[string]bool{r.issue.Key: true}
		}},
		{"repository-unfilled", true, func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set repo='' where key=$1`, r.issue.Key)
				return err
			})
		}},
		{"record-behind-dispatch", false, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.admission = admit.New(r.records, r.engine, 4, r.issue.Project, quietLogger())
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := w.admission.Reconcile(ctx, tx, []intake.DispatchIssue{{Key: r.issue.Key, Seq: 20,
					ResolvedRepo: r.issue.Repo, Title: r.issue.Title, Status: "in_progress", Rank: r.issue.Rank, HandedOver: true}},
					100, intake.DispatchConsumerPosition{})
				return err
			})
		}},
		{"reconcile-owed", true, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.issueReconcileOwed.issues = map[string]bool{r.issue.Key: true}
		}},
		{"listed-write-owed", false, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.listedWritesOwed = map[string]listedWriteOwed{r.issue.Key: {seq: 20, inWorkflow: true}}
		}},
		{"own-write-pending", false, func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, _, err := r.records.RecordOwnWriteAsker(ctx, tx, record.OwnWriteAsker{Issue: r.issue.Key, ReadingSeq: 20,
					Status: "backlog", Requester: claim.RoleController, Operation: "flow-own-write"})
				return err
			})
		}},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			r := newFlowDelivery(t, phase.Implementing)
			w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: r.issue.Project}
			baseRepo := r.issue.Repo
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				for i, repo := range []string{baseRepo, otherRepo} {
					key := []string{"FLOW-31", "FLOW-32"}[i]
					open := runningRoot(key, phase.Admitted)
					open.Status, open.Repo, open.GitHubRepo = "todo", repo, repo
					if err := recordtest.WriteIssue(ctx, tx, r.records, open); err != nil {
						return err
					}
				}
				return nil
			})
			tc.mark(r, w)
			reader, ok := any(w).(interface {
				flowReadingReasons(context.Context, pgx.Tx, time.Time) (map[string][]string, error)
			})
			if !ok {
				t.Fatalf("flow reading of %s: got no reader, want reason %q", baseRepo, tc.reason)
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				got, err := reader.flowReadingReasons(ctx, tx, r.now)
				if err != nil {
					return err
				}
				if !slices.Equal(got[baseRepo], []string{tc.reason}) || slices.Contains(got[otherRepo], tc.reason) != tc.all {
					t.Errorf("flow reasons: got %v, want %q on %s and on %s=%t", got, tc.reason, baseRepo, otherRepo, tc.all)
				}
				return nil
			})
		})
	}
}
