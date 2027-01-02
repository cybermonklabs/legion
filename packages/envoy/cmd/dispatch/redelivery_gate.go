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
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/redeliver"
)

const earlierSweepLease = "webhook-redelivery"

const earlierSweepLeaseNamespace int32 = 0x4C4F4F50

const earlierSweepPeriod = 108 * time.Second

var gateFenceBoundary = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

const (
	gateTakeRetry        = 5 * time.Second
	gateRenewEvery       = 2 * time.Second
	gateOpenFor          = 29 * time.Second
	gateStatementTimeout = 5 * time.Second
	gateClockSkew        = time.Second
	gateDrainMargin      = time.Second
	gateGiveUpAfter      = 5
	gateGiveUpWait       = 3 * gateTakeRetry
)

const gateHandBackBound = 40 * time.Second

func gateDrainEnd(closed redeliver.GateState, start time.Time) time.Time {
	last := closed.LastStrikeBy()
	if last.IsZero() {
		return time.Time{}
	}
	end := last.Add(gateClockSkew + gateDrainMargin)
	if cap := gateDrainCap(start); end.After(cap) {
		return cap
	}
	return end
}

func gateDrainCap(start time.Time) time.Time {
	return redeliver.GateState{Until: start.Add(gateOpenFor)}.LastStrikeBy().Add(gateClockSkew + gateDrainMargin)
}

const (
	takeEarlierSweepLease  = `select pg_try_advisory_lock($1, hashtext($2))`
	freeEarlierSweepLease  = `select pg_advisory_unlock($1, hashtext($2))`
	holdsEarlierSweepLease = `
		select exists (
			select 1 from pg_locks
			where locktype = 'advisory' and granted and objsubid = 2 and pid = pg_backend_pid()
			  and database = (select oid from pg_database where datname = current_database())
			  and classid = $1::oid and objid = hashtext($2)::oid)`
	fenceEarlierPeriod = `
		insert into duty_passes (lease, boundary, period_ns) values ($1, $2, $3)
		on conflict (lease) do update set boundary = excluded.boundary`
	fenceEveryPeriod = `update duty_passes set boundary = $2 where lease = $1 or starts_with(lease, $1 || '/')`
	leaseHolder      = `
		select l.pid, coalesce(a.application_name, ''), coalesce(a.backend_start::text, '')
		from pg_locks l left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.database = (select oid from pg_database where datname = current_database())
		  and l.classid = $1::oid and l.objid = hashtext($2)::oid
		limit 1`
	readFence = `
		select lease, period_ns, boundary from duty_passes
		where lease = $1 or starts_with(lease, $1 || '/') order by lease`
)

var errLeaseLost = errors.New("this session no longer holds the lease of the earlier Dispatch's webhook redelivery sweep")

var errGateSuperseded = errors.New("a later take of the earlier sweep's lease wrote the redelivery gate")

type leaseSession interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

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

func writeGate(ctx context.Context, kv bus.KeyValue, hook string, gate redeliver.GateState) (redeliver.GateState, error) {
	return putGate(ctx, kv, hook, gate, false)
}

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

type redeliveryGate struct {
	leases     duty.Leases
	carry      *holdCarry
	holder     string
	logger     *slog.Logger
	start      <-chan struct{}
	stopped    chan struct{}
	afterCheck func()
	// handBackErr is why the gate last left the earlier sweep's lease with its fence in place: a
	// failed hand-back (handBack), or a lease lost or given up (release); nil once a hand-back
	// succeeds. Read it only once stopped is closed.
	handBackErr error
}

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

type holdEnd int

const (
	holdHandedBack holdEnd = iota
	holdLost
	holdGaveUp
)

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

func (g *redeliveryGate) lost(session *pooledSession, epoch int64, cause error) {
	g.release(session, epoch, cause, "dispatch: webhook redelivery gate: lost the earlier sweep's lease; the fence stays, and this process tries to take the lease again")
}

func (g *redeliveryGate) release(session *pooledSession, epoch int64, cause error, why string) {
	g.logger.Warn(why, "error", cause, "epoch", epoch)
	// The fence stays, so the earlier sweep's passes stay fenced until a hand-back: a retake that
	// hands the lease back clears this, and a run that stops first fails naming the command.
	g.handBackErr = fmt.Errorf("the earlier sweep's lease was left with its fence in place, so its passes stay fenced; run `envoy-dispatch redelivery-handoff` with this process's settings: %w", cause)
	if epoch != 0 {
		ctx, cancel := context.WithTimeout(context.Background(), gateStatementTimeout)
		if kv, err := g.carry.open(ctx); err == nil {
			_, _ = writeGate(ctx, kv, g.carry.hook, redeliver.GateState{Holder: g.holder, Epoch: epoch})
		}
		cancel()
	}
	session.destroy()
}

