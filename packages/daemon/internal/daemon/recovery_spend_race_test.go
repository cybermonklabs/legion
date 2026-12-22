package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTheDaemonRunsItsOwnRecoverySpend(t *testing.T) {
	t.Parallel()
	t.Run("two decisions race to send one notice", testProviderRecoverySpendRace)
}

func testProviderRecoverySpendRace(t *testing.T) {
	testdb.RequireUnderBazel(t)
	st := testpg.CloneStore(t, "legion_recovery_spend_test")
	pool, records := st.Pool(), record.NewStore()
	const key = testpg.Project + "-1"
	issue := record.Issue{Key: key, Tree: key, Project: testpg.Project, Phase: phase.Implementing, Generation: 1,
		Title: "Recover a phase worker", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Status: "in_progress", DispatchStatus: "in_progress"}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	ended := at.Add(-time.Hour)
	w := &workflowRuntime{records: records, admission: admit.New(records, nil, 1, issue.Project, quietLogger())}

	if err := store.TransactScoped(ctx, pool, "seed a due provider recovery", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
			return err
		}
		c := supervise.Claim{Token: token, Project: project, Issue: issue.Key, Tree: issue.Tree,
			Role: claim.RoleImplementer, Generation: issue.Generation, State: supervise.StateIdle,
			ProviderErrorRun: 6, ProviderErrorAt: at.Add(-time.Second)}
		if err := st.PutClaim(ctx, c); err != nil {
			return err
		}
		const recovery, op = record.RecoveryProviderErrors, "fresh_session"
		queued, err := records.QueueRecovery(ctx, tx, token, recovery, 2, op, 0, ended.Add(-time.Minute))
		if err != nil || !queued {
			return fmt.Errorf("seed queued fresh session: queued = %t, error = %v", queued, err)
		}
		if err := records.EndRecovery(ctx, tx, token, recovery, 2, 2, op, record.RecoveryRan, "", ended); err != nil {
			return err
		}
		generation, err := st.MintController(ctx, project, []byte("capability"))
		if err != nil {
			return err
		}
		registered, err := st.RegisterController(ctx, project, generation, "ses-controller", []byte("secret"), at, 0)
		if err != nil || !registered {
			return fmt.Errorf("register the controller: registered = %t, error = %v", registered, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The same-tree decisions are serialized, and the notice's cross-tree read
	// requires the exclusive project barrier. Capture both due decisions before
	// either writes, then race only their spends, each under that barrier.
	var decisions [2]struct {
		claim  supervise.Claim
		reason string
	}
	for i := range decisions {
		if err := store.TransactScopedReadOnly(ctx, pool, "read a due provider recovery", treelock.ForIssues(issue.Key), func(ctx context.Context, tx pgx.Tx) error {
			current, found, err := st.ClaimOfProjectTx(ctx, tx, project, token)
			if err != nil || !found {
				return fmt.Errorf("read the provider claim: found = %t, error = %v", found, err)
			}
			mark, found, err := records.RecoveryMark(ctx, tx, token, record.RecoveryProviderErrors)
			if err != nil {
				return err
			}
			due, _ := record.ProviderErrorDue(mark, found, current.ProviderErrorRun, current.ProviderErrorAt, current.CleanTurnAt)
			if !found || mark.Step != 2 || mark.Outcome != record.RecoveryRan || due != record.DueNotice {
				return fmt.Errorf("decision %d: recovery mark %+v (found %t), due result %v; want step 2 ran and a notice due", i+1, mark, found, due)
			}
			decisions[i].claim = current
			decisions[i].reason = providerRecoveryReason("six turns ended in provider errors", mark)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	finished := make(chan error, len(decisions))
	for i, decision := range decisions {
		go func() {
			tried := false
			err := store.TransactScoped(ctx, pool, "spend a due provider recovery", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				if tried {
					return fmt.Errorf("decision %d retried its spend", i+1)
				}
				tried = true
				return w.spendProviderRecovery(ctx, tx, issue, decision.claim, decision.reason, at)
			})
			finished <- err
		}()
	}
	for range decisions {
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}

	var architect, controller int
	var mark record.RecoveryMark
	if err := store.TransactScopedReadOnly(ctx, pool, "read the spent provider recovery and its notices", treelock.ForIssues(issue.Key), func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		mark, found, err = records.RecoveryMark(ctx, tx, token, record.RecoveryProviderErrors)
		if err != nil || !found {
			return fmt.Errorf("read the settled recovery: found = %t, error = %v", found, err)
		}
		return tx.QueryRow(ctx, `select count(*) filter (where kind = 'notice'), count(*) filter (where kind = 'controller_notice')
			from outbox where issue = $1 and payload->>'kind' = 'provider-errors'`, issue.Key).Scan(&architect, &controller)
	}); err != nil {
		t.Fatal(err)
	}
	// Removing the conditional spend, or writing the notice even when the
	// spend loses, adds a second architect row. Controller dedup alone hides it.
	if architect != 1 || controller != 1 {
		t.Errorf("provider-errors outbox rows: %d architect and %d controller, want one each", architect, controller)
	}
	if mark.Outcome != record.RecoverySpent || !mark.ToldAt.Equal(at) {
		t.Errorf("recovery is %q, told at %v; want spent and told at %v", mark.Outcome, mark.ToldAt, at)
	}
}
