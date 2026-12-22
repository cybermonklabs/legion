package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func testOwnRecoveryOpenChildCases(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name, status string
		at           phase.Phase
		root         bool
		missing      bool
		unlabelled   bool
	}{
		{name: "an open child under a root outside the workflow", status: "in_progress", at: phase.Done, root: true},
		{name: "a child whose root is missing", status: "in_progress", at: phase.Admitted, root: true, missing: true},
		{name: "a middle issue without the legion label", status: "in_progress", at: phase.Admitted, unlabelled: true},
		{name: "a middle issue in icebox", status: "icebox", at: phase.Admitted},
		{name: "a middle issue in done", status: "done", at: phase.Done},
		{name: "a middle issue in triage", status: "triage", at: phase.Admitted},
		{name: "a middle issue outside the workflow", status: "todo", at: phase.Done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnRecoveryRig(t)
			root := r.root(r.issue(932), phase.Admitted)
			r.seed(root)
			ancestor := root
			var parent string
			if !tc.root {
				ancestor = r.root(r.issue(933), phase.Admitted)
				ancestor.Tree, ancestor.Parent = root.Key, &root.Key
				parent = root.Key
				putOutboxIssue(t, r.pool, r.records, ancestor)
				r.board.place(ancestor.Key, ancestor.DispatchStatus, parent, true)
			}
			child := r.root(r.issue(934), phase.Implementing)
			child.Tree, child.Parent = root.Key, &ancestor.Key
			worker, active := seedOpenRecoveryChild(t, r, child)
			r.boot()
			sh := r.dialShim(pauseRigBootToken(worker.Token))

			// Set the standing after boot, without delivering a status or label
			// action that could close the child's work. No Part B stop decision
			// is supplied. A missing root here means absent from the tree's
			// members, not that the child's tree lifecycle has closed.
			ancestor.Status, ancestor.Phase, ancestor.HandedOver = tc.status, tc.at, !tc.unlabelled
			if tc.missing {
				ancestor.Tree = r.issue(935)
			}
			r.board.place(ancestor.Key, ancestor.Status, parent, ancestor.HandedOver)
			tag, err := r.pool.Exec(r.ctx, `update issues set status = $2, dispatch_status = $2, phase = $3, handed_over = $4, tree = $5
				where key = $1 and tree = $6`, ancestor.Key, ancestor.Status, string(ancestor.Phase), ancestor.HandedOver, ancestor.Tree, root.Key)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("set standing of %s: %v, rows %d", ancestor.Key, err, tag.RowsAffected())
			}
			got := r.recordOf(ancestor.Key)
			if got == nil || got.Status != ancestor.Status || got.Phase != ancestor.Phase || got.HandedOver != ancestor.HandedOver || got.Tree != ancestor.Tree {
				t.Fatalf("ancestor fixture = %+v, want %s / %s, legion label=%t, tree %s", got, ancestor.Status, ancestor.Phase, ancestor.HandedOver, ancestor.Tree)
			}
			if !tc.root && (got.Parent == nil || *got.Parent != root.Key) {
				t.Fatalf("middle issue %s is not recorded under root %s: %+v", ancestor.Key, root.Key, got)
			}
			if got := r.recordOf(child.Key); got == nil || got.Tree != root.Key || got.Parent == nil || *got.Parent != ancestor.Key ||
				got.Status != "in_progress" || got.Phase != phase.Implementing {
				t.Fatalf("child fixture = %+v, want an open implementation under %s in tree %s", got, ancestor.Key, root.Key)
			}

			failed, row := failOpenRecoveryChild(t, r, worker, active)
			fresh := r.fresh(failed, row, len(r.rt.launchesOf(worker.Token)), sh)
			wantRecoveredOpenChild(t, r, failed, fresh)
		})
	}
}

