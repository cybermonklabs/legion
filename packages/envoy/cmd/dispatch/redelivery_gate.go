package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// The webhook redelivery gate keeps the sweep a Dispatch before this release ran and the Envoy
// listener's sweep from running at once, in either direction of a release, with no change to the
// earlier build:
//
//   - That build ran each sweep under the lease earlierSweepLease (duty.Exclusive): a session-level
//     advisory lock it tries for and skips its sweep without, then a read of duty_passes that skips
//     the sweep when a pass has served its period. A Dispatch of this release takes that lock and
//     keeps it for the life of the process (redeliveryGate), so no earlier sweep starts beside it.
//   - While it holds the lock it keeps every duty_passes row of the lease, and the row of the
//     earlier build's period (earlierSweepPeriod), at gateFenceBoundary, the fence: an earlier
//     process that takes the lock after this one lost it, by a kill or a lost connection, finds
//     its period served and skips, however long that takes. Only a hand-back lowers it
//     (redeliveryGate.handBack, at SIGTERM, and `envoy-dispatch redelivery-handoff`).
//   - With the lock held and the earlier build's limits carried into the listener's hold
//     (holdCarry), it opens the gate in the listener's bucket (redeliver.GateState) for
//     gateOpenFor, and opens it again every gateRenewEvery after it has checked again that its
//     session holds the lock. The listener's sweep sends GitHub nothing unless the gate stays open
//     for more than githubapp.RequestTimeout and five seconds more (redeliver.Sweeper.Gate).
//   - A hand-back closes the gate, waits until every request the listener can have sent under
//     it, whenever its read of the gate returned, has ended and struck the listener's hold (the
//     gate's LastStrikeBy and gateDrainMargin), carries that hold into the GitHub rate limits the
//     earlier build reads before each of its requests, lowers the fence to the end of that hold (or
//     to now), and only then gives the lock back.
//
// So the listener's sweep sends only while no earlier sweep can run and every limit that sweep met
// has been carried, and an earlier sweep runs only after every limit the listener met has been
// carried to it. The gate carries the epoch of its writer's take (the database's clock at the take,
// which grows with every take and goes on growing after a restore or a move of the database), and a
// writer that finds a later epoch writes nothing, so a process that lost the lock while it renewed
// cannot open a gate its successor closed; `envoy-dispatch redelivery-handoff` closes a gate of any
// epoch, since it holds the lock.

// earlierSweepLease is the lease every sweep of a Dispatch before this release ran under:
// webhookRedeliveryLease of that build's internal/dispatch/redeliver (cybermonklabs/legion
// e8e1d26bdf25, legion-envoy-v40.40.1), which its Sweeper.Run hands duty.Exclusive.
const earlierSweepLease = "webhook-redelivery"

// earlierSweepLeaseNamespace is the first key of every lease duty.Exclusive takes, duty's own
// leaseNamespace ("LOOP"), which duty does not export. TestTheGateTakesTheLeaseTheEarlierSweepRunsUnder
// ties the two: duty.LeaseHeld finds the lock the gate takes, and duty.Exclusive skips beside it.
const earlierSweepLeaseNamespace int32 = 0x4C4F4F50

// earlierSweepPeriod is the period the earlier build's loop hands duty.Exclusive: duty.LeasePeriod
// of redeliver.Interval's two minutes in that build, 108 seconds. A deployment never set another
// (DISPATCH_TEST_REDELIVERY_INTERVAL was read only under the test hooks); a row at another period
// that an earlier process wrote is fenced too (fenceEveryPeriod).
const earlierSweepPeriod = 108 * time.Second

// gateFenceBoundary is the boundary the fence writes: later than any tick an earlier process will
// ever be due at, so its every tick finds its period served (duty's readPeriod: a row whose
// boundary is at or after the tick's).
var gateFenceBoundary = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

