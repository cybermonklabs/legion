package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				got, err := w.flowReadingReasons(ctx, tx, r.now)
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

type flowBlockedListing struct {
	dispatch.Client
	started chan struct{}
	release chan struct{}
	finish  func()
}

func (d flowBlockedListing) ListIssues(ctx context.Context, _ string, _ []string) ([]dispatch.IssueSummary, error) {
	close(d.started)
	select {
	case <-d.release:
		if d.finish != nil {
			d.finish()
		}
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestFlowReadingStaysUnknownWhileRepositoryFollowIsReading(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	d := flowBlockedListing{started: make(chan struct{}), release: make(chan struct{})}
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: r.issue.Project, dispatch: d, log: quietLogger()}
	w.requestFollowOf(r.issue.Key)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.followRecorded(ctx)
	}()
	testwait.Receive(t, "the follow took the owed map and entered its listing", d.started)
	assertReasons := func(want ...string) {
		t.Helper()
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			got, err := w.flowReadingReasons(ctx, tx, r.now)
			if err == nil && !slices.Equal(got[r.issue.Repo], want) {
				t.Errorf("repository follow reading: got %v, want %v", got, want)
			}
			return err
		})
	}
	assertReasons("repository-unread")
	close(d.release)
	testwait.Receive(t, "the follow settled the listing", done)
	assertReasons()
}

func TestFlowReadingStaysKnownForUncountedRules(t *testing.T) {
	t.Parallel()
	link := record.PullRequestLink{Repo: "acme/linked", Number: 47}
	holdLink := func(refusal record.LinkRefusal) func(*flowDeliveryRig, *workflowRuntime) {
		return func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.ReplacePullRequestLinks(ctx, tx, r.issue.Key, []record.PullRequestLink{link}); err != nil {
					return err
				}
				if refusal != record.LinkRefusedNone {
					return r.records.SetPullRequestLinkRefused(ctx, tx, link.Repo, link.Number, refusal)
				}
				return r.engine.Enqueue(ctx, tx, r.issue.Key, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number})
			})
		}
	}
	closedRunMarker := func(confirm bool) func(*flowDeliveryRig, *workflowRuntime) {
		return func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				issue := runningRoot("FLOW-40", phase.Done)
				issue.Repo, issue.GitHubRepo = r.issue.Repo, r.issue.GitHubRepo
				if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by, ended_at, ended_by)
					values ($1, $2, $3, 'admission', $3, 'done')`, issue.Project, issue.Key, r.now); err != nil {
					return err
				}
				if confirm {
					return r.records.ConfirmNeverMerged(ctx, tx, issue.Key)
				}
				_, err := r.records.QueueMergeRead(ctx, tx, record.MergeRead{Issue: issue.Key, Generation: issue.Generation,
					Requester: record.RequesterPerson, Request: "new work", Person: "person-1"}, r.now)
				return err
			})
		}
	}
	for _, tc := range []struct {
		name string
		mark func(*flowDeliveryRig, *workflowRuntime)
	}{
		{"known repository without GitHub spelling", func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set github_repo='' where key=$1`, r.issue.Key)
				return err
			})
		}},
		{"unread repository of an unrecorded issue", func(r *flowDeliveryRig, w *workflowRuntime) {
			w.unread = map[string]string{r.issue.Repo: "GitHub did not answer"}
			w.silenced = map[string]map[string]bool{r.issue.Repo: {"FLOW-41": true}}
		}},
		{"closed run waiting on a merge read", closedRunMarker(false)},
		{"never-merged confirmation", closedRunMarker(true)},
		{"linked pull request waiting on its row", holdLink(record.LinkRefusedNone)},
		{"unserved link", holdLink(record.LinkRefusedUnserved)},
		{"unreadable link", holdLink(record.LinkRefusedUnreadable)},
		{"boot has not taken merge facts", func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.engine.AwaitBoot("daemon", "boot:FLOW:1")
		}},
		{"snapshot has no GitHub merge time", func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.records.PutMergeSnapshot(ctx, tx, r.issue.Key, record.Merge{
					Number: r.number, Repo: r.issue.Repo, Base: "main", Head: "head", SHA: "merged",
				})
				return err
			})
		}},
		{"boot catch-up hold", func(r *flowDeliveryRig, w *workflowRuntime) {
			w.admission = admit.New(r.records, r.engine, 4, r.issue.Project, quietLogger())
			w.admission.HoldForCatchUp(r.issue.Key)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFlowDelivery(t, phase.Implementing)
			w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: r.issue.Project}
			tc.mark(r, w)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				got, err := w.flowReadingReasons(ctx, tx, r.now)
				if err == nil && len(got) != 0 {
					t.Errorf("flow reading with %s: got %v, want no unknown reasons", tc.name, got)
				}
				return err
			})
		})
	}
}
