//go:build multiprocess

package main

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The old-boot race is sampled every raceSamplePeriod from the builder's start to its version
// record. A gap above raceSampleBound between two successful samples leaves
// old-boot-lock-observations UNKNOWN: a longer hold or wait would appear in a sample, and a
// shorter one is within the short compatible lock the design allows.
const (
	raceSamplePeriod = 20 * time.Millisecond
	raceSampleBound  = 100 * time.Millisecond
	// scanPhase is pg_stat_progress_create_index's phase while the build scans its table, where
	// the long fixture evaluates its 305-second expression.
	scanPhase = "building index: scanning table"
)

// raceSampleQuery reads, in one statement, the runner's backends (application_name $1) and every
// other client backend of the test database except the test's own ($2): the old boot's. Every
// lock it judges comes from one materialized pg_locks snapshot, so a hold and the statement it
// falls in are read at the same moment. The concurrent statement is the runner backend holding
// CREATE INDEX CONCURRENTLY's session ShareUpdateExclusiveLock on the probe's table, which the
// build takes at its start and keeps to its end. Advisory locks are read by key in this database:
// the runner class, and the old boot's version-table key 8330001 (classid 0, objid 8330001,
// objsubid 1).
const raceSampleQuery = `with runner as (
	select pid from pg_stat_activity where datname = current_database() and application_name = $1
), old as (
	select pid from pg_stat_activity
	where datname = current_database() and backend_type = 'client backend' and application_name <> $1 and pid <> all($2::int4[])
), locks as materialized (
	select l.pid, l.locktype, l.mode, l.granted, l.relation, l.classid::bigint as classid, l.objid::bigint as objid, l.objsubid
	from pg_locks l where l.database = (select oid from pg_database where datname = current_database())
), statement as materialized (
	select l.pid from locks l join runner r on r.pid = l.pid
	where l.locktype = 'relation' and l.mode = 'ShareUpdateExclusiveLock' and l.granted and l.relation = to_regclass('maintenance_probe_source')
	limit 1
), boot as (
	select pid, granted from locks where locktype = 'advisory' and classid = 0 and objid = 8330001 and objsubid = 1
)
select
	coalesce((select pid from statement), 0),
	coalesce((select p.phase from pg_stat_progress_create_index p join statement s on s.pid = p.pid), ''),
	(select count(*) from locks l join statement s on s.pid = l.pid where l.locktype = 'advisory' and l.granted
		and l.classid = ((hashtextextended('cipher-migration-runner:', 0) >> 32) & 4294967295)
		and l.objid = (hashtextextended('cipher-migration-runner:', 0) & 4294967295)),
	(select count(*) from boot b join runner r on r.pid = b.pid where b.granted),
	(select count(*) from boot b join runner r on r.pid = b.pid where not b.granted),
	(select count(*) from boot b join old o on o.pid = b.pid where not b.granted),
	(select count(*) from old),
	exists(select from broker_schema_migrations where version = $3)`

// raceSample is one reading of raceSampleQuery.
type raceSample struct {
	statementPID int32
	phase        string
	// runnerClass counts the runner-class locks the concurrent statement's backend holds.
	runnerClass int
	// runnerBootHeld and runnerBootWaiting count the runner's granted and waiting 8330001 locks.
	runnerBootHeld, runnerBootWaiting int
	oldBootWaiting                    int
	oldBackends                       int
	recorded                          bool
}

// lockWait is one wait on 8330001 that consecutive samples saw, by the runner or the old boot,
// with the phase of its first sample and how long the samples saw it.
type lockWait struct {
	Who          string  `json:"who"`
	Phase        string  `json:"phase"`
	Milliseconds float64 `json:"ms"`
	OpenAtEnd    bool    `json:"open_at_end,omitempty"`
	since        time.Time
}

