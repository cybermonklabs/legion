package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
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
	middle := r.child(924)
	putOutboxIssue(t, r.pool, r.records, middle)
	r.board.place(middle.Key, middle.DispatchStatus, r.tree, true)
	first := r.child(921)
	first.Parent = record.ParentOf(middle.Key)
	reviewer := r.running(first.Key, claim.RoleReviewer, supervise.StateIdle)
	worker, active := r.seedFailedWorker(first, reviewer)
	second := r.child(922)
	other := r.running(second.Key, claim.RoleImplementer, supervise.StateIdle)
	r.seedChild(second, other)
	var executor atomic.Pointer[outbox]
	var refusals ownRecoveryRefusals
	r.o.outboxAttached = func(out *outbox) {
		refusals.attach(out)
		executor.Store(out)
	}
	r.boot()
	reviewerShim := r.dialShim(pauseRigBootToken(reviewer.Token))
	otherShim := r.dialShim(pauseRigBootToken(other.Token))
	r.detachRoot(first, second, middle)

	fresh := r.failedWorkerRecovery(worker, active)
	r.wantWarnings("failed-worker producer", first.Key)

	compact := r.providerRecovery(reviewer, "fresh_session")
	r.answerCompaction(reviewerShim, compact, true)
	r.wantMark(reviewer.Token, "provider-errors", 1, "compact", "ran")
	r.wantWarnings("provider-errors producer and executor for the same issue", first.Key)

	// Change the local stop after the producer queued its row. The executor
	// must find the ancestor even though the tree's root is still absent.
	r.board.place(middle.Key, "backlog", r.tree, true)
	tag, err := r.pool.Exec(r.ctx, `update issues set status = 'backlog' where key = $1 and tree = $2 and status <> 'backlog'`, middle.Key, r.tree)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the recorded middle ancestor %s to backlog: wrote %d rows, error %v", middle.Key, tag.RowsAffected(), err)
	}
	launches := len(r.rt.launchesOf(worker.Token))
	err = r.executeFailedWorkerRecovery(executor.Load(), fresh, active)
	if n := refusals.seen.Load(); n != 0 {
		t.Fatalf("the missing-root guard submitted %d RecoveryRefused facts, want none", n)
	}
	if err != nil {
		t.Fatalf("the missing-root guard did not settle the queued recovery: %v", err)
	}
	mark := r.wantMark(worker.Token, "failed-worker", 1, "fresh_session", "spent")
	if want := "ancestor " + middle.Key + " is in backlog"; mark.refusal != want {
		t.Fatalf("the missing-root guard spent the recovery for %q, want %q", mark.refusal, want)
	}
	r.sameSessionAndLaunches(worker, launches, "the missing-root guard")
	r.wantOpenFailedEntry(worker, active)
	r.effects(first.Key).want(t, "after the missing-root guard", []string{"fresh_session", "compact"}, nil)
	if n := r.count(`select count(*) from outbox where id = $1`, fresh.id); n != 0 {
		t.Fatalf("the missing-root guard left its settled row %d in the outbox", fresh.id)
	}
	r.wantWarnings("failed-worker executor with its middle ancestor in backlog", first.Key)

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
		c, active := r.seedFailedWorker(child)
		r.boot()
		r.detachRoot(child)

		r.failedWorkerRecovery(c, active)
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
		var executor atomic.Pointer[outbox]
		r.o.outboxAttached = func(out *outbox) { executor.Store(out) }
		r.boot()
		r.detachRoot(child)
		r.wantWarnings("before the stall rule")
		r.sweepStalledChild(executor.Load(), c)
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
	r.board.place(issue.Key, issue.DispatchStatus, *issue.Parent, true)
}

func (r *missingRootLogRig) seedFailedWorker(issue record.Issue, others ...supervise.Claim) (supervise.Claim, record.Run) {
	r.t.Helper()
	const entry = 11
	c := r.failedClaim(issue, claim.RoleImplementer)
	c.ServingGeneration, c.GivenEntry, c.ServedEntry = issue.Generation, entry, entry
	r.seedChild(issue, append(others, c)...)
	active := seedEntryRun(r.t, r.pool, issue.Key, c.Role, record.RunEntry{Entry: entry, Task: "Work the implementation."}, r.clock.Now())

	// This fixture delivers the terminal fact itself, after it detaches the
	// root. Do not let boot replay the seeded failure with the root present.
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.MarkProcessed(ctx, tx, terminalSource, terminalEventID(c, c.State))
		return err
	}); err != nil {
		r.t.Fatalf("record the boot replay receipt for %s: %v", c.Token, err)
	}
	return c, active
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

