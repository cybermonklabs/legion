package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func expectBaselines(t *testing.T, r *shownWorkerRig, after string, want ...string) {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select format('%s of %s: %s in %s, unrecorded %s', issue, project, states, trees, unrecorded)
		from selected_claim_states`)
	if err != nil {
		t.Fatalf("read the baselines after %s: %v", after, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the baselines after %s: %v", after, err)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("after %s the baselines are\n%q\nwant\n%q", after, got, want)
	}
}

func TestEachLaneKeepsOneBaselineOfAnIssueThroughWritesAndBoots(t *testing.T) {
	t.Parallel()
	const untouched = `LEGION-404 of LEGION: {} in {}, unrecorded f`
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	peer := startClaimPeer(t, r)
	r.issue = peerClaimIssue
	peerToken, err := claim.AgentToken("other", peerClaimIssue, "a")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name   string
		update workerUpdate
		want   []string
	}{
		{"the peer's issue", putPeerIssue(peer, phase.Implementing, "in_progress"), []string{
			untouched,
			`OTHER-12 of OTHER: {} in {}, unrecorded f`,
		}},
		{"the queue of LEGION's claim on it", r.put(peerIssueImplementer, supervise.StateQueued), []string{
			untouched,
			`OTHER-12 of LEGION: {"implementer": "queued"} in {OTHER-12}, unrecorded t`,
			`OTHER-12 of OTHER: {} in {}, unrecorded f`,
		}},
		{"the turn of LEGION's claim", r.put(peerIssueImplementer, supervise.StateWorking), []string{
			untouched,
			`OTHER-12 of LEGION: {"implementer": "working"} in {OTHER-12}, unrecorded t`,
			`OTHER-12 of OTHER: {} in {}, unrecorded f`,
		}},
		{"the queue of the peer's own claim", func(ctx context.Context) error {
			_, err := peer.claims.PutClaim(ctx, supervise.Claim{Token: peerToken, Project: "other", Tree: peerClaimIssue, Issue: peerClaimIssue,
				Role: claim.RoleImplementer, Generation: 1, Session: "ses-peer-implementer", State: supervise.StateQueued})
			return err
		}, []string{
			untouched,
			`OTHER-12 of LEGION: {"implementer": "working"} in {OTHER-12}, unrecorded t`,
			`OTHER-12 of OTHER: {"implementer": "queued"} in {OTHER-12}, unrecorded f`,
		}},
	} {
		r.write(t, step.name, step.update)
		expectBaselines(t, r, step.name, step.want...)
		r.write(t, step.name+", written again", step.update)
		expectBaselines(t, r, step.name+", written again", step.want...)
	}

	if _, err := r.pool.Exec(t.Context(), `update claims set state = case project when 'legion' then 'failed' else 'working' end
		where issue = $1`, peerClaimIssue); err != nil {
		t.Fatalf("move both claims with no publication: %v", err)
	}
	expectBaselines(t, r, "both claims' moves with no publication", untouched,
		`OTHER-12 of LEGION: {"implementer": "working"} in {OTHER-12}, unrecorded t`,
		`OTHER-12 of OTHER: {"implementer": "queued"} in {OTHER-12}, unrecorded f`)
	r.restart(t)
	expectBaselines(t, r, "LEGION's boot", untouched,
		`OTHER-12 of LEGION: {"implementer": "failed"} in {OTHER-12}, unrecorded t`,
		`OTHER-12 of OTHER: {"implementer": "queued"} in {OTHER-12}, unrecorded f`)
	for _, after := range []string{"the peer's boot", "another boot of each lane"} {
		startClaimPeer(t, r)
		expectBaselines(t, r, after, untouched,
			`OTHER-12 of LEGION: {"implementer": "failed"} in {OTHER-12}, unrecorded t`,
			`OTHER-12 of OTHER: {"implementer": "working"} in {OTHER-12}, unrecorded f`)
		r.restart(t)
	}
	expectBaselines(t, r, "LEGION's last boot", untouched,
		`OTHER-12 of LEGION: {"implementer": "failed"} in {OTHER-12}, unrecorded t`,
		`OTHER-12 of OTHER: {"implementer": "working"} in {OTHER-12}, unrecorded f`)
}

func TestARefusedWriteTakesBackTheBaselinesItUpdatedAndInserted(t *testing.T) {
	t.Parallel()
	const (
		child   = "LEGION-405"
		before  = `LEGION-404 of LEGION: {"implementer": "queued"} in {LEGION-404}, unrecorded f`
		refusal = "refused with 2 baselines written"
	)
	childTester := taskAgent{"a", "tester", claim.RoleTester, mustClaimToken(t, child, claim.RoleTester)}
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	r.write(t, "implementer's queue", r.put(taskImplementer, supervise.StateQueued))
	expectBaselines(t, r, "implementer's queue", before)
	if _, err := r.pool.Exec(t.Context(), `create function refuse_written_baselines() returns trigger language plpgsql as $$
		declare
			written bigint;
		begin
			select count(*) into written from selected_claim_states where xmin = pg_current_xact_id()::xid;
			raise exception 'refused with % baselines written', written;
		end $$;
		create constraint trigger refuse_written_baselines after insert or update on claims
			deferrable initially deferred for each row execute function refuse_written_baselines()`); err != nil {
		t.Fatalf("refuse the commits that write a claim: %v", err)
	}

	write := r.together(r.put(taskImplementer, supervise.StateWorking), r.putOn(shownWorkerIssue, child, childTester, supervise.StateQueued))
	err := write(t.Context())
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Message != refusal {
		t.Fatalf("the commit ended with %v, want %q", err, refusal)
	}
	expectBaselines(t, r, "the refused commit", before)

	if _, err := r.pool.Exec(t.Context(), `drop trigger refuse_written_baselines on claims; drop function refuse_written_baselines()`); err != nil {
		t.Fatalf("accept the commits again: %v", err)
	}
	r.write(t, "the same write, accepted", write)
	expectBaselines(t, r, "the same write, accepted",
		`LEGION-404 of LEGION: {"implementer": "working"} in {LEGION-404}, unrecorded f`,
		`LEGION-405 of LEGION: {"tester": "queued"} in {LEGION-404}, unrecorded t`)
}

func publishBehindAHeldFirstBaseline(t *testing.T, r, behind *shownWorkerRig, issue, waitsOn string, first, second workerUpdate) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `create function hold_first_baseline() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(8101, 1);
			return new;
		end $$;
		create trigger hold_first_baseline before insert on selected_claim_states
			for each row when (new.issue = '`+issue+`') execute function hold_first_baseline()`); err != nil {
		t.Fatalf("hold the publisher that inserts %s's baseline: %v", issue, err)
	}
	holdEnds, release := r.hold(t, func(ctx context.Context) error {
		return store.Transact(ctx, r.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(8101, 1)`)
			return err
		})
	})
	firstEnds := startWorkerUpdate(t.Context(), first)
	r.awaitEndsOrLockWaits(t, 1, firstEnds)

	backends := make(chan uint32, 1)
	secondEnds := startWorkerUpdate(t.Context(), func(ctx context.Context) error {
		return store.Transact(ctx, behind.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			backends <- tx.Conn().PgConn().PID()
			return second(ctx)
		})
	})
	r.awaitEndsOrLockWaits(t, 2, firstEnds, secondEnds)
	var waits bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn(waitsOn)+`)`,
		testwait.Receive(t, "the second publisher's backend", backends)).Scan(&waits); err != nil {
		t.Fatalf("read what the second publisher waits on: %v", err)
	}
	if !waits {
		t.Errorf("while the first publisher is held at its insert, the second waits on no %s lock", waitsOn)
	}
	release()
	finishWorkerUpdates(t, holdEnds, firstEnds, secondEnds)
}