// raceLocks is what the monitor saw: counts, the largest gap and booleans, no raw rows.
type raceLocks struct {
	Samples                        int        `json:"samples"`
	QueryErrors                    int        `json:"query_errors"`
	MaxGapMS                       float64    `json:"max_sample_gap_ms"`
	StatementSamples               int        `json:"statement_samples"`
	StatementSeconds               float64    `json:"statement_seconds"`
	ScanPhaseSeen                  bool       `json:"scan_phase_seen"`
	RunnerClassMissing             int        `json:"runner_class_missing_samples"`
	BuilderBootKeyDuringStatement  int        `json:"builder_boot_key_samples_during_statement"`
	OldBootWaitDuringStatement     int        `json:"old_boot_wait_samples_during_statement"`
	BuilderBootKeyOutsideStatement int        `json:"builder_boot_key_samples_outside_statement"`
	OldBackendsSeen                bool       `json:"old_boot_backends_seen"`
	Waits                          []lockWait `json:"boot_key_waits"`
	Ended                          string     `json:"ended"`
	firstStatement, lastStatement  time.Time
	last                           time.Time
	oldWait, runnerWait            *lockWait
}

// observe adds one successful sample taken at at, and reports whether it is the first that shows
// the concurrent statement in its scan phase.
func (w *raceLocks) observe(s raceSample, at time.Time) (scanStarted bool) {
	if !w.last.IsZero() {
		w.MaxGapMS = max(w.MaxGapMS, milliseconds(at.Sub(w.last)))
	}
	w.last = at
	w.Samples++
	phase := "pre-build"
	switch {
	case s.statementPID != 0:
		phase = "build"
		if w.firstStatement.IsZero() {
			w.firstStatement = at
		}
		w.lastStatement = at
		w.StatementSamples++
		w.StatementSeconds = w.lastStatement.Sub(w.firstStatement).Seconds()
		if s.runnerClass != 1 {
			w.RunnerClassMissing++
		}
		if s.runnerBootHeld > 0 {
			w.BuilderBootKeyDuringStatement++
		}
		if s.oldBootWaiting > 0 {
			w.OldBootWaitDuringStatement++
		}
		if s.phase == scanPhase && !w.ScanPhaseSeen {
			w.ScanPhaseSeen, scanStarted = true, true
		}
	case !w.firstStatement.IsZero():
		phase = "version-record"
	}
	if phase != "build" && s.runnerBootHeld > 0 {
		w.BuilderBootKeyOutsideStatement++
	}
	if s.oldBackends > 0 {
		w.OldBackendsSeen = true
	}
	w.track(&w.oldWait, "old-boot", s.oldBootWaiting > 0, phase, at)
	w.track(&w.runnerWait, "runner", s.runnerBootWaiting > 0, phase, at)
	return scanStarted
}

func (w *raceLocks) track(open **lockWait, who string, waiting bool, phase string, at time.Time) {
	switch {
	case waiting && *open == nil:
		*open = &lockWait{Who: who, Phase: phase, since: at}
	case !waiting && *open != nil:
		(*open).Milliseconds = milliseconds(at.Sub((*open).since))
		w.Waits = append(w.Waits, **open)
		*open = nil
	}
}

