package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAMissingTreeRootIsLoggedOncePerIssue(t *testing.T) {
	t.Parallel()
	r := newMissingRootLogRig(t)
	first := r.child(921)
	worker := r.failedClaim(first, claim.RoleImplementer)
	reviewer := r.running(first.Key, claim.RoleReviewer, supervise.StateIdle)
	r.seedChild(first, worker, reviewer)
	second := r.child(922)
	other := r.running(second.Key, claim.RoleImplementer, supervise.StateIdle)
	r.seedChild(second, other)
	r.boot()
	reviewerShim := r.dialShim(pauseRigBootToken(reviewer.Token))
	otherShim := r.dialShim(pauseRigBootToken(other.Token))
	r.detachRoot(first, second)

	fresh := r.failedWorkerRecovery(worker)
	r.fresh(worker, fresh, len(r.rt.launchesOf(worker.Token)))
	r.wantMark(worker.Token, "failed-worker", 1, "fresh_session", "ran")
	r.wantWarnings("failed-worker producer and executor", first.Key)

	compact := r.providerRecovery(reviewer, "fresh_session")
	r.answerCompaction(reviewerShim, compact, true)
	r.wantMark(reviewer.Token, "provider-errors", 1, "compact", "ran")
	r.wantWarnings("second recovery of the same issue", first.Key)

	compact = r.providerRecovery(other)
	r.answerCompaction(otherShim, compact, true)
	r.wantMark(other.Token, "provider-errors", 1, "compact", "ran")
	// Both issues name the same missing root. The second warning proves that
	// the set uses the issue key, not the missing root's key.
	r.wantWarnings("recovery of another issue", first.Key, second.Key)
}

func TestEachReaderLogsAMissingTreeRoot(t *testing.T) {
	t.Parallel()
	t.Run("failed-worker rule", func(t *testing.T) {
		t.Parallel()
		r := newMissingRootLogRig(t)
		child := r.child(921)
		c := r.failedClaim(child, claim.RoleImplementer)
		r.seedChild(child, c)
		r.boot()
		r.detachRoot(child)

		r.failedWorkerRecovery(c)
		r.wantWarnings("failed-worker producer before the row can execute", child.Key)
	})
	t.Run("provider-errors decision", func(t *testing.T) {
		t.Parallel()
		r := newMissingRootLogRig(t)
		child := r.child(921)
		c := r.running(child.Key, claim.RoleImplementer, supervise.StateIdle)
		r.seedChild(child, c)
		r.boot()
		r.dialShim(pauseRigBootToken(c.Token))
		r.detachRoot(child)

		r.providerRecovery(c)
		r.wantWarnings("provider-errors producer before the row can execute", child.Key)
	})
	t.Run("executor guard", func(t *testing.T) {
		t.Parallel()
		r := newMissingRootLogRig(t)
		child := r.child(921)
		c := r.running(child.Key, claim.RoleImplementer, supervise.StateIdle)
		r.seedChild(child, c)
		r.boot()
		sh := r.dialShim(pauseRigBootToken(c.Token))

		// Queue through the real producer with the root still present. Only
		// the executor reads the missing root for this recovery.
		compact := r.providerRecovery(c)
		r.wantWarnings("provider-errors producer with the root still present")
		r.detachRoot(child)
		r.answerCompaction(sh, compact, true)
		r.wantMark(c.Token, "provider-errors", 1, "compact", "ran")
		r.wantWarnings("executor after the compaction ran", child.Key)
	})
	t.Run("stall rules", func(t *testing.T) {
		t.Parallel()
		r := newMissingRootLogRig(t)
		child := r.child(921)
		c := r.failedClaim(child, claim.RoleArchitect)
		r.seedChild(child, c)
		r.boot()
		r.detachRoot(child)
		r.seedStalledChildRun(c)

		r.applyFact("entry-sweep", "missing-root-stall", intake.EntrySweep{})
		r.wantQueuedRecovery(c, record.RecoveryClaimUnreachable, "fresh_session")
		r.wantWarnings("stall rule before the row can execute", child.Key)
	})
}

type missingRootLogRig struct {
	*ownRecoveryRig
	tree string
}

func newMissingRootLogRig(t *testing.T) *missingRootLogRig {
	t.Helper()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(920), phase.Implementing)
	putOutboxIssue(t, r.pool, r.records, root)
	r.board.show(root.Key, root.DispatchStatus)
	if _, err := r.st.OpenTreeLifecycle(r.ctx, r.project, root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the tree of %s: %v", root.Key, err)
	}
	return &missingRootLogRig{ownRecoveryRig: r, tree: root.Key}
}

func (r *missingRootLogRig) child(number int) record.Issue {
	issue := r.root(r.issue(number), phase.Implementing)
	issue.Tree, issue.Parent = r.tree, record.ParentOf(r.tree)
	return issue
}

func (r *missingRootLogRig) failedClaim(issue record.Issue, role claim.Role) supervise.Claim {
	c := r.running(issue.Key, role, supervise.StateFailed)
	c.Tree = issue.Tree
	c.Locator = nil
	c.FailedAt = r.clock.Now()
	c.FailureCause, c.Failure = supervise.CauseProviderError, "the provider refused the turn permanently"
	return c
}