const (
	// gateTakeRetry is how long a process that did not get the lock waits before it tries again.
	gateTakeRetry = 5 * time.Second
	// gateRenewEvery is how often the holder checks its lock, raises the fence and opens the gate.
	gateRenewEvery = 2 * time.Second
	// gateOpenFor is how long past each write the gate stays open. The listener sends while it has
	// more than 25 seconds left (redeliver's gateSendBound), so for 4 seconds after a write, two
	// renewals. It is kept short because a hand-back waits on it (gateDrainMargin).
	gateOpenFor = 29 * time.Second
	// gateStatementTimeout bounds each statement and each bucket call of the gate.
	gateStatementTimeout = 5 * time.Second
	// gateDrainMargin is what a hand-back waits past the gate's LastStrikeBy, the moment by which
	// every request the listener can have started under the gate has ended and the strike its
	// answer called for has landed or been given up: the offset between the listener's clock,
	// which judged the gate, and this process's, which wrote it, with the moment between the
	// listener's check and its request and a write's flight; NTP keeps the offset far smaller.
	//
	// So a hand-back that closes the gate a write opened for gateOpenFor waits until that write
	// plus 29 s - 25 s + 20 s + 3 s + 1 s, 28 s. The holder writes no gate once SIGTERM has come
	// (hold), so the hand-back after SIGTERM ends 28 s after it and a write still in flight, with
	// the carry and the fence's two statements after: within stopGrace's 30 s, which
	// TestAHandBackEndsWithinTheStopGrace holds.
	gateDrainMargin = time.Second
	// gateGiveUpAfter is how many renewals in a row may write no gate before the holder gives the
	// lease up, its fence left standing: a process that cannot open the bucket, carry the earlier
	// sweep's limits or write the gate keeps the listener's sweep shut while it holds the lease,
	// and another process may be able to. Five renewals are 10 s.
	gateGiveUpAfter = 5
	// gateGiveUpWait is how long a holder that gave the lease up waits before it tries again, three
	// of another process's tries (gateTakeRetry), so one that can open the gate takes the lease
	// first.
	gateGiveUpWait = 3 * gateTakeRetry
)

// gateDrainCap is the latest a hand-back drains to: what a gate opened for gateOpenFor right now
// would ask for, 28 s from now (gateDrainMargin says how that is built). A gate open longer than
// that was written by no Dispatch of this release, so draining to it protects no request the
// listener could have sent and would hold the exit for as long as its until names.
func gateDrainCap() time.Time {
	return redeliver.GateState{Until: time.Now().Add(gateOpenFor)}.LastStrikeBy().Add(gateDrainMargin)
}

const (
	takeEarlierSweepLease = `select pg_try_advisory_lock($1, hashtext($2))`
	freeEarlierSweepLease = `select pg_advisory_unlock($1, hashtext($2))`
	// holdsEarlierSweepLease answers whether this session holds the lease: duty's leaseHeld kept
	// to pg_backend_pid().
	holdsEarlierSweepLease = `
		select exists (
			select 1 from pg_locks
			where locktype = 'advisory' and granted and objsubid = 2 and pid = pg_backend_pid()
			  and database = (select oid from pg_database where datname = current_database())
			  and classid = $1::oid and objid = hashtext($2)::oid)`
	// fenceEarlierPeriod writes the row of earlierSweepPeriod ($1 its key, $2 the boundary, $3 the
	// period), as duty's recordPass does.
	fenceEarlierPeriod = `
		insert into duty_passes (lease, boundary, period_ns) values ($1, $2, $3)
		on conflict (lease) do update set boundary = excluded.boundary`
	// fenceEveryPeriod sets the boundary of every row of the lease ($1): the row each period keeps,
	// <name>/<period_ns>, and the row the builds before those kept under the name alone.
	fenceEveryPeriod = `update duty_passes set boundary = $2 where lease = $1 or starts_with(lease, $1 || '/')`
	// leaseHolder names the session that holds the lease, for a refusal.
	leaseHolder = `
		select l.pid, coalesce(a.application_name, ''), coalesce(a.backend_start::text, '')
		from pg_locks l left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.database = (select oid from pg_database where datname = current_database())
		  and l.classid = $1::oid and l.objid = hashtext($2)::oid
		limit 1`
	// readFence lists the rows of the lease.
	readFence = `
		select lease, period_ns, boundary from duty_passes
		where lease = $1 or starts_with(lease, $1 || '/') order by lease`
)

// errLeaseLost is a fence statement whose session no longer holds the lease.
var errLeaseLost = errors.New("this session no longer holds the lease of the earlier Dispatch's webhook redelivery sweep")

// errGateSuperseded is a gate write that found the epoch of a later take in the bucket.
var errGateSuperseded = errors.New("a later take of the earlier sweep's lease wrote the redelivery gate")

