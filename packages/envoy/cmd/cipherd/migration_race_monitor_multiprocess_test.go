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

// The old-boot race is sampled every raceSamplePeriod from before the builder's start until the
// concurrent statement has ended, at its version record or by an end of its own the samples see
// (raceSample.end). A gap above raceSampleBound between two successful samples leaves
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
// objsubid 1). For the statement's end it reads whether the backend that last ran it ($4) is still
// connected and whether the probe index is valid. The monitor ends its select list with
// serverStalls.sampleColumns.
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
	exists(select from pg_stat_activity where pid = $4),
	coalesce((select indisvalid from pg_index where indexrelid = to_regclass('maintenance_probe_index')), false),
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
	// builderBackend is whether the backend that last ran the concurrent statement is still
	// connected, and indexValid whether the probe index is valid: they name the statement's end.
	builderBackend, indexValid bool
	recorded                   bool
}

// How the concurrent statement ended, as raceLocks.StatementEnd records it. Every end but
// statementRunning is one a sample saw, so samples with no gap cover the statement from the
// builder's start to that end; a statement still running at the monitor's last sample is one they
// do not cover.
const (
	// statementRunning: the monitor's last sample still showed the statement.
	statementRunning = "running"
	// statementRecorded: a sample after it saw the fixture's version record.
	statementRecorded = "version-record"
	// statementBuilt: it left a valid index, and no later sample saw the version record.
	statementBuilt = "built"
	// statementFailed: it left no valid index while its backend stayed connected: an error ended
	// it, a deadlock (40P01) or a lock timeout among them, which the runner's output names.
	statementFailed = "error"
	// statementBackendGone: it left no valid index, and its backend was gone.
	statementBackendGone = "builder-backend-gone"
)

// end names the concurrent statement's end from a sample that no longer shows it.
func (s raceSample) end() string {
	switch {
	case s.recorded:
		return statementRecorded
	case s.indexValid:
		return statementBuilt
	case s.builderBackend:
		return statementFailed
	}
	return statementBackendGone
}

// lockWait is one wait on 8330001 that consecutive samples saw, by the runner or the old boot,
// with the phase of its first sample and how long the samples saw it. The phase is pre-build,
// build (the concurrent statement), version-record (after a statement that left a valid index) or
// after-statement-end (after one that ended without it: an error, or its backend gone).
type lockWait struct {
	Who          string  `json:"who"`
	Phase        string  `json:"phase"`
	Milliseconds float64 `json:"ms"`
	OpenAtEnd    bool    `json:"open_at_end,omitempty"`
	since        time.Time
}

// raceLocks is what the monitor saw: counts, the largest gap and booleans, no raw rows.
// StatementEnd is how the concurrent statement ended (statementRunning and the others), and Ended
// why the monitor did: a sample saw the version record, the sample after the builder's exit, or a
// stop. GapsOverBound records each gap that leaves the observation UNKNOWN, and decides nothing.
type raceLocks struct {
	Samples                        int          `json:"samples"`
	QueryErrors                    int          `json:"query_errors"`
	MaxGapMS                       float64      `json:"max_sample_gap_ms"`
	StatementSamples               int          `json:"statement_samples"`
	StatementSeconds               float64      `json:"statement_seconds"`
	StatementEnd                   string       `json:"statement_end"`
	ScanPhaseSeen                  bool         `json:"scan_phase_seen"`
	RunnerClassMissing             int          `json:"runner_class_missing_samples"`
	BuilderBootKeyDuringStatement  int          `json:"builder_boot_key_samples_during_statement"`
	OldBootWaitDuringStatement     int          `json:"old_boot_wait_samples_during_statement"`
	BuilderBootKeyOutsideStatement int          `json:"builder_boot_key_samples_outside_statement"`
	OldBackendsSeen                bool         `json:"old_boot_backends_seen"`
	Waits                          []lockWait   `json:"boot_key_waits"`
	Ended                          string       `json:"ended"`
	GapsOverBound                  answeredGaps `json:"gaps_over_bound"`
	builderPID                     int32
	firstStatement, lastStatement  time.Time
	last                           time.Time
	oldWait, runnerWait            *lockWait
	// phase is the last answered sample's, as observe names it.
	phase string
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
		w.builderPID, w.StatementEnd = s.statementPID, statementRunning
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
		// The first sample without the statement names its end; a later one only adds the
		// version record a completed build writes next, and a retried statement runs again.
		if w.StatementEnd == statementRunning || w.StatementEnd == statementBuilt && s.recorded {
			w.StatementEnd = s.end()
		}
		phase = "after-statement-end"
		if w.StatementEnd == statementBuilt || w.StatementEnd == statementRecorded {
			phase = "version-record"
		}
	}
	if phase != "build" && s.runnerBootHeld > 0 {
		w.BuilderBootKeyOutsideStatement++
	}
	if s.oldBackends > 0 {
		w.OldBackendsSeen = true
	}
	w.track(&w.oldWait, "old-boot", s.oldBootWaiting > 0, phase, at)
	w.track(&w.runnerWait, "runner", s.runnerBootWaiting > 0, phase, at)
	w.phase = phase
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