func (r *missingRootLogRig) seedChild(issue record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	for i := range claims {
		claims[i].Tree = issue.Tree
	}
	r.seed(issue, claims...)
	r.board.place(issue.Key, issue.DispatchStatus, issue.Tree, true)
}

func (r *missingRootLogRig) detachRoot(children ...record.Issue) {
	r.t.Helper()
	// Model an inconsistent membership record after boot. The root still
	// exists by key (which the stall candidate reader needs), but is no
	// longer among the members that every recovery reader loads by tree.
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update issues set tree = $2 where key = $1 and tree = $1`, r.tree, r.issue(923))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("expected one root record for %s, moved %d", r.tree, tag.RowsAffected())
		}
		members, err := r.records.TreeIssues(ctx, tx, r.tree)
		if err != nil {
			return err
		}
		got := make([]string, 0, len(members))
		for _, member := range members {
			got = append(got, member.Key)
		}
		want := make([]string, 0, len(children))
		for _, child := range children {
			want = append(want, child.Key)
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			return fmt.Errorf("members of %s = %v, want only %v", r.tree, got, want)
		}
		return nil
	}); err != nil {
		r.t.Fatalf("make the root missing from its tree: %v", err)
	}
}

func (r *missingRootLogRig) seedStalledChildRun(c supervise.Claim) {
	r.t.Helper()
	// A run keeps the role it started under even when the plan changes. The
	// plan's implementing step gets this slot holder selected; the open
	// run's architect role gets it weighed by the stall rules. A child in
	// accepting would not make it through the open-worker-step filter.
	tag, err := r.pool.Exec(r.ctx, `update step_starts set role = 'architect', claim = $2
		where issue = $1 and run = 'open' and role = 'implementer'`, c.Issue, string(c.Token))
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("seed the child's open architect run: wrote %d rows, error %v", tag.RowsAffected(), err)
	}
}

func (r *missingRootLogRig) failedWorkerRecovery(c supervise.Claim) ownRecoveryRow {
	r.t.Helper()
	failed := r.stored(c.Token)
	if failed.State != supervise.StateFailed || failed.FailureCause != supervise.CauseProviderError {
		r.t.Fatalf("%s: stored state/cause = %s/%s, want failed/provider_error", c.Token, failed.State, failed.FailureCause)
	}
	// Deliver the failure fact independently of the turn report: a 400
	// would also invoke the provider-errors reader and mask a missing log
	// at the failed-worker caller.
	r.applyFact("supervise", "missing-root-worker-failed", intake.ClaimFailedOf(failed, r.supervisor().deps.Limits))
	return r.wantQueuedRecovery(c, record.RecoveryFailedWorker, "fresh_session")
}

func (r *missingRootLogRig) providerRecovery(c supervise.Claim, before ...string) ownRecoveryRow {
	r.t.Helper()
	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(c.Token, c.Generation, seq, 529)
	}
	r.awaitEffect(c.Issue, "compact", "provider-errors")
	if stored := r.stored(c.Token); stored.ProviderErrorRun != 6 || stored.Session != c.Session {
		r.t.Fatalf("%s: after six provider errors, run/session = %d/%q, want 6/%q", c.Token, stored.ProviderErrorRun, stored.Session, c.Session)
	}
	return r.wantQueuedRecovery(c, record.RecoveryProviderErrors, "compact", before...)
}

func (r *missingRootLogRig) wantQueuedRecovery(c supervise.Claim, recovery record.RecoveryCase, op string, before ...string) ownRecoveryRow {
	r.t.Helper()
	effects := r.effects(c.Issue)
	effects.want(r.t, string(recovery)+" producer", append(before, op), nil)
	row := effects.steps[len(before)]
	row.wantRef(r.t, "queued recovery", string(recovery), 1)
	var mark record.RecoveryMark
	var found bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mark, found, err = r.records.RecoveryMark(ctx, tx, c.Token, recovery)
		return err
	}); err != nil {
		r.t.Fatalf("read queued recovery mark for %s/%s: %v", c.Token, recovery, err)
	}
	if !found || mark.Outcome != record.RecoveryQueued || mark.Step != 1 || string(mark.Op) != op || mark.QueuedAt.IsZero() || !mark.EndedAt.IsZero() {
		r.t.Fatalf("%s/%s: mark = %+v (found %t), want queued %s step 1", c.Token, recovery, mark, found, op)
	}
	return row
}

func (r *missingRootLogRig) wantWarnings(where string, want ...string) {
	r.t.Helper()
	lines := loggedMessages(r.t, r.logs.String(), "recovery: the tree's root has no record among its members")
	got := make([]string, 0, len(lines))
	for _, line := range lines {
		issue, _ := line["issue"].(string)
		if line["level"] != "WARN" || line["root"] != r.tree || issue == "" {
			r.t.Fatalf("%s: missing-root diagnostic = %v, want WARN naming the issue and root %s", where, line, r.tree)
		}
		got = append(got, issue)
	}
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: missing-root warnings for issues %v, want %v", where, got, want)
	}
}