// leaseSession is the connection the lease is held on: the lease pool's in the server, a dedicated
// connection in `envoy-dispatch redelivery-handoff`.
type leaseSession interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// fence sets the boundary of every duty_passes row of the earlier sweep's lease, and of the row
// of earlierSweepPeriod, to boundary, in one transaction on session and only while session holds
// the lease (errLeaseLost otherwise). It answers the database's clock in that transaction, in
// microseconds since 1970: the epoch a take gives its gate. A transaction id would do on one
// database, but a database restored from a backup or moved draws its ids again from below the ones
// its gates were written under, and its clock goes on.
func fence(ctx context.Context, session leaseSession, boundary time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
	defer cancel()
	tx, err := session.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var held bool
	if err := tx.QueryRow(ctx, holdsEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&held); err != nil {
		return 0, err
	}
	if !held {
		return 0, errLeaseLost
	}
	period := earlierSweepPeriod.Nanoseconds()
	if _, err := tx.Exec(ctx, fenceEarlierPeriod, earlierSweepLease+"/"+strconv.FormatInt(period, 10), boundary, period); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, fenceEveryPeriod, earlierSweepLease, boundary); err != nil {
		return 0, err
	}
	var epoch int64
	if err := tx.QueryRow(ctx, `select (extract(epoch from clock_timestamp()) * 1000000)::bigint`).Scan(&epoch); err != nil {
		return 0, err
	}
	return epoch, tx.Commit(ctx)
}

// writeGate writes gate as hook's gate in kv unless the bucket's gate names a later epoch
// (errGateSuperseded): a read, then a compare-and-set over the revision read, read again at a
// conflict. The gate it writes keeps the latest until the gate was ever opened to, the bucket's
// LastUntil and Until and gate's own Until, as its LastUntil, a close's too, and it answers what it
// wrote.
func writeGate(ctx context.Context, kv bus.KeyValue, hook string, gate redeliver.GateState) (redeliver.GateState, error) {
	return putGate(ctx, kv, hook, gate, false)
}

// putGate is writeGate that, with overrule, writes over a gate of any epoch: what
// `envoy-dispatch redelivery-handoff` does under the lock, whoever wrote the gate it finds.
func putGate(ctx context.Context, kv bus.KeyValue, hook string, gate redeliver.GateState, overrule bool) (redeliver.GateState, error) {
	const tries = 5
	for range tries {
		if err := ctx.Err(); err != nil {
			return redeliver.GateState{}, err
		}
		current, revision, err := redeliver.ReadGate(kv, hook)
		if err != nil {
			return redeliver.GateState{}, err
		}
		if current.Epoch > gate.Epoch && !overrule {
			return redeliver.GateState{}, errGateSuperseded
		}
		written := gate
		for _, until := range []time.Time{current.LastUntil, current.Until, gate.Until} {
			if until.After(written.LastUntil) {
				written.LastUntil = until
			}
		}
		if _, err := redeliver.WriteGate(kv, hook, written, revision); !bus.IsCASConflict(err) {
			return written, err
		}
	}
	return redeliver.GateState{}, fmt.Errorf("write the redelivery gate: %d writes lost to another writer", tries)
}

// redeliveryGate is this process's side of the gate: it takes the earlier sweep's lease on a
// connection of leases, fences that sweep, and keeps the listener's gate open while it holds it.
type redeliveryGate struct {
	leases duty.Leases
	carry  *holdCarry
	holder string
	logger *slog.Logger
	// start is closed when this process may take the lease: once it is admitted to serve, past
	// every fatal step of its start, so a start that fails leaves no fence. Nil starts at once.
	start <-chan struct{}
	// stopped is closed once run has returned, after the hand-back.
	stopped chan struct{}
	// afterCheck, nil in a deployment, runs after each renewal's fence statement and before its
	// gate write: the moment a test loses the lock in (TestALockLostBetweenTheCheckAndTheGateWrite).
	afterCheck func()
}

// newRedeliveryGate is the gate of carry's hook for this process, its lock taken on a connection
// of leases. It warns which key the listener's sweep must wait on: Dispatch writes the key
// DISPATCH_REDELIVERY_HOOK names, the listener's sweep waits on the one
// ENVOY_WEBHOOK_REDELIVERY_HOOK names, and a sweep whose key no Dispatch keeps open sends GitHub
// nothing, so each program logs its key at its start.
func newRedeliveryGate(leases duty.Leases, carry *holdCarry) *redeliveryGate {
	host, _ := os.Hostname()
	gate := &redeliveryGate{
		leases:  leases,
		carry:   carry,
		holder:  fmt.Sprintf("%s/%d/%s", host, os.Getpid(), buildCommit),
		logger:  slog.Default(),
		stopped: make(chan struct{}),
	}
	gate.logger.Warn("dispatch: webhook redelivery gate: the listener's sweep sends only while this process keeps this key open, so the listener's ENVOY_WEBHOOK_REDELIVERY_HOOK must equal DISPATCH_REDELIVERY_HOOK",
		"key", redeliver.GateKey(carry.hook), "hook", carry.hook)
	return gate
}