// answer adds a sample answered at c.read, as observe does, and records the gap it closes when that
// gap leaves the observation UNKNOWN.
func (w *raceLocks) answer(s raceSample, c sampleClock) (scanStarted bool) {
	scanStarted = w.observe(s, c.read)
	c.phase = w.phase
	w.GapsOverBound.answer(c)
	return scanStarted
}

// fail counts a sample whose query failed, and keeps it for the gap it leaves.
func (w *raceLocks) fail(c sampleClock) {
	w.QueryErrors++
	w.GapsOverBound.fail(c)
}

// finish closes the waits the last sample still saw, names why the monitor ended, and records the
// gap it ended inside.
func (w *raceLocks) finish(ended string) raceLocks {
	for _, open := range []**lockWait{&w.oldWait, &w.runnerWait} {
		if *open != nil {
			(*open).Milliseconds, (*open).OpenAtEnd = milliseconds(w.last.Sub((*open).since)), true
			w.Waits = append(w.Waits, **open)
			*open = nil
		}
	}
	w.Ended = ended
	running := ""
	if w.StatementEnd == statementRunning {
		running = "the monitor ended (" + ended + ") while the concurrent statement still ran"
	}
	w.GapsOverBound.end(running)
	return *w
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// raceMonitor samples the race on a connection of its own from before the builder starts.
type raceMonitor struct {
	scan chan struct{}
	// scanPID is the backend whose progress row first showed the scan phase, and scanAt when that
	// sample was read, both read after scan closes.
	scanPID int32
	scanAt  time.Time
	exited  chan struct{}
	// exitedAt is when the builder's exit was seen, read after exited closes.
	exitedAt time.Time
	done     chan raceLocks
	// inject takes the self-test's stall for the next sample; no scenario sends one.
	inject chan sampleInjection
}

// startRaceMonitor returns once the first sample has been taken, so the caller starts the builder
// after sampling has begun. excluded holds the pids of the test's own connections.
func startRaceMonitor(t *testing.T, conn *pgx.Conn, app string, excluded []int32) *raceMonitor {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := &raceMonitor{scan: make(chan struct{}), exited: make(chan struct{}), done: make(chan raceLocks, 1), inject: make(chan sampleInjection)}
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
		m.exitedAt = time.Now()
		close(m.exited)
	}()
}