func TestAPublisherBehindOneHeldAtItsFirstBaselineUpdatesThatBaseline(t *testing.T) {
	t.Parallel()

	t.Run("two claim writes, the second behind the lane's token lock", func(t *testing.T) {
		const issue = "LEGION-405"
		implementer := taskAgent{"a", "implementer", claim.RoleImplementer, mustClaimToken(t, issue, claim.RoleImplementer)}
		tester := taskAgent{"b", "tester", claim.RoleTester, mustClaimToken(t, issue, claim.RoleTester)}
		r := newShownWorkerRig(t, taskImplementer)
		r.publish(t)
		publishBehindAHeldFirstBaseline(t, r, r, issue, "advisory",
			r.putOn(shownWorkerIssue, issue, implementer, supervise.StateQueued),
			r.putOn(shownWorkerIssue, issue, tester, supervise.StateQueued))
		expectBaselines(t, r, "both claim writes",
			`LEGION-404 of LEGION: {} in {}, unrecorded f`,
			`LEGION-405 of LEGION: {"tester": "queued", "implementer": "queued"} in {LEGION-404}, unrecorded t`)
	})

	t.Run("the lane's first boot, then a peer's phase entry behind the lane's counter alone", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
		r.launchTasks(t, taskImplementer, taskImplementer2)
		r.write(t, "implementer's queue", r.put(taskImplementer, supervise.StateQueued))
		r.write(t, "implementer-2's turn", r.put(taskImplementer2, supervise.StateWorking))
		peer := startClaimPeer(t, r)
		expectBaselines(t, r, "the peer's boot, before any boot of LEGION")
		publishBehindAHeldFirstBaseline(t, r, peer, r.issue, "transactionid", func(ctx context.Context) error {
			return store.Transact(ctx, r.claims.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				schema, err := r.claims.SchemaVersionTx(ctx, tx)
				if err != nil {
					return err
				}
				return r.workflow.queueStateBoot(ctx, tx, stateTestRun, api.Settings{}, int64(schema), nil)
			})
		}, peer.enter(taskImplementer2, 1))
		expectBaselines(t, r, "LEGION's first boot and implementer-2's phase entry",
			`LEGION-404 of LEGION: {"implementer": "working"} in {LEGION-404}, unrecorded f`)
	})
}