func seedOpenRecoveryChild(t *testing.T, r *ownRecoveryRig, child record.Issue) (supervise.Claim, record.Run) {
	t.Helper()
	const entry = 11
	worker := r.running(child.Key, claim.RoleImplementer, supervise.StateIdle)
	worker.Tree, worker.ServingGeneration = child.Tree, child.Generation
	worker.GivenEntry, worker.ServedEntry = entry, entry
	r.seed(child, worker)
	r.board.place(child.Key, child.DispatchStatus, *child.Parent, true)
	// The default plan seed opens a run but does not give it a numbered entry.
	active := seedEntryRun(t, r.pool, child.Key, worker.Role,
		record.RunEntry{Entry: entry, Task: "Work the implementation."}, r.clock.Now())
	if active.Mark != record.RunOpen || active.Claim != worker.Token || active.Role != worker.Role ||
		active.Ref.Generation() != child.Generation || active.Entry.Entry != entry {
		t.Fatalf("child's implementation run = %+v, want an open run at entry %d for %s", active, entry, worker.Token)
	}
	return worker, active
}

func failOpenRecoveryChild(t *testing.T, r *ownRecoveryRig, worker supervise.Claim, active record.Run) (supervise.Claim, ownRecoveryRow) {
	t.Helper()
	r.providerError(worker.Token, worker.Generation, 1, 400)
	event := terminalEventID(worker, supervise.StateFailed)
	// Wait for the real terminal fact to commit, not for an effect that it may have skipped.
	r.eventually("the daemon to apply "+event, func() bool {
		return r.count(`select count(*) from processed_events where source = $1 and event_id = $2`, terminalSource, event) == 1
	})
	failed := r.stored(worker.Token)
	fact := intake.ClaimFailedOf(failed, r.supervisor().deps.Limits)
	if failed.State != supervise.StateFailed || failed.Session != worker.Session || failed.Tree != worker.Tree ||
		fact.Issue != worker.Issue || fact.Role != worker.Role || fact.Cause != supervise.CauseProviderError ||
		fact.Launch != worker.Generation || fact.Run != active.Ref.Generation() || fact.Entry != active.Entry.Entry {
		t.Fatalf("child's terminal claim in %s / %q produced %+v; want the provider error for %s's launch %d, run generation %d, entry %d",
			failed.State, failed.Session, fact, worker.Token, worker.Generation, active.Ref.Generation(), active.Entry.Entry)
	}
	row := r.effects(worker.Issue).wantStep(t, "the open child's failed launch", "fresh_session", "failed-worker", 1)
	if got := r.count(`select count(*) from outbox_written where id = $1
		and payload->>'claim' = $2 and payload->>'tree' = $3 and payload->>'planTask' = $4
		and (payload->>'generation')::bigint = $5 and (payload->>'entry')::bigint = $6
		and (payload#>>'{recovery,failedLaunch}')::bigint = $7`,
		row.id, string(worker.Token), worker.Tree, active.Ref.Task().String(), fact.Run, fact.Entry, fact.Launch); got != 1 {
		t.Fatalf("recovery row %d does not name %s's exact task %s, generation %d, entry %d and failed launch %d",
			row.id, worker.Token, active.Ref.Task(), fact.Run, fact.Entry, fact.Launch)
	}
	return failed, row
}

func wantRecoveredOpenChild(t *testing.T, r *ownRecoveryRig, failed, fresh supervise.Claim) {
	t.Helper()
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	if err := store.TransactWith(r.ctx, r.pool, opts, func(ctx context.Context, tx pgx.Tx) error {
		got, found, err := r.st.ClaimOfProjectTx(ctx, tx, r.project, failed.Token)
		if err != nil {
			return err
		}
		if !found || got.Session != fresh.Session || got.Session == failed.Session || !supervise.SaidReady(got.State) {
			t.Fatalf("child claim = %s in session %q (found %t), want ready in replacement session %q, not %q",
				got.State, got.Session, found, fresh.Session, failed.Session)
		}
		mark := recoveryMarkRow(t, ctx, tx, failed.Token, "failed-worker")
		if mark.step != 1 || mark.op != "fresh_session" || mark.outcome != "ran" || mark.ended.IsZero() {
			t.Fatalf("child recovery mark = %+v, want ended failed-worker step 1 fresh_session / ran", mark)
		}
		readOwnRecoveryEffects(t, ctx, tx, failed.Issue).want(t, "after the child's fresh session registered", []string{"fresh_session"}, nil)
		issue, err := r.records.Issue(ctx, tx, failed.Issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Status != "in_progress" || issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("child issue after recovery = %+v, want an open implementation and no hold", issue)
		}
		return nil
	}); err != nil {
		t.Fatalf("read child claim and recovery outcome together: %v", err)
	}
}