// run takes the lease once start has closed and holds it until ctx ends, then hands it back, and
// takes it again whenever it lost it or gave it up (gateGiveUpWait after a give-up, gateTakeRetry
// after a loss). It closes stopped when it returns.
func (g *redeliveryGate) run(ctx context.Context) {
	defer close(g.stopped)
	if g.start != nil {
		select {
		case <-g.start:
		case <-ctx.Done():
			return
		}
	}
	for {
		session := g.take(ctx)
		if session == nil {
			return
		}
		again := gateTakeRetry
		switch g.hold(ctx, session) {
		case holdHandedBack:
			return
		case holdGaveUp:
			again = gateGiveUpWait
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(again):
		}
	}
}

// holdEnd is how hold ended: it handed the lease back at ctx's end, a check found the lease lost,
// or it gave the lease up after gateGiveUpAfter renewals in a row wrote no gate.
type holdEnd int

const (
	holdHandedBack holdEnd = iota
	holdLost
	holdGaveUp
)

// take tries for the lock every gateTakeRetry until it gets it, and answers the connection it
// holds it on, or nil once ctx ends. It logs the first try that finds the lock held elsewhere.
func (g *redeliveryGate) take(ctx context.Context) *pooledSession {
	said := false
	for {
		conn, err := g.leases.Acquire(ctx)
		if err == nil {
			callCtx, cancel := duty.LeaseCall()
			var held bool
			err = conn.QueryRow(callCtx, takeEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&held)
			cancel()
			switch {
			case err != nil:
				conn.Release()
			case held:
				return &pooledSession{conn: conn}
			default:
				conn.Release()
				if !said {
					g.logger.Info("dispatch: webhook redelivery gate: the earlier sweep's lease is held by another session; trying again",
						"lease", earlierSweepLease, "every", gateTakeRetry)
					said = true
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			g.logger.Warn("dispatch: webhook redelivery gate: take the earlier sweep's lease", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(gateTakeRetry):
		}
	}
}

// hold keeps the lock session holds until ctx ends, when it hands it back; until a check finds it
// lost, when it closes the gate if it can; or until gateGiveUpAfter renewals in a row have written
// no gate, when it gives the lease up the same way, its fence left standing, so a process that can
// open the gate may take it. A renewal that finds no bucket, since no listener has swept yet, owes
// no gate and counts as none of those. Each pass fences the earlier sweep, carries its limits into
// the listener's hold once the bucket exists, and then opens the gate for gateOpenFor; the first
// carry must succeed before any gate opens, and no pass opens it once ctx has ended, so the
// hand-back waits on no gate written after SIGTERM. The statements run on a context ctx's end does
// not cancel, each pass bounded by gateRenewEvery: a shutdown that cut a fence statement short
// would read as a lost lease and skip the hand-back.
func (g *redeliveryGate) hold(ctx context.Context, session *pooledSession) holdEnd {
	work := context.WithoutCancel(ctx)
	epoch, err := fence(work, session.conn, gateFenceBoundary)
	if err != nil {
		g.lost(session, 0, err)
		return holdLost
	}
	g.logger.Info("dispatch: webhook redelivery gate: holding the earlier sweep's lease; its passes are fenced",
		"lease", earlierSweepLease, "epoch", epoch, "holder", g.holder, "hook", g.carry.hook)
	carried, opened, unwritten := false, false, 0
	for {
		passCtx, cancelPass := context.WithTimeout(work, gateRenewEvery)
		kv, err := g.carry.open(passCtx)
		switch {
		case bus.BucketMissing(err):
			// No listener has swept yet, so no gate is open and none is owed.
			unwritten = 0
		case err != nil:
			unwritten++
			g.logger.Warn("dispatch: webhook redelivery gate: open the listener's bucket", "error", err, "renewals_without_gate", unwritten)
		default:
			if !carried {
				if _, err := g.carry.carryWith(passCtx, kv); err != nil {
					g.logger.Warn("dispatch: webhook redelivery gate: carry the earlier sweep's limits before the gate opens", "error", err, "renewals_without_gate", unwritten+1)
				} else {
					carried = true
				}
			}
			if !carried {
				unwritten++
			} else if ctx.Err() == nil {
				_, err := writeGate(passCtx, kv, g.carry.hook, redeliver.GateState{Until: time.Now().Add(gateOpenFor), Holder: g.holder, Epoch: epoch})
				switch {
				case errors.Is(err, errGateSuperseded):
					cancelPass()
					g.lost(session, epoch, err)
					return holdLost
				case err != nil:
					unwritten++
					g.logger.Warn("dispatch: webhook redelivery gate: open the gate", "error", err, "renewals_without_gate", unwritten)
				default:
					unwritten = 0
					if !opened {
						opened = true
						g.logger.Info("dispatch: webhook redelivery gate open", "epoch", epoch, "holder", g.holder, "open_for", gateOpenFor, "renewed_every", gateRenewEvery)
					}
				}
			}
		}
		cancelPass()
		if unwritten >= gateGiveUpAfter && ctx.Err() == nil {
			g.release(session, epoch, fmt.Errorf("%d renewals in a row wrote no gate", unwritten),
				"dispatch: webhook redelivery gate: gave up the earlier sweep's lease, since this process cannot open the gate; the fence stays, and another process may take the lease")
			return holdGaveUp
		}
		select {
		case <-ctx.Done():
			g.handBack(session, epoch)
			return holdHandedBack
		case <-time.After(gateRenewEvery):
		}
		if _, err := fence(work, session.conn, gateFenceBoundary); err != nil {
			g.lost(session, epoch, err)
			return holdLost
		}
		if g.afterCheck != nil {
			g.afterCheck()
		}
	}
}

// lost ends a hold whose lock a check found lost, or whose gate a later take wrote (release).
func (g *redeliveryGate) lost(session *pooledSession, epoch int64, cause error) {
	g.release(session, epoch, cause, "dispatch: webhook redelivery gate: lost the earlier sweep's lease; the fence stays, and this process tries to take the lease again")
}

// release ends a hold, logging why at WARN: the fence stays, the gate is closed unless a later take
// wrote it, and the connection is closed, so its session holds no lock this process thinks it gave
// up.
func (g *redeliveryGate) release(session *pooledSession, epoch int64, cause error, why string) {
	g.logger.Warn(why, "error", cause, "epoch", epoch)
	if epoch != 0 {
		ctx, cancel := context.WithTimeout(context.Background(), gateStatementTimeout)
		if kv, err := g.carry.open(ctx); err == nil {
			_, _ = writeGate(ctx, kv, g.carry.hook, redeliver.GateState{Holder: g.holder, Epoch: epoch})
		}
		cancel()
	}
	session.destroy()
}

// handBack gives the earlier sweep back its lease at shutdown, in this order: close the gate,
// wait until every request the listener can have sent under it has ended and struck its hold
// (handBackEarlierSweep), carry the listener's hold into the GitHub rate limits, lower the fence
// to the end of that hold or to now, and give the lock back.
// A step that fails leaves the fence up and logs at ERROR the command that hands the sweep back
// by hand: the lock goes with the connection, and no earlier sweep runs until that command does.
func (g *redeliveryGate) handBack(session *pooledSession, epoch int64) {
	report, err := handBackEarlierSweep(context.Background(), session.conn, g.carry, g.holder, epoch, time.Sleep)
	if err != nil {
		g.logger.Error("dispatch: webhook redelivery gate: the earlier sweep's lease was not handed back; its passes stay fenced until `envoy-dispatch redelivery-handoff` runs with this process's settings",
			"error", err, "epoch", epoch)
		session.destroy()
		return
	}
	g.logger.Info("dispatch: webhook redelivery gate: handed the earlier sweep back its lease",
		"gate_closed", report.closed, "drained_until", report.drainedUntil.Format(time.RFC3339Nano),
		"hold_until", report.hold.Until.Format(time.RFC3339Nano), "fence", report.fence.Format(time.RFC3339Nano))
	session.free()
}

// handedBack is what a hand-back did: whether it closed a gate, the moment it waited until before
// it carried the hold (zero with no bucket), the hold it carried, and the boundary it lowered the
// fence to.
type handedBack struct {
	closed       bool
	drainedUntil time.Time
	hold         redeliver.Hold
	fence        time.Time
}

// handBackEarlierSweep is the hand-back of a session that holds the lease under epoch (handBack,
// and `envoy-dispatch redelivery-handoff`): it closes the gate where the bucket exists, waits
// through wait until the closed gate's LastStrikeBy and gateDrainMargin past it, carries the hold
// both ways, and lowers the fence to the later of now and the carried hold's end. It does not give
// the lock back.
//
// The wait runs from the latest until any write opened the gate to, not from the close: a listener
// whose read of the gate began before the close can answer the open gate after it, however long
// after, and start a request while that until is more than 25 s ahead, so only that until bounds
// when its request and the strike after it end. A gate a lost holder closed earlier keeps that
// until as its LastUntil, so a hand-back over it waits on it too.
//
// It waits no longer than gateDrainCap, what a gate this release wrote right now would ask for: a
// gate opened past gateOpenFor was written by neither this release nor the build before it, which
// wrote no gate at all, so waiting out its until would hold the exit for as long as that until
// names and protect no request this release's listener could have sent.
func handBackEarlierSweep(ctx context.Context, session leaseSession, carry *holdCarry, holder string, epoch int64, wait func(time.Duration)) (handedBack, error) {
	var report handedBack
	openCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
	kv, err := carry.open(openCtx)
	cancel()
	missing := bus.BucketMissing(err)
	if err != nil && !missing {
		return report, fmt.Errorf("open the listener's bucket: %w", err)
	}
	if !missing {
		closeCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
		closed, err := writeGate(closeCtx, kv, carry.hook, redeliver.GateState{Holder: holder, Epoch: epoch})
		cancel()
		if err != nil {
			return report, fmt.Errorf("close the gate: %w", err)
		}
		report.closed = true
		if last := closed.LastStrikeBy(); !last.IsZero() {
			report.drainedUntil = last.Add(gateDrainMargin)
			if cap := gateDrainCap(); report.drainedUntil.After(cap) {
				report.drainedUntil = cap
			}
			if d := time.Until(report.drainedUntil); d > 0 {
				wait(d)
			}
		}
		// A request the listener sent under the gate whose outcome no write recorded, its strike
		// refused by the bucket among them, is settled as a strike before the carry (SettleOwed):
		// no request is in flight past the drain, so whatever the hold still owes can only be lost.
		settleCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
		_, err = redeliver.SettleOwed(settleCtx, kv, carry.hook)
		cancel()
		if err != nil {
			return report, fmt.Errorf("settle the requests the listener's hold owes: %w", err)
		}
		// The carry reads the hold from the stream's leader (redeliver.CarryHold); a read that fails
		// returns here, before the fence comes down.
		carryCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
		report.hold, err = carry.carryWith(carryCtx, kv)
		cancel()
		if err != nil {
			return report, fmt.Errorf("carry the listener's hold: %w", err)
		}
	}
	report.fence = time.Now()
	if report.hold.Until.After(report.fence) {
		report.fence = report.hold.Until
	}
	if _, err := fence(ctx, session, report.fence); err != nil {
		return report, fmt.Errorf("lower the fence: %w", err)
	}
	return report, nil
}

// pooledSession is the lease pool's connection the lock is held on.
type pooledSession struct {
	conn *pgxpool.Conn
}

// free gives the lock back and the connection to the pool (duty.FreeSessionLock, which closes a
// connection whose unlock fails, so its session takes the lock with it).
func (s *pooledSession) free() {
	if err := duty.FreeSessionLock(s.conn, freeEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease); err != nil {
		slog.Warn("dispatch: webhook redelivery gate: give the earlier sweep's lease back", "error", err)
	}
}

// destroy closes the connection rather than give it back to the pool: the session ends, and
// Postgres drops whatever lock it still held. The fence stays.
func (s *pooledSession) destroy() {
	conn := s.conn.Hijack()
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	_ = conn.Close(ctx)
}

// redeliveryHandoffUsage is what `envoy-dispatch redelivery-handoff -h` prints before its flags.
const redeliveryHandoffUsage = `usage: envoy-dispatch redelivery-handoff [--read] [--wait <duration>]
Hands the webhook redelivery sweep back to a Dispatch before the release that moved it to the
Envoy listener, when no Dispatch of this release did so at its SIGTERM (a killed pod, a lost node):
it takes the earlier sweep's lease (webhook-redelivery), closes the listener's gate, waits until
every request the listener can have sent under it has ended and its strike has landed (the latest
until the gate was opened to, less 1 s; at most 28 s), carries the listener's hold into the GitHub rate limits,
lowers the fence on the earlier sweep's passes to the end of that hold (or to now), and gives the
lease back. It refuses while another session holds the lease past --wait: a running Dispatch of
this release hands the sweep back itself at its SIGTERM.
--read changes nothing: it prints the lease's holder, the fence, the gate, the listener's hold and
the GitHub rate limits the earlier sweep reads.
Reads DATABASE_URL, DISPATCH_REDELIVERY_HOOK and the NATS settings the server reads.
`

// redeliveryHandoff runs `envoy-dispatch redelivery-handoff`: the hand-back of the earlier sweep's
// lease (handBackEarlierSweep) from a process of this release that holds no other part of the
// server, the step a rollback takes after the last Dispatch of this release stopped without its
// own hand-back. Each line it prints starts `redelivery-handoff:`. It exits 0 once it handed the
// lease back or, with --read, printed the state; 1 on a failure, the lease held elsewhere past
// --wait among them; 2 on a usage error.
func redeliveryHandoff(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("redelivery-handoff", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, redeliveryHandoffUsage)
		flags.PrintDefaults()
	}
	read := flags.Bool("read", false, "print the lease's holder, the fence, the gate and both holds, and change nothing")
	wait := flags.Duration("wait", 30*time.Second, "how long to try for the lease while another session holds it")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "redelivery-handoff: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	hook, err := redeliveryHook(env)
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: %v\n", err)
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(stderr, "redelivery-handoff: DATABASE_URL is required: the lease, the fence and the GitHub rate limits live there")
		return 2
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: open the database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: load the envoy config: %v\n", err)
		return 1
	}
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithName("dispatch-redelivery-handoff"))
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: connect NATS: %v\n", err)
		return 1
	}
	defer natsClient.Close()
	for deadline := time.Now().Add(30 * time.Second); !natsClient.Connected(); {
		if time.Now().After(deadline) {
			fmt.Fprintln(stderr, "redelivery-handoff: NATS did not connect within 30 s")
			return 1
		}
		time.Sleep(100 * time.Millisecond)
	}
	carry := newHoldCarry(natsClient, ratelimit.New(database.Pool), hook)
	carry.logger = slog.New(slog.NewTextHandler(stderr, nil))
	if *read {
		return readRedeliveryHandoff(ctx, database, carry, stdout, stderr)
	}
	session, err := store.Connect(ctx, databaseURL, "envoy-dispatch redelivery-handoff")
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: connect for the lease: %v\n", err)
		return 1
	}
	defer func() {
		closeCtx, cancel := duty.LeaseCall()
		defer cancel()
		_ = session.Close(closeCtx)
	}()
	for deadline := time.Now().Add(*wait); ; {
		var held bool
		if err := session.QueryRow(ctx, takeEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&held); err != nil {
			fmt.Fprintf(stderr, "redelivery-handoff: take the lease: %v\n", err)
			return 1
		}
		if held {
			break
		}
		if time.Now().After(deadline) {
			var pid int
			var application, since string
			if err := session.QueryRow(ctx, leaseHolder, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&pid, &application, &since); err != nil {
				pid, application = 0, "unknown: "+err.Error()
			}
			fmt.Fprintf(stderr, "redelivery-handoff: the lease %s is held by session pid=%d application_name=%q since %s past --wait %s; a Dispatch of this release hands it back itself at its SIGTERM\n",
				earlierSweepLease, pid, application, since, *wait)
			return 1
		}
		time.Sleep(time.Second)
	}
	epoch, err := fence(ctx, session, gateFenceBoundary)
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: fence the earlier sweep under the lease: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "redelivery-handoff: holding the lease %s, epoch %d\n", earlierSweepLease, epoch)
	host, _ := os.Hostname()
	holder := fmt.Sprintf("%s/%d/%s redelivery-handoff", host, os.Getpid(), buildCommit)
	// This command holds the lock, so whoever wrote the gate in the bucket holds it no longer: it
	// closes that gate whatever epoch it names (putGate's overrule), which the hand-back's own close
	// then writes over at this command's epoch.
	openCtx, cancelOpen := context.WithTimeout(ctx, gateStatementTimeout)
	kv, err := carry.open(openCtx)
	if err == nil {
		_, err = putGate(openCtx, kv, carry.hook, redeliver.GateState{Holder: holder, Epoch: epoch}, true)
	}
	cancelOpen()
	if err != nil && !bus.BucketMissing(err) {
		fmt.Fprintf(stderr, "redelivery-handoff: close the gate under the lease: %v; the fence stays up, run the command again\n", err)
		return 1
	}
	report, err := handBackEarlierSweep(ctx, session, carry, holder, epoch, func(d time.Duration) {
		fmt.Fprintf(stdout, "redelivery-handoff: gate closed; waiting %s for a request the listener sent under it\n", d)
		time.Sleep(d)
	})
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: %v; the fence stays up, run the command again\n", err)
		return 1
	}
	var freed bool
	if err := session.QueryRow(ctx, freeEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&freed); err != nil || !freed {
		fmt.Fprintf(stderr, "redelivery-handoff: give the lease back: freed=%t error=%v; closing the session gives it back\n", freed, err)
	}
	fmt.Fprintf(stdout, "redelivery-handoff: handed back: gate_closed=%t hold_until=%s hold_strikes=%d fence=%s\n",
		report.closed, report.hold.Until.UTC().Format(time.RFC3339Nano), report.hold.Strikes, report.fence.UTC().Format(time.RFC3339Nano))
	return 0
}

