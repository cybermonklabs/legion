//go:build multiprocess

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unrelatedPredecessorApp is the application_name of the #9293 serving boot that starts during
// the long fixture build, a timestamped concurrent file outside the closed numbered set.
const unrelatedPredecessorApp = "maintenance-unrelated-predecessor"

// unrelatedSampleQuery reads, from one pg_locks snapshot, whether the runner's backend ($1) is in
// the fixture's concurrent statement and which advisory keys it then holds, and the #9293 boot's
// backend ($2) that last tried an advisory key: its state, its try's start, and any transaction,
// snapshot or advisory wait it keeps. The monitor ends its select list with
// serverStalls.sampleColumns.
const unrelatedSampleQuery = `with activity as materialized (
	select * from pg_stat_activity where datname=current_database()
), locks as materialized (
	select * from pg_locks where database=(select oid from pg_database where datname=current_database())
), statement as (
	select l.pid from locks l join activity a using(pid)
	where a.application_name=$1 and l.locktype='relation' and l.mode='ShareUpdateExclusiveLock'
	and l.granted and l.relation=to_regclass('maintenance_probe_source') limit 1
), old as (
	select a.* from activity a where application_name=$2
	order by coalesce(query like 'select pg_try_advisory_lock(%', false) desc, query_start desc nulls last limit 1
)
select exists(select from statement),
	(select count(*) from locks l join statement s using(pid) where locktype='advisory' and granted and classid=0 and objid=8330002 and objsubid=1),
	(select count(*) from locks l join statement s using(pid) where locktype='advisory' and granted and classid=0 and objid=8330001 and objsubid=1),
	(select count(*) from locks l join statement s using(pid) where locktype='advisory' and granted and objsubid=1
		and classid::bigint=((hashtextextended('cipher-migration-runner:',0)>>32)&4294967295)
		and objid::bigint=(hashtextextended('cipher-migration-runner:',0)&4294967295)),
	coalesce((select pid from old),0), coalesce((select state from old),''),
	coalesce((select query from old),''), coalesce((select query_start from old),'epoch'),
	coalesce((select xact_start is null and backend_xid is null and backend_xmin is null from old),true),
	exists(select from locks l join old o using(pid) where l.locktype='advisory' and not l.granted)`

type unrelatedSample struct {
	statement               bool
	mixed, boot, runner     int
	oldPID                  int32
	oldState, oldQuery      string
	oldStarted              time.Time
	oldIdle, advisoryWaiter bool
}

// unrelatedLocks is what the mixed-key monitor saw while the fixture statement ran: counts and
// the largest gap. A predecessor try counts once, by its own query_start, so a blocked waiter or a
// statement still open is never read as a retry. GapsOverBound records each gap that leaves the
// observation UNKNOWN, and decides nothing.
type unrelatedLocks struct {
	Samples             int          `json:"samples"`
	QueryErrors         int          `json:"query_errors"`
	MaxGapMS            float64      `json:"max_sample_gap_ms"`
	StatementSamples    int          `json:"statement_samples"`
	MixedHeld           int          `json:"builder_8330002_samples_during_unrelated_statement"`
	BootHeld            int          `json:"builder_8330001_samples_during_unrelated_statement"`
	RunnerMissing       int          `json:"runner_class_missing_samples"`
	AdvisoryWaiters     int          `json:"predecessor_advisory_waiter_samples"`
	SnapshotRetries     int          `json:"predecessor_tries_with_transaction_or_snapshot"`
	IdleRetryStatements int          `json:"predecessor_completed_idle_tries"`
	ContendedRetries    int          `json:"predecessor_idle_tries_while_builder_holds_8330002"`
	StatementAtEnd      bool         `json:"statement_running_at_monitor_end"`
	GapsOverBound       answeredGaps `json:"gaps_over_bound"`

	last, lastStatement time.Time
	tries               map[int32]time.Time
}

