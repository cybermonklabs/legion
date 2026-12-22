package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// Run the production scoped finish against PostgreSQL. The handler provides a
// visible fact write and can fail after making it, without asking a real agent.
type recoveryAtomicHandler struct {
	records record.Store
	when    time.Time
	err     error
}

func (h *recoveryAtomicHandler) Apply(ctx context.Context, tx pgx.Tx, f intake.Fact) (intake.Result, error) {
	failed, ok := f.(intake.RecoveryRefused)
	if !ok {
		return intake.Result{}, errors.New("wanted the refused recovery fact")
	}
	row, err := record.NewOutboxRow(failed.Failed.Issue, record.Notice{Kind: "worker-died", Role: failed.Failed.Role}, h.when)
	if err != nil {
		return intake.Result{}, err
	}
	if err := h.records.Enqueue(ctx, tx, row); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, h.err
}

func TestRecoveryCompletionRollsBackTheFactMarkAndLeaseTogether(t *testing.T) {
	t.Parallel()
	for _, test := range []string{"fact write refused after its notice", "lease lost after the fact wrote its notice"} {
		t.Run(test, func(t *testing.T) {
			t.Parallel()
			st := testpg.CloneStore(t, "recovery_finish")
			pool, ctx, records := st.Pool(), t.Context(), record.NewStore()
			issue := record.Issue{Key: "TEST-201", Tree: "TEST-201", Project: testpg.Project,
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "in_progress", Generation: 1}
			project, err := claim.ProjectToken(issue.Project)
			if err != nil {
				t.Fatal(err)
			}
			token, err := claim.NewToken(project, issue.Key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			transact := func(write func(context.Context, pgx.Tx) error) {
				t.Helper()
				if err := store.TransactScoped(ctx, pool, "fixture for atomic recovery finish", treelock.Exclusive(), write); err != nil {
					t.Fatal(err)
				}
			}
			transact(func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing)
				return err
			})
			if _, err := st.OpenTreeLifecycle(ctx, project, issue.Tree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			c, err := st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: project, Issue: issue.Key, Tree: issue.Tree,
				Role: claim.RoleImplementer, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			var row record.OutboxRow
			transact(func(ctx context.Context, tx pgx.Tx) error {
				if err := record.EnqueueRecovery(ctx, tx, records, issue, token, c.Role, record.RecoveryFailedWorker, 1, c.Generation, at); err != nil {
					return err
				}
				var id int64
				if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&id); err != nil {
					return err
				}
				var held bool
				row, held, err = records.ClaimRow(ctx, tx, id, at.Add(time.Second), time.Hour)
				if err != nil || !held {
					t.Fatalf("claim the queued recovery: held=%t, err=%v", held, err)
				}
				return nil
			})
			ref := record.RecoveryRef{Case: record.RecoveryFailedWorker, Step: 1}
			run := recoveryRun{row: row, ref: ref, token: token, role: c.Role}
			affect := &recoveryAtomicHandler{records: records, when: at}
			out := &outbox{records: records, pool: pool, supervisor: &supervisor{}, handlers: []intake.Handler{affect}}
			wantErr := record.ErrOutboxLeaseLost
			broken := run
			if test == "fact write refused after its notice" {
				wantErr = errors.New("plant a failure from the fact adapter")
				affect.err = wantErr
			} else {
				broken.row.LeaseToken += "-replaced"
			}
			finish := func(run recoveryRun) error {
				return out.finishRecovery(ctx, run, c, record.RecoveryMark{Step: 1, Op: "fresh_session"}, record.RecoveryRefused,
					"the launch was refused", false, at)
			}
			if err := finish(broken); !errors.Is(err, wantErr) {
				t.Fatalf("fault returned %v, want %v", err, wantErr)
			}
			check := func(want record.RecoveryOutcome, wantNotices int, wantLease bool) {
				t.Helper()
				transact(func(ctx context.Context, tx pgx.Tx) error {
					mark, found, err := records.RecoveryMark(ctx, tx, c.Token, ref.Case)
					if err != nil || !found || mark.Outcome != want {
						t.Fatalf("mark = %+v (%t, %v), want %s", mark, found, err, want)
					}
					held, err := records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
					if err != nil || held != wantLease {
						t.Fatalf("recovery lease held = %t, %v; want %t", held, err, wantLease)
					}
					var count int
					if err := tx.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, issue.Key).Scan(&count); err != nil {
						return err
					}
					if count != wantNotices {
						t.Fatalf("worker-died rows = %d, want %d", count, wantNotices)
					}
					return nil
				})
			}
			check(record.RecoveryQueued, 0, true)
			affect.err = nil
			if err := finish(run); err != nil {
				t.Fatalf("finish with the real lease and no fact refusal: %v", err)
			}
			check(record.RecoverySpent, 1, false)
		})
	}
}