// watch samples until a sample sees the version record, one sample after the builder exits, or
// ctx ends. A failed query is counted, never skipped: any makes the observation UNKNOWN. Whichever
// ends it, the statement's end is the one its samples saw (raceLocks.StatementEnd).
func (m *raceMonitor) watch(ctx context.Context, conn *pgx.Conn, app string, excluded []int32, ready chan<- struct{}) raceLocks {
	w := raceLocks{GapsOverBound: answeredGaps{monitor: "locks", scenario: app}}
	stalls, server := newDriverStalls(cgroupDir), serverStallsOf(ctx, conn)
	query := raceSampleQuery + server.sampleColumns()
	ticker := time.NewTicker(raceSamplePeriod)
	defer ticker.Stop()
	exited := (<-chan struct{})(m.exited)
	afterExit := false
	for first := true; ; first = false {
		stall := injected(m.inject)
		time.Sleep(stall.delay)
		var s raceSample
		var files serverFiles
		c := sampleClock{txStatus: conn.PgConn().TxStatus(), sent: time.Now()}
		err := conn.QueryRow(ctx, stall.statement(query), app, excluded, int64(runnerIndexVersion), w.builderPID).Scan(&s.statementPID, &s.phase, &s.runnerClass, &s.runnerBootHeld, &s.runnerBootWaiting, &s.oldBootWaiting, &s.oldBackends, &s.builderBackend, &s.indexValid, &s.recorded,
			&files[0], &files[1], &files[2], &files[3], &c.bound, &c.statementStart, &c.statementEnd)
		c.read = time.Now()
		stalls.read(&c.driver)
		if first {
			close(ready)
		}
		switch {
		case err != nil && ctx.Err() != nil:
			return w.finish("stopped")
		case err != nil:
			c.failure = err.Error()
			w.fail(c)
		default:
			c.server = server.reading(files)
			if w.answer(s, c) {
				m.scanPID, m.scanAt = s.statementPID, c.read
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

// Samples split into phases and waits and give the largest gap, and the one gap over the bound has
// a record in the phase it fell in; the others leave none.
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
		{230, raceSample{runnerBootWaiting: 1, builderBackend: true, indexValid: true}, false},
	}
	for _, sample := range samples {
		if got := w.answer(sample.s, clockAt(at(sample.ms))); got != sample.scan {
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
	if gaps := got.GapsOverBound; len(gaps.Records) != 1 || gaps.Unkept != 0 || gaps.Open != nil || gaps.NearMisses != 1 ||
		gaps.Records[0].Milliseconds != got.MaxGapMS || !gaps.Records[0].Start.Equal(at(40)) || gaps.Records[0].PhaseAtStart != "build" || gaps.Records[0].PhaseAtEnd != "build" {
		t.Errorf("gap records %+v; want only the 150 ms gap, in the build phase, and no other interval over 50 ms", gaps)
	}
}

// The first sample without the concurrent statement names how it ended, and a later one only adds
// the version record a completed build writes next. The held-key control's deadlock leaves no
// valid index while the builder's backend stays connected; a build whose backend left with it
// leaves none either; a retried statement runs again until a sample no longer shows it. A sample
// after a statement that left a valid index is in the version-record phase, and one after a
// statement that ended without it is after-statement-end, never version-record. A monitor whose
// last sample still showed the statement records the gap it ended inside.
func TestRaceLocksNameHowTheConcurrentStatementEnded(t *testing.T) {
	t.Parallel()
	statement := raceSample{statementPID: 7, phase: scanPhase, runnerClass: 1}
	connected, built := raceSample{builderBackend: true}, raceSample{builderBackend: true, indexValid: true}
	recorded := raceSample{builderBackend: true, indexValid: true, recorded: true}
	for _, c := range []struct {
		name    string
		samples []raceSample
		// want is the statement's end, and phase the phase of the last sample, in which the
		// old boot starts a wait.
		want, phase string
	}{
		{"no statement", []raceSample{{}, connected}, "", "pre-build"},
		{"version record after the built index", []raceSample{{}, statement, built, recorded}, statementRecorded, "version-record"},
		{"version record in the first sample after it", []raceSample{statement, recorded}, statementRecorded, "version-record"},
		{"built and never recorded", []raceSample{statement, built, {indexValid: true}}, statementBuilt, "version-record"},
		{"an error with the backend connected", []raceSample{statement, connected, {}}, statementFailed, "after-statement-end"},
		{"backend gone", []raceSample{statement, {}}, statementBackendGone, "after-statement-end"},
		{"still running at the last sample", []raceSample{{}, statement, statement}, statementRunning, "build"},
		{"retried after an error", []raceSample{statement, connected, statement}, statementRunning, "build"},
		{"retried after an error and recorded", []raceSample{statement, connected, statement, recorded}, statementRecorded, "version-record"},
	} {
		var w raceLocks
		start := time.Now()
		for i, s := range c.samples {
			if i == len(c.samples)-1 {
				s.oldBootWaiting = 1
			}
			w.observe(s, start.Add(time.Duration(i)*raceSamplePeriod))
		}
		got := w.finish("builder-exit")
		if got.StatementEnd != c.want || (got.builderPID == statement.statementPID) != (got.StatementSamples > 0) {
			t.Errorf("%s: the statement's end is %q with builder pid %d, want %q", c.name, got.StatementEnd, got.builderPID, c.want)
		}
		if len(got.Waits) != 1 || got.Waits[0].Phase != c.phase {
			t.Errorf("%s: the last sample's wait is %+v, want one in phase %q", c.name, got.Waits, c.phase)
		}
		if open := got.GapsOverBound.Open; (open != nil) != (c.want == statementRunning) {
			t.Errorf("%s: the gap the monitor ended inside is %+v; want one only while the statement still ran", c.name, open)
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