func (w *unrelatedLocks) observe(s unrelatedSample, at time.Time) {
	if !w.last.IsZero() {
		w.MaxGapMS = max(w.MaxGapMS, milliseconds(at.Sub(w.last)))
	}
	w.last = at
	w.Samples++
	w.StatementAtEnd = s.statement
	if !s.statement {
		return
	}
	w.lastStatement = at
	w.StatementSamples++
	w.MixedHeld += s.mixed
	w.BootHeld += s.boot
	if s.runner != 1 {
		w.RunnerMissing++
	}
	if s.advisoryWaiter {
		w.AdvisoryWaiters++
	}
	if s.oldState != "idle" || !strings.HasPrefix(s.oldQuery, "select pg_try_advisory_lock(") {
		return
	}
	if !s.oldIdle {
		w.SnapshotRetries++
		return
	}
	if w.tries == nil {
		w.tries = map[int32]time.Time{}
	}
	if last, seen := w.tries[s.oldPID]; !seen || s.oldStarted.After(last) {
		w.tries[s.oldPID] = s.oldStarted
		w.IdleRetryStatements++
		if s.mixed > 0 {
			w.ContendedRetries++
		}
	}
}

// answer adds a sample answered at c.read, as observe does, and records the gap it closes when that
// gap leaves the observation UNKNOWN.
func (w *unrelatedLocks) answer(s unrelatedSample, c sampleClock) {
	w.observe(s, c.read)
	c.phase = "no-unrelated-statement"
	if s.statement {
		c.phase = "unrelated-statement"
	}
	w.GapsOverBound.answer(c)
}

// fail counts a sample whose query failed, and keeps it for the gap it leaves.
func (w *unrelatedLocks) fail(c sampleClock) {
	w.QueryErrors++
	w.GapsOverBound.fail(c)
}

// end records the gap the monitor ended inside.
func (w *unrelatedLocks) end() {
	running := ""
	if w.StatementAtEnd {
		running = "the monitor ended while the unrelated statement still ran"
	}
	w.GapsOverBound.end(running)
}

type unrelatedMonitor struct {
	done chan unrelatedLocks
	// inject takes the self-test's stall for the next sample; no scenario sends one.
	inject chan sampleInjection
}

// startUnrelatedMonitor samples every raceSamplePeriod on conn, its own connection, from before
// the runner starts until one sample after exited closes. It returns once the first sample ran.
func startUnrelatedMonitor(t *testing.T, conn *pgx.Conn, app string, exited <-chan struct{}) *unrelatedMonitor {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := &unrelatedMonitor{done: make(chan unrelatedLocks, 1), inject: make(chan sampleInjection)}
	ready, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		w := unrelatedLocks{GapsOverBound: answeredGaps{monitor: "mixed_key_locks", scenario: app}}
		stalls, server := newDriverStalls(cgroupDir), serverStallsOf(ctx, conn)
		query := unrelatedSampleQuery + server.sampleColumns()
		ticker := time.NewTicker(raceSamplePeriod)
		defer ticker.Stop()
		afterExit := false
		for first := true; ; first = false {
			stall := injected(m.inject)
			time.Sleep(stall.delay)
			var s unrelatedSample
			var files serverFiles
			c := sampleClock{txStatus: conn.PgConn().TxStatus(), sent: time.Now()}
			err := conn.QueryRow(ctx, stall.statement(query), app, unrelatedPredecessorApp).Scan(&s.statement, &s.mixed, &s.boot, &s.runner, &s.oldPID, &s.oldState, &s.oldQuery, &s.oldStarted, &s.oldIdle, &s.advisoryWaiter,
				&files[0], &files[1], &files[2], &files[3], &c.bound, &c.statementStart, &c.statementEnd)
			c.read = time.Now()
			stalls.read(&c.driver)
			if first {
				close(ready)
			}
			if err != nil {
				c.failure = err.Error()
				w.fail(c)
			} else {
				c.server = server.reading(files)
				w.answer(s, c)
			}
			if afterExit || ctx.Err() != nil {
				w.end()
				m.done <- w
				return
			}
			select {
			case <-ctx.Done():
			case <-exited:
				afterExit, exited = true, nil
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-finished })
	testwait.Receive(t, "the mixed-key monitor's first sample", ready)
	return m
}