// readRedeliveryHandoff is `redelivery-handoff --read`: one line for the lease's holder, one for
// each fence row, one for the gate, one for the listener's hold and one for each GitHub rate limit
// the earlier sweep reads before its requests. It writes nothing.
func readRedeliveryHandoff(ctx context.Context, database *store.Store, carry *holdCarry, stdout, stderr io.Writer) int {
	var pid int
	var application, since string
	switch err := database.Pool.QueryRow(ctx, leaseHolder, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&pid, &application, &since); {
	case errors.Is(err, pgx.ErrNoRows):
		fmt.Fprintf(stdout, "redelivery-handoff: lease %s held=false\n", earlierSweepLease)
	case err != nil:
		fmt.Fprintf(stderr, "redelivery-handoff: read the lease's holder: %v\n", err)
		return 1
	default:
		fmt.Fprintf(stdout, "redelivery-handoff: lease %s held=true pid=%d application_name=%q since=%s\n", earlierSweepLease, pid, application, since)
	}
	rows, err := database.Pool.Query(ctx, readFence, earlierSweepLease)
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: read the fence: %v\n", err)
		return 1
	}
	for rows.Next() {
		var lease string
		var period int64
		var boundary time.Time
		if err := rows.Scan(&lease, &period, &boundary); err != nil {
			rows.Close()
			fmt.Fprintf(stderr, "redelivery-handoff: read the fence: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "redelivery-handoff: fence %s period_ns=%d boundary=%s\n", lease, period, boundary.UTC().Format(time.RFC3339Nano))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: read the fence: %v\n", err)
		return 1
	}
	kv, err := carry.open(ctx)
	switch {
	case bus.BucketMissing(err):
		fmt.Fprintf(stdout, "redelivery-handoff: bucket %s missing: no gate and no listener hold\n", bus.WebhookRedeliveryBucket)
	case err != nil:
		fmt.Fprintf(stderr, "redelivery-handoff: open the listener's bucket: %v\n", err)
		return 1
	default:
		gate, _, err := redeliver.ReadGate(kv, carry.hook)
		if err != nil {
			fmt.Fprintf(stderr, "redelivery-handoff: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "redelivery-handoff: gate until=%s holder=%q epoch=%d\n", gate.Until.UTC().Format(time.RFC3339Nano), gate.Holder, gate.Epoch)
		// A carry of nothing writes nothing and answers the hold the bucket keeps.
		hold, _, err := redeliver.CarryHold(ctx, kv, carry.hook, redeliver.Hold{})
		if err != nil {
			fmt.Fprintf(stderr, "redelivery-handoff: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "redelivery-handoff: listener hold until=%s strikes=%d\n", hold.Until.UTC().Format(time.RFC3339Nano), hold.Strikes)
	}
	for _, scope := range []string{ratelimit.RedeliveryScope(carry.hook), githubapp.AppScope} {
		limit, found, err := carry.limits.Get(ctx, scope)
		if err != nil {
			fmt.Fprintf(stderr, "redelivery-handoff: read the GitHub rate limit %s: %v\n", scope, err)
			return 1
		}
		if !found {
			fmt.Fprintf(stdout, "redelivery-handoff: rate limit %s none\n", scope)
			continue
		}
		fmt.Fprintf(stdout, "redelivery-handoff: rate limit %s until=%s strikes=%d\n", scope, limit.Until.UTC().Format(time.RFC3339Nano), limit.Strikes)
	}
	return 0
}