func (r *missingRootLogRig) sweepStalledChild(out *outbox, c supervise.Claim) {
	r.t.Helper()
	if out == nil {
		r.t.Fatal("the daemon did not attach its fact handlers")
	}
	var admission *admit.Admission
	for _, handler := range out.handlers {
		if a, ok := handler.(*admit.Admission); ok {
			admission = a
			break
		}
	}
	if admission == nil {
		r.t.Fatal("the daemon did not attach its admission handler")
	}

	// A normal admission pass releases the child's slot when it notices the
	// detached root. Give the entry sweep a slot to read in the same locked
	// transaction as the arm inspection and the real fact.
	if err := out.settling(r.ctx, func(ctx context.Context, tx pgx.Tx) error {
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		index := 0
		for _, slot := range slots {
			index = max(index, slot.Index+1)
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: c.Issue, Index: index, AdmittedAt: r.clock.Now()}); err != nil {
			return err
		}
		// Keep the implementing place selected, but record the architect
		// as the worker of its open run. The stall reader weighs that role.
		tag, err := tx.Exec(ctx, `update step_starts set role = 'architect', claim = $2
			where issue = $1 and run = 'open' and role = 'implementer'`, c.Issue, string(c.Token))
		if err != nil || tag.RowsAffected() != 1 {
			return fmt.Errorf("seed the child's open architect run: wrote %d rows, error %v", tag.RowsAffected(), err)
		}
		arms, err := admission.ArchitectStallArms(ctx, tx)
		if err != nil {
			return err
		}
		if want := []record.ArchitectStallArm{record.ArchitectClaimUnreachable}; !slices.Equal(arms[c.Issue], want) {
			return fmt.Errorf("%s: stall arms = %v, want %v before the entry sweep", c.Issue, arms[c.Issue], want)
		}
		result, err := intake.ApplyHandlers(ctx, tx, intake.EntrySweep{}, out.handlers)
		if err == nil && result.Refusal != nil {
			return fmt.Errorf("the entry sweep was refused: %+v", result.Refusal)
		}
		return err
	}); err != nil {
		r.t.Fatalf("apply the missing-root entry sweep: %v", err)
	}
}

func (r *missingRootLogRig) wantOpenFailedEntry(c supervise.Claim, active record.Run) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, c.Issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Tree != r.tree || issue.Generation == 0 || issue.Generation != active.Ref.Generation() {
			return fmt.Errorf("issue record = %+v, want tree %s and generation %d", issue, r.tree, active.Ref.Generation())
		}
		run, found, err := r.records.RunOfClaim(ctx, tx, c.Issue, issue.Generation, c.Token)
		if err != nil {
			return err
		}
		if !found || run.Ref != active.Ref || run.Mark != record.RunOpen || run.Claim != c.Token ||
			run.Role != c.Role || run.Entry.Entry == 0 || run.Entry.Entry != c.GivenEntry {
			return fmt.Errorf("run = %+v (found %t), want open run %v raising entry %d", run, found, active.Ref, c.GivenEntry)
		}
		return nil
	}); err != nil {
		r.t.Fatalf("%s did not keep its exact failed entry: %v", c.Token, err)
	}
}

func (r *missingRootLogRig) failedWorkerRecovery(c supervise.Claim, active record.Run) ownRecoveryRow {
	r.t.Helper()
	r.wantOpenFailedEntry(c, active)
	failed := r.stored(c.Token)
	fact := intake.ClaimFailedOf(failed, r.supervisor().deps.Limits)
	if failed.State != supervise.StateFailed || fact.Cause != supervise.CauseProviderError ||
		fact.Issue != c.Issue || fact.Role != c.Role || fact.Launch == 0 || fact.Launch != c.Generation ||
		fact.Run != active.Ref.Generation() || fact.Entry != c.GivenEntry {
		r.t.Fatalf("%s: stored claim is %s and yields failure %+v, want failed/provider_error for launch %d, run %d, entry %d",
			c.Token, failed.State, fact, c.Generation, active.Ref.Generation(), c.GivenEntry)
	}
	r.effects(c.Issue).want(r.t, "before delivering the worker failure", nil, nil)
	r.wantWarnings("before delivering the worker failure")
	// A failed provider turn could also invoke the provider-errors reader
	// and mask a missing warning at the failed-worker caller.
	r.applyFact(terminalSource, "missing-root-worker-failed", fact)
	return r.wantQueuedRecovery(c, record.RecoveryFailedWorker, "fresh_session")
}

func (r *missingRootLogRig) executeFailedWorkerRecovery(out *outbox, row ownRecoveryRow, active record.Run) error {
	r.t.Helper()
	if out == nil {
		r.t.Fatal("the daemon did not attach its outbox executor")
	}
	// The automatic lane holds this row. Lease and run it synchronously so a
	// guard regression returns its error instead of retrying until timeout.
	var leased record.OutboxRow
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		leased, found, err = r.records.ClaimRow(ctx, tx, row.id, r.dueNow().Add(time.Hour), time.Hour)
		if err == nil && !found {
			err = fmt.Errorf("queued recovery row %d could not be leased", row.id)
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	var payload record.SuperviseRequest
	if err := json.Unmarshal(leased.Payload, &payload); err != nil || payload.Generation != active.Ref.Generation() ||
		payload.Recovery == nil || payload.Recovery.Case != record.RecoveryFailedWorker {
		r.t.Fatalf("leased recovery payload = %s (%v), want failed-worker recovery of run %d", leased.Payload, err, active.Ref.Generation())
	}
	return out.recovery(r.ctx, leased, payload)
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
	if recovery == record.RecoveryFailedWorker && mark.FailedLaunch != c.Generation {
		r.t.Fatalf("%s: queued recovery has failed launch %d, want %d", c.Token, mark.FailedLaunch, c.Generation)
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