// unrelatedBoot is the #9293 predecessor's boot. startedAt, healthAt and authenticatedAt are when it
// started, answered health 200 and answered the authenticated route, zero for a step it never reached.
type unrelatedBoot struct {
	process              *brokerProcess
	login                *launcher
	servedWithinBound    bool
	healthSeconds        float64
	authenticatedSeconds float64
	startedAt, healthAt  time.Time
	authenticatedAt      time.Time
	progress             buildProgress
	during, after        oldBootRoutes
}

// bootPredecessorDuringUnrelatedBuild starts the #9293 serving broker during the fixture's scan
// phase and gives it one 300-second bound from its start through health 200 and an authenticated
// route. It reuses login, the pinned broker's launcher, when there is one, so a second token login
// cannot retire the credential that broker's later route uses.
func bootPredecessorDuringUnrelatedBuild(t *testing.T, prior mixedPredecessor, dsn string, f approvalFixture, db *pgx.Conn, builder int32, login *launcher) unrelatedBoot {
	t.Helper()
	started := time.Now()
	boot := unrelatedBoot{process: startClosedServing(t, prior.build.Broker, dsn, unrelatedPredecessorApp, f), login: login, startedAt: started}
	bound, cancel := context.WithDeadline(testwait.Context(t), started.Add(oldBootBound))
	defer cancel()
	if listenedWithin(bound, boot.process) && healthWithin(bound, boot.process.Addr) {
		boot.healthAt = time.Now()
		boot.healthSeconds = boot.healthAt.Sub(started).Seconds()
		boot.progress = readBuildProgress(t, db, builder)
		pods := podBroker{t: t, base: "http://" + boot.process.Addr, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
		boot.during, boot.login = authenticatedRoute(bound, pods, login, "mixed-predecessor-during-unrelated-build")
		boot.during.Health = http.StatusOK
		if boot.during.Authenticated {
			boot.authenticatedAt = time.Now()
			boot.authenticatedSeconds = boot.authenticatedAt.Sub(started).Seconds()
			boot.servedWithinBound = boot.authenticatedAt.Before(started.Add(oldBootBound))
		}
	}
	return boot
}

// causes are old-boot-progress-unrelated-build's failed and unjudged parts. A gapped or failed
// sample, or a held 8330002 without two completed idle predecessor tries beside it, leaves it
// UNKNOWN, so such a run catches no control.
func (w unrelatedLocks) causes(r raceResult, boot unrelatedBoot) (failed, unknown []string) {
	check := func(ok bool, cause string) {
		if !ok {
			failed = append(failed, cause)
		}
	}
	unknown = r.samplingGaps()
	if w.QueryErrors != 0 || w.MaxGapMS > milliseconds(raceSampleBound) || w.StatementSamples == 0 || w.StatementAtEnd {
		unknown = append(unknown, "the mixed-key monitor did not cover the unrelated statement with successful samples at most 100 ms apart")
	}
	if w.MixedHeld > 0 && w.ContendedRetries < 2 {
		unknown = append(unknown, "no two completed idle predecessor tries were seen while the builder held 8330002")
	}
	check(r.scanned, "the builder ended before its scan phase, so the predecessor never started")
	check(boot.servedWithinBound, "the #9293 predecessor did not answer health 200 and an authenticated route within 300 s of its start")
	if boot.healthSeconds > 0 {
		check(boot.progress.Active && !boot.progress.VersionApplied, "at predecessor health 200 the fixture build was not active or its version was applied")
	}
	if boot.servedWithinBound {
		check(boot.authenticatedAt.Before(w.lastStatement), "the predecessor authenticated only after the fixture statement ended")
	}
	check(w.MixedHeld == 0, "explicit migrate held 8330002 during the unrelated concurrent statement")
	check(w.BootHeld == 0, "explicit migrate held 8330001 during the unrelated concurrent statement")
	check(w.RunnerMissing == 0, "explicit migrate lacked MigrationRunner during the unrelated concurrent statement")
	check(w.AdvisoryWaiters == 0 && w.SnapshotRetries == 0, "the predecessor kept an advisory wait, transaction or snapshot between tries")
	check(r.locks.StatementSeconds > oldBootBound.Seconds(), "the unrelated concurrent statement was not active beyond 300 s")
	check(r.migrateExit == 0 && r.finalValid && r.finalRecords == 1, "the unrelated build did not end valid and recorded once with migrate exit 0")
	check(boot.after.Health == http.StatusOK && boot.after.Authenticated, "the predecessor does not answer health 200 and an authenticated route after the build")
	return failed, unknown
}

// One try statement counts once, however many samples see it idle. A try that keeps a snapshot or
// an advisory wait is no idle retry. A covered run whose builder held 8330002 through the unrelated
// statement fails the property, the same run without that hold passes, and a gap makes it UNKNOWN.
// Only a sampled gap over the bound has a record.
func TestTheUnrelatedBuildWitnessRequiresCoveredSnapshotFreeRetries(t *testing.T) {
	t.Parallel()
	start := time.Unix(1, 0)
	tryAt := func(mixed int, started time.Time) unrelatedSample {
		return unrelatedSample{statement: true, mixed: mixed, runner: 1, oldPID: 7, oldState: "idle", oldQuery: "select pg_try_advisory_lock($1)", oldIdle: true, oldStarted: started}
	}
	witness := func(mixed int) unrelatedLocks {
		var w unrelatedLocks
		w.answer(tryAt(mixed, start), clockAt(start))
		w.answer(tryAt(mixed, start), clockAt(start.Add(20*time.Millisecond)))
		w.answer(tryAt(mixed, start.Add(30*time.Millisecond)), clockAt(start.Add(40*time.Millisecond)))
		w.answer(unrelatedSample{}, clockAt(start.Add(60*time.Millisecond)))
		return w
	}
	held := witness(1)
	if held.IdleRetryStatements != 2 || held.ContendedRetries != 2 || held.StatementAtEnd || held.GapsOverBound.Records != nil || held.GapsOverBound.NearMisses != 0 {
		t.Fatalf("two try statements over three samples = %+v; want two contended tries, a seen end and no gap", held)
	}
	kept := held
	kept.observe(unrelatedSample{statement: true, mixed: 1, runner: 1, oldPID: 7, oldState: "idle", oldQuery: "select pg_try_advisory_lock($1)", oldStarted: start.Add(70 * time.Millisecond), advisoryWaiter: true}, start.Add(80*time.Millisecond))
	if kept.SnapshotRetries != 1 || kept.AdvisoryWaiters != 1 || kept.IdleRetryStatements != 2 {
		t.Fatalf("a try with a snapshot and a waiter = %+v; want it counted as neither idle nor clean", kept)
	}
	covered := raceResult{scanned: true, locks: raceLocks{StatementSamples: 1, StatementSeconds: 305}, finalValid: true, finalRecords: 1}
	boot := unrelatedBoot{servedWithinBound: true, authenticatedAt: start.Add(time.Millisecond), after: oldBootRoutes{Health: http.StatusOK, Authenticated: true}}
	if failed, unknown := held.causes(covered, boot); raceVerdict(failed, unknown) != auditFail {
		t.Fatalf("a covered hold of 8330002 = failed %v, unknown %v; want FAIL", failed, unknown)
	}
	if failed, unknown := witness(0).causes(covered, boot); raceVerdict(failed, unknown) != auditPass {
		t.Fatalf("a covered build without 8330002 = failed %v, unknown %v; want PASS", failed, unknown)
	}
	gapped := held
	gapped.MaxGapMS = 101
	if failed, unknown := gapped.causes(covered, boot); raceVerdict(failed, unknown) != auditUnknown {
		t.Fatalf("a gapped hold of 8330002 = failed %v, unknown %v; want UNKNOWN", failed, unknown)
	}
	sampled := witness(1)
	sampled.answer(unrelatedSample{}, clockAt(start.Add(161*time.Millisecond)))
	if failed, unknown := sampled.causes(covered, boot); raceVerdict(failed, unknown) != auditUnknown || sampled.MaxGapMS != 101 ||
		len(sampled.GapsOverBound.Records) != 1 || sampled.GapsOverBound.Records[0].Milliseconds != 101 || sampled.GapsOverBound.Records[0].PhaseAtStart != "no-unrelated-statement" {
		t.Fatalf("a sampled 101 ms gap = failed %v, unknown %v, max gap %v ms, records %+v; want UNKNOWN and that gap's record", failed, unknown, sampled.MaxGapMS, sampled.GapsOverBound.Records)
	}
}