// finish closes the waits the last sample still saw and names why the monitor ended.
func (w *raceLocks) finish(ended string) raceLocks {
	for _, open := range []**lockWait{&w.oldWait, &w.runnerWait} {
		if *open != nil {
			(*open).Milliseconds, (*open).OpenAtEnd = milliseconds(w.last.Sub((*open).since)), true
			w.Waits = append(w.Waits, **open)
			*open = nil
		}
	}
	w.Ended = ended
	return *w
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// raceMonitor samples the race on a connection of its own from before the builder starts.
type raceMonitor struct {
	scan chan struct{}
	// scanPID is the backend whose progress row first showed the scan phase, read after scan closes.
	scanPID int32
	exited  chan struct{}
	done    chan raceLocks
}

// startRaceMonitor returns once the first sample has been taken, so the caller starts the builder
// after sampling has begun. excluded holds the pids of the test's own connections.
func startRaceMonitor(t *testing.T, conn *pgx.Conn, app string, excluded []int32) *raceMonitor {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := &raceMonitor{scan: make(chan struct{}), exited: make(chan struct{}), done: make(chan raceLocks, 1)}
	ready, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		m.done <- m.watch(ctx, conn, app, excluded, ready)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	testwait.Receive(t, "the lock monitor's first sample", ready)
	return m
}

// follow ends the monitor, after one more sample, once the builder process has exited.
func (m *raceMonitor) follow(exited <-chan struct{}) {
	go func() {
		<-exited
		close(m.exited)
	}()
}

// watch samples until a sample sees the version record, one sample after the builder exits, or
// ctx ends. A failed query is counted, never skipped: any makes the observation UNKNOWN.
func (m *raceMonitor) watch(ctx context.Context, conn *pgx.Conn, app string, excluded []int32, ready chan<- struct{}) raceLocks {
	var w raceLocks
	ticker := time.NewTicker(raceSamplePeriod)
	defer ticker.Stop()
	exited := (<-chan struct{})(m.exited)
	afterExit := false
	for first := true; ; first = false {
		var s raceSample
		err := conn.QueryRow(ctx, raceSampleQuery, app, excluded, int64(runnerIndexVersion)).Scan(&s.statementPID, &s.phase, &s.runnerClass, &s.runnerBootHeld, &s.runnerBootWaiting, &s.oldBootWaiting, &s.oldBackends, &s.recorded)
		at := time.Now()
		if first {
			close(ready)
		}
		switch {
		case err != nil && ctx.Err() != nil:
			return w.finish("stopped")
		case err != nil:
			w.QueryErrors++
		default:
			if w.observe(s, at) {
				m.scanPID = s.statementPID
				close(m.scan)
			}
			if s.recorded {
				return w.finish("version-record")
			}
		}
		if afterExit {
			return w.finish("builder-exit")
		}
		select {
		case <-ctx.Done():
			return w.finish("stopped")
		case <-exited:
			afterExit, exited = true, nil
		case <-ticker.C:
		}
	}
}

// reportedErrors is what a process's output reports: each SQLSTATE it names, with its count,
// and its lock timeouts (55P03, or pgmigrate's "gave up waiting for a lock"), split into the
// runner's logged retries of a version-table step and every other one.
type reportedErrors struct {
	SQLStates                   map[string]int `json:"sqlstates"`
	Deadlocks                   int            `json:"deadlocks_40P01"`
	RetriedVersionTableTimeouts int            `json:"retried_version_table_lock_timeouts"`
	OtherLockTimeouts           int            `json:"other_lock_timeouts"`
}

var sqlstateCode = regexp.MustCompile(`SQLSTATE ([0-9A-Z]{5})`)

// retriedLockTimeout ends the WARN pgmigrate's retry loop writes before it tries a step again.
const retriedLockTimeout = " gave up waiting for a lock; the runner tries it again"

func reportedSQLStates(output string) reportedErrors {
	got := reportedErrors{SQLStates: map[string]int{}}
	for line := range strings.Lines(output) {
		timedOut := strings.Contains(line, "gave up waiting for a lock")
		for _, match := range sqlstateCode.FindAllStringSubmatch(line, -1) {
			got.SQLStates[match[1]]++
			switch match[1] {
			case "40P01":
				got.Deadlocks++
			case "55P03":
				timedOut = true
			}
		}
		switch {
		case !timedOut:
		case versionTableRetry(line):
			got.RetriedVersionTableTimeouts++
		default:
			got.OtherLockTimeouts++
		}
	}
	return got
}

// versionTableRetry reports whether line is the runner's logged retry of a pre-build or
// version-record transaction: its version-table step, or an attempt whose lock wait was on
// broker_schema_migrations rather than in the index build or its drop.
func versionTableRetry(line string) bool {
	record, ok := logRecord(line)
	if !ok {
		return false
	}
	message, _ := record["message"].(string)
	reason, _ := record["reason"].(string)
	switch message {
	case "pgmigrate: a runner's step on its version table" + retriedLockTimeout:
		return true
	case "pgmigrate: a migration" + retriedLockTimeout:
		return strings.Contains(reason, "broker_schema_migrations") && !strings.Contains(reason, "INVALID index")
	}
	return false
}

func TestRaceLocksSeparatePhasesGapsAndWaits(t *testing.T) {
	t.Parallel()
	start := time.Now()
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	var w raceLocks
	samples := []struct {
		ms   int
		s    raceSample
		scan bool
	}{
		{0, raceSample{runnerBootHeld: 1}, false},
		{20, raceSample{statementPID: 7, phase: "initializing", runnerClass: 1}, false},
		{40, raceSample{statementPID: 7, phase: scanPhase, runnerClass: 1}, true},
		{190, raceSample{statementPID: 7, phase: scanPhase, runnerClass: 1, oldBootWaiting: 1, oldBackends: 2}, false},
		{210, raceSample{statementPID: 7, phase: scanPhase, runnerClass: 0, runnerBootHeld: 1, oldBackends: 2}, false},
		{230, raceSample{runnerBootWaiting: 1}, false},
	}
	for _, sample := range samples {
		if got := w.observe(sample.s, at(sample.ms)); got != sample.scan {
			t.Fatalf("sample at %d ms reports scan start %t, want %t", sample.ms, got, sample.scan)
		}
	}
	got := w.finish("version-record")
	want := []lockWait{{Who: "old-boot", Phase: "build", Milliseconds: 20}, {Who: "runner", Phase: "version-record", OpenAtEnd: true}}
	if got.Samples != 6 || got.MaxGapMS != 150 || got.StatementSamples != 4 || got.StatementSeconds != 0.19 || !got.ScanPhaseSeen ||
		got.RunnerClassMissing != 1 || got.BuilderBootKeyDuringStatement != 1 || got.OldBootWaitDuringStatement != 1 ||
		got.BuilderBootKeyOutsideStatement != 1 || !got.OldBackendsSeen || got.Ended != "version-record" || len(got.Waits) != len(want) {
		t.Fatalf("observed %+v", got)
	}
	for i := range want {
		if got.Waits[i].Who != want[i].Who || got.Waits[i].Phase != want[i].Phase || got.Waits[i].Milliseconds != want[i].Milliseconds || got.Waits[i].OpenAtEnd != want[i].OpenAtEnd {
			t.Errorf("wait %d = %+v, want %+v", i, got.Waits[i], want[i])
		}
	}
}

func TestReportedSQLStatesSeparateRetriedVersionTableTimeouts(t *testing.T) {
	t.Parallel()
	output := `{"message":"pgmigrate: a runner's step on its version table gave up waiting for a lock; the runner tries it again","table":"broker_schema_migrations","reason":"ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)"}
{"message":"pgmigrate: a migration gave up waiting for a lock; the runner tries it again","migration":"x","reason":"migration x gave up waiting for RowExclusiveLock on broker_schema_migrations when its lock_timeout ran out (5s unless the migration sets its own) and applied nothing; end the holder or let it finish, then start the service again: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)"}
{"message":"pgmigrate: a migration gave up waiting for a lock; the runner tries it again","migration":"x","reason":"migration x gave up waiting for ShareLock on maintenance_probe_source when its lock_timeout ran out (the index build's 5m0s); a concurrent build may have left an INVALID index of its own name; the next attempt drops that leftover and builds the index again: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)"}
migrate: ERROR: deadlock detected (SQLSTATE 40P01)
{"message":"broker: request","error":"ERROR: duplicate key value violates unique constraint (SQLSTATE 23505)"}
`
	got := reportedSQLStates(output)
	if got.SQLStates["55P03"] != 3 || got.SQLStates["40P01"] != 1 || got.SQLStates["23505"] != 1 || len(got.SQLStates) != 3 ||
		got.Deadlocks != 1 || got.RetriedVersionTableTimeouts != 2 || got.OtherLockTimeouts != 1 {
		t.Fatalf("reported %+v", got)
	}
}