func (g *redeliveryGate) handBack(session *pooledSession, epoch int64) {
	report, err := handBackEarlierSweep(context.Background(), session.conn, g.carry, g.holder, epoch, time.Sleep)
	if err != nil {
		g.logger.Error("dispatch: webhook redelivery gate: the earlier sweep's lease was not handed back; its passes stay fenced until `envoy-dispatch redelivery-handoff` runs with this process's settings",
			"error", err, "epoch", epoch)
		g.handBackErr = fmt.Errorf("the earlier sweep's lease was not handed back, so its passes stay fenced; run `envoy-dispatch redelivery-handoff` with this process's settings: %w", err)
		session.destroy()
		return
	}
	g.handBackErr = nil
	g.logger.Info("dispatch: webhook redelivery gate: handed the earlier sweep back its lease",
		"gate_closed", report.closed, "drained_until", report.drainedUntil.Format(time.RFC3339Nano),
		"hold_until", report.hold.Until.Format(time.RFC3339Nano), "fence", report.fence.Format(time.RFC3339Nano))
	session.free()
}

type handedBack struct {
	closed       bool
	drainedUntil time.Time
	hold         redeliver.Hold
	fence        time.Time
}

func handBackEarlierSweep(ctx context.Context, session leaseSession, carry *holdCarry, holder string, epoch int64, wait func(time.Duration)) (handedBack, error) {
	return handBackWithin(ctx, session, carry, holder, epoch, wait, gateHandBackBound)
}

func handBackWithin(ctx context.Context, session leaseSession, carry *holdCarry, holder string, epoch int64, wait func(time.Duration), bound time.Duration) (handedBack, error) {
	var report handedBack
	start := time.Now()
	end := start.Add(bound)
	ctx, cancelAll := context.WithDeadline(ctx, end)
	defer cancelAll()
	failed := func(step string, err error) error {
		if !time.Now().Before(end) {
			return fmt.Errorf("%s: the hand-back passed its bound of %s from %s: %w", step, bound, start.Format(time.RFC3339Nano), err)
		}
		return fmt.Errorf("%s: %w", step, err)
	}
	openCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
	kv, err := carry.open(openCtx)
	cancel()
	missing := bus.BucketMissing(err)
	if err != nil && !missing {
		return report, failed("open the listener's bucket", err)
	}
	if !missing {
		closeCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
		closed, err := writeGate(closeCtx, kv, carry.hook, redeliver.GateState{Holder: holder, Epoch: epoch})
		cancel()
		if err != nil {
			return report, failed("close the gate", err)
		}
		report.closed = true
		if report.drainedUntil = gateDrainEnd(closed, start); !report.drainedUntil.IsZero() {
			until := report.drainedUntil
			if until.After(end) {
				until = end
			}
			if d := time.Until(until); d > 0 {
				wait(d)
			}
			if !time.Now().Before(end) {
				return report, failed("drain until "+report.drainedUntil.Format(time.RFC3339Nano), context.DeadlineExceeded)
			}
		}
		settleCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
		_, err = redeliver.SettleOwed(settleCtx, kv, carry.hook)
		cancel()
		if err != nil {
			return report, failed("settle the requests the listener's hold owes", err)
		}
		carryCtx, cancel := context.WithTimeout(ctx, gateStatementTimeout)
		report.hold, err = carry.carryWith(carryCtx, kv)
		cancel()
		if err != nil {
			return report, failed("carry the listener's hold", err)
		}
	}
	report.fence = time.Now()
	if report.hold.Until.After(report.fence) {
		report.fence = report.hold.Until
	}
	if _, err := fence(ctx, session, report.fence); err != nil {
		return report, failed("lower the fence", err)
	}
	return report, nil
}

type pooledSession struct {
	conn *pgxpool.Conn
}

func (s *pooledSession) free() {
	if err := duty.FreeSessionLock(s.conn, freeEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease); err != nil {
		slog.Warn("dispatch: webhook redelivery gate: give the earlier sweep's lease back", "error", err)
	}
}

func (s *pooledSession) destroy() {
	conn := s.conn.Hijack()
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	_ = conn.Close(ctx)
}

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

// redeliveryHandoff is the redelivery-handoff command. natsLog is its NATS client's logger: nil, the
// process's default logger, for the deployed command, and a logger the test owns for a test that runs
// it in-process (#15035).
func redeliveryHandoff(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer, natsLog *slog.Logger) int {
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
	if err := refuseBlankFileSettings(env, settings()); err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: %v\n", err)
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(stderr, "redelivery-handoff: DATABASE_URL is required: the lease, the fence and the GitHub rate limits live there")
		return 2
	}
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintf(stderr, "redelivery-handoff: connect NATS: %v\n", err)
		return 1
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
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithName("dispatch-redelivery-handoff"), credential, bus.WithLogger(natsLog))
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
	carry.logger = slog.New(logging.NewCloudHandler(stderr))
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
