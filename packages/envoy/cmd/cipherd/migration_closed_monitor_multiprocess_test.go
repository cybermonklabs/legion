//go:build multiprocess

package main

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

type closedBackend struct {
	PID       int32  `json:"pid"`
	App       string `json:"application"`
	State     string `json:"state"`
	Idle      bool   `json:"no_transaction_or_snapshot"`
	Build     bool   `json:"closed_set_build_or_cleanup"`
	Mixed     bool   `json:"granted_8330002"`
	MixedWait bool   `json:"waiting_8330002"`
	Boot      bool   `json:"granted_8330001"`
	Runner    bool   `json:"granted_runner_class"`
	Blocked   bool   `json:"blocked_by_other_builder"`
	Progress  string `json:"index_progress_phase,omitempty"`
	query     string
}

// closedSnapshot is one sample, kept whole in the evidence. clock, its times and counters for
// closedGapRecords, stays out of it.
type closedSnapshot struct {
	At       time.Time       `json:"at"`
	Sessions []closedBackend `json:"sessions"`
	Error    bool            `json:"query_failed,omitempty"`
	clock    sampleClock
}

// closedSnapshotQuery reads every backend of the named applications and its advisory locks from one
// pg_locks snapshot. A lock wait is read through pg_blocking_pids, not wait_event. The monitor puts
// serverStalls.sampleColumns at %s, the end of its select list.
const closedSnapshotQuery = `with activity as materialized (
	select * from pg_stat_activity where datname=current_database() and application_name=any($1::text[])
), locks as materialized (
	select * from pg_locks where database=(select oid from pg_database where datname=current_database())
)
select a.pid,a.application_name,coalesce(a.state,''),coalesce(a.query,''),
	a.xact_start is null and a.backend_xid is null and a.backend_xmin is null,
	exists(select from locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.classid=0 and l.objid=8330002 and l.objsubid=1),
	exists(select from locks l where l.pid=a.pid and l.locktype='advisory' and not l.granted and l.classid=0 and l.objid=8330002 and l.objsubid=1),
	exists(select from locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.classid=0 and l.objid=8330001 and l.objsubid=1),
	exists(select from locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.objsubid=1
		and l.classid::bigint=((hashtextextended('cipher-migration-runner:',0)>>32)&4294967295)
		and l.objid::bigint=(hashtextextended('cipher-migration-runner:',0)&4294967295)),
	exists(select from unnest(pg_blocking_pids(a.pid)) b(pid) join activity o on o.pid=b.pid and o.application_name<>a.application_name),
	coalesce((select phase from pg_stat_progress_create_index p where p.pid=a.pid),'')%s
from activity a`

type closedMonitor struct {
	stop chan chan []closedSnapshot
	done chan struct{}

	mu   sync.Mutex
	last closedSnapshot
}

// startClosedMonitor samples every raceSamplePeriod on its own connection until finish, and returns
// once its first sample ran.
func startClosedMonitor(t *testing.T, dsn string, apps ...string) *closedMonitor {
	t.Helper()
	conn := connectToBroker(t, dsn)
	ctx, cancel := context.WithCancel(context.Background())
	m := &closedMonitor{stop: make(chan chan []closedSnapshot), done: make(chan struct{})}
	ready := make(chan struct{})
	go func() {
		defer close(m.done)
		var samples []closedSnapshot
		stalls, server := newDriverStalls(cgroupDir), serverStallsOf(ctx, conn)
		query := fmt.Sprintf(closedSnapshotQuery, server.sampleColumns())
		ticker := time.NewTicker(raceSamplePeriod)
		defer ticker.Stop()
		var reply chan []closedSnapshot
		for first := true; ; first = false {
			// This monitor's gaps run from one At to the next, so its counters are read just
			// before At, where a gap's record compares them.
			var c sampleClock
			var files serverFiles
			stalls.read(&c.driver)
			c.txStatus = conn.PgConn().TxStatus()
			s := closedSnapshot{At: time.Now()}
			c.sent = s.At
			rows, err := conn.Query(ctx, query, apps)
			if err == nil {
				for rows.Next() {
					var b closedBackend
					if err = rows.Scan(&b.PID, &b.App, &b.State, &b.query, &b.Idle, &b.Mixed, &b.MixedWait, &b.Boot, &b.Runner, &b.Blocked, &b.Progress,
						&files[0], &files[1], &files[2], &files[3], &c.bound, &c.statementStart, &c.statementEnd); err != nil {
						break
					}
					q := strings.ToLower(b.query)
					b.Build = b.State == "active" && (strings.Contains(q, "create index concurrently") || strings.Contains(q, "drop index concurrently")) &&
						(strings.Contains(q, "oauth_access_tokens_signin") || strings.Contains(q, "launcher_credentials_thumbprint"))
					s.Sessions = append(s.Sessions, b)
				}
				if err == nil {
					err = rows.Err()
				}
				rows.Close()
			}
			c.read = time.Now()
			s.Error = err != nil
			switch {
			case err != nil:
				c.failure = err.Error()
			case len(s.Sessions) == 0:
				c.server = noRowReading()
			default:
				c.server = server.reading(files)
			}
			s.clock = c
			samples = append(samples, s)
			m.mu.Lock()
			m.last = s
			m.mu.Unlock()
			if first {
				close(ready)
			}
			if reply != nil {
				reply <- samples
				return
			}
			select {
			case <-ctx.Done():
				return
			case reply = <-m.stop:
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-m.done })
	testwait.Receive(t, "the closed-set monitor's first sample", ready)
	return m
}

// waiting reports whether the latest sample shows a backend of app waiting on 8330002.
func (m *closedMonitor) waiting(app string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.last.Sessions {
		if b.App == app && b.MixedWait {
			return true
		}
	}
	return false
}

// sampledBuild reports whether the latest sample shows app's backend in index's closed-set build
// with its progress row.
func (m *closedMonitor) sampledBuild(app, index string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.last.Sessions {
		if b.App == app && b.Build && b.Progress != "" && strings.Contains(strings.ToLower(b.query), index) {
			return true
		}
	}
	return false
}

// finish takes one more sample and answers every sample taken.
func (m *closedMonitor) finish(t *testing.T) []closedSnapshot {
	t.Helper()
	reply := make(chan []closedSnapshot, 1)
	select {
	case m.stop <- reply:
	case <-m.done:
		return nil
	}
	return testwait.Receive(t, "the closed-set monitor's final sample", reply)
}

// closedCapture is a statement-level relay to dsn's server and dsn through it. Row heads keep each
// try's boolean and each version-table row's first column; a version-table insert keeps its bound
// values, whose first, the version, names its file. No other statement keeps a bound value.
func closedCapture(t *testing.T, dsn string) (*pgrelay.Relay, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	r := pgrelay.Start(t, u.Host)
	through, err := r.URL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	r.KeepRowHeads(16)
	r.KeepParameters(versionTableInsert)
	return r, through
}

// closedSampleGaps names why samples cannot judge from..through: no sample at or before from, none
// at or after through, a failed sample query, or two samples more than raceSampleBound apart.
func closedSampleGaps(samples []closedSnapshot, from, through time.Time) []string {
	if len(samples) == 0 || from.IsZero() || through.IsZero() || samples[0].At.After(from) || samples[len(samples)-1].At.Before(through) {
		return []string{"samples do not cover the required interval"}
	}
	var unknown []string
	for i := 1; i < len(samples); i++ {
		previous, s := samples[i-1], samples[i]
		if s.At.Before(from) || previous.At.After(through) {
			continue
		}
		if previous.Error || s.Error {
			unknown = append(unknown, "a sample query failed")
			break
		}
		if s.At.Sub(previous.At) > raceSampleBound {
			unknown = append(unknown, "two samples were more than 100 ms apart")
			break
		}
	}
	return unknown
}

// closedGapRecords records the gaps closedSampleGaps judges in from..through: each pair of
// consecutive samples that reaches into it and is more than raceSampleBound apart or holds a failed
// sample, where a gap runs from one sample's At, taken before its query, to the next's. When the
// samples do not cover from..through, closedSampleGaps judges no pair, and the record is the open
// gap at the uncovered end.
func closedGapRecords(samples []closedSnapshot, from, through time.Time) sampleGaps {
	var g sampleGaps
	switch {
	case len(samples) == 0 || from.IsZero() || through.IsZero():
		g.Open = &sampleGap{Monitor: "closed", Start: from, End: through, Open: "no samples, or no window to judge"}
		return g
	case samples[0].At.After(from):
		g.Open = &sampleGap{Monitor: "closed", Start: from, End: samples[0].At, Open: "no sample at or before the window's start", PhaseAtEnd: closedPhase(samples[0])}
		return g
	case samples[len(samples)-1].At.Before(through):
		last := samples[len(samples)-1]
		g.Open = &sampleGap{Monitor: "closed", Start: last.At, Open: "the monitor's last sample is before the window's end, " + through.Format(time.RFC3339Nano), PhaseAtStart: closedPhase(last)}
		return g
	}
	for i := 1; i < len(samples); i++ {
		previous, s := samples[i-1], samples[i]
		if s.At.Before(from) || previous.At.After(through) {
			continue
		}
		gap := s.At.Sub(previous.At)
		if gap > nearMissGap {
			g.NearMisses++
		}
		if gap > raceSampleBound || previous.Error || s.Error {
			g.keep(closedGap(previous, s))
		}
	}
	return g
}

// closedGap is the record of the gap between two consecutive closed-set samples.
func closedGap(previous, s closedSnapshot) sampleGap {
	gap := s.At.Sub(previous.At)
	q := previous.clock
	r := sampleGap{Monitor: "closed", Start: previous.At, End: s.At, Milliseconds: milliseconds(gap),
		PhaseAtStart: closedPhase(previous), PhaseAtEnd: closedPhase(s), Split: splitOf(gap, s.At.Sub(q.read), q)}
	for _, sample := range []closedSnapshot{previous, s} {
		if sample.Error {
			r.FailedSamples = append(r.FailedSamples, failedSample{Sent: sample.At, Milliseconds: milliseconds(sample.clock.read.Sub(sample.At)), Error: sample.clock.failure})
		}
	}
	driver := driverDeltas{counterDeltas: q.driver.cgroup.deltas(s.clock.driver.cgroup)}
	driver.addRuntime(s.clock.driver.runtime)
	postgres := q.server.deltas(s.clock.server)
	r.Driver, r.Postgres = &driver, &postgres
	return r
}

// closedPhase is whether a closed-set build or cleanup statement ran in a sample.
func closedPhase(s closedSnapshot) string {
	for _, b := range s.Sessions {
		if b.Build {
			return "closed-set-build-or-cleanup"
		}
	}
	return "no-closed-set-build-or-cleanup"
}

// closedBootObservation is the held head boot: its first closed-set build or cleanup statement, its
// last closed-set version record, its health 200, the samples, and the next boot's 8330002 attempts
// and version-table statements.
type closedBootObservation struct {
	FirstStatement, LastRecord, Health time.Time
	Samples                            []closedSnapshot
	RecordedBootAttempts               int
	RecordedBootVersionStatements      int
	RecordedBootServed                 bool
}

func (o closedBootObservation) postHealth() time.Time {
	for _, s := range o.Samples {
		if !o.Health.IsZero() && s.At.After(o.Health) {
			return s.At
		}
	}
	return time.Time{}
}

// lockCauses judges closed-set-boot-lock: every sample from the first build statement through the
// first post-health sample, with at least one during a build whose progress row is in that sample.
func (o closedBootObservation) lockCauses() (failed, unknown []string) {
	post := o.postHealth()
	unknown = closedSampleGaps(o.Samples, o.FirstStatement, post)
	progressed := 0
	for _, s := range o.Samples {
		if !post.IsZero() && s.At.After(post) {
			break
		}
		for _, b := range s.Sessions {
			if !b.Build {
				continue
			}
			if b.Progress != "" {
				progressed++
			}
			if !b.Mixed {
				failed = append(failed, "a sample during a 0061/0062 build or cleanup shows no granted 8330002 on the boot's backend")
			}
			if b.Boot {
				failed = append(failed, "a sample during a 0061/0062 build or cleanup shows the boot's granted 8330001")
			}
		}
	}
	if progressed == 0 {
		unknown = append(unknown, "no sample saw an active 0061/0062 statement with its progress row")
	}
	return failed, unknown
}

// releaseCauses judges closed-set-boot-release. A sample less than raceSampleBound after the last
// record decides nothing unless it is the first post-health sample. absent holds the causes that
// only withhold a PASS (withAbsent).
func (o closedBootObservation) releaseCauses() (failed, unknown, absent []string) {
	post := o.postHealth()
	unknown = closedSampleGaps(o.Samples, o.FirstStatement, post)
	if o.LastRecord.IsZero() {
		unknown = append(unknown, "no closed-set version record was seen")
	}
	decided := 0
	for _, s := range o.Samples {
		if !(s.At.Equal(post) || !o.LastRecord.IsZero() && !s.At.Before(o.LastRecord.Add(raceSampleBound))) {
			continue
		}
		decided++
		for _, b := range s.Sessions {
			if b.Mixed {
				failed = append(failed, "a deciding sample shows a head-boot backend's granted 8330002")
				break
			}
		}
	}
	if decided == 0 {
		unknown = append(unknown, "no deciding sample after the record grace or health 200")
	}
	if o.RecordedBootAttempts > 0 {
		failed = append(failed, "the boot on the fully recorded database takes or asks for 8330002")
	} else if !o.RecordedBootServed {
		unknown = append(unknown, "the boot on the fully recorded database did not reach health 200")
	}
	if o.RecordedBootVersionStatements == 0 {
		absent = append(absent, "the boot on the fully recorded database has no version-table statement in its record")
	}
	return failed, unknown, absent
}

// closedIdleFacts are closed-set-idle-retry's observations: explicit migrate's refused tries,
// sampled waits on 8330002, busy samples between tries, 0061 statements and unknown-file version
// inserts in its windows, whether the processes completed, the held index's table and state,
// whether explicit migrate reached its 8330002 attempt, whether the predecessor recorded 0061, and
// whether the in-progress index was removed during the hold.
type closedIdleFacts struct {
	Refused, Waiting, Busy, Changes, Unnamed                            int
	Complete, TableCorrect, PrefixCompatible, OldRecorded, IndexRemoved bool
}

// closedIdleCauses judges closed-set-idle-retry. A sampled ungranted 8330002, an open statement
// between tries, 0061 work, or the removal of the in-progress index fails it; no refused try, or
// either root fact being false, leaves it UNKNOWN. absent holds the causes that only withhold a
// PASS (withAbsent): a version-table insert of unknown file in its windows, no predecessor 0061
// record to start its after-record clause, and processes that did not complete.
func closedIdleCauses(f closedIdleFacts) (failed, unknown, absent []string) {
	if f.Waiting > 0 {
		failed = append(failed, "a sample during the held old build shows explicit migrate's ungranted 8330002")
	} else if f.Refused == 0 {
		unknown = append(unknown, "explicit migrate recorded no refused try of 8330002 during the hold")
	}
	if f.Busy > 0 {
		failed = append(failed, "explicit migrate keeps an open statement or transaction between tries")
	}
	if f.Changes > 0 {
		failed = append(failed, "explicit migrate sends 0061 build, cleanup or version work during the old build or after finding 0061 recorded")
	}
	if f.IndexRemoved {
		failed = append(failed, "the in-progress INVALID 0061 index was removed during the hold")
	}
	if !f.TableCorrect {
		unknown = append(unknown, "the held 0061 index is not an in-progress index on oauth_access_tokens")
	}
	if !f.PrefixCompatible {
		unknown = append(unknown, "explicit migrate did not reach its 8330002 attempt during the hold")
	}
	if f.Unnamed > 0 {
		absent = append(absent, "explicit migrate sends a version-table insert of unknown file during the old build or after its 0061 record")
	}
	if !f.OldRecorded {
		absent = append(absent, "the predecessor's record shows no committed 0061 version record")
	}
	if !f.Complete {
		absent = append(absent, "the processes did not complete the observation")
	}
	return failed, unknown, absent
}

// runnerLockOrderCauses judges runner-lock-order: a sample in which a backend whose last statement
// is its migration-runner try does not hold the class is a retry sample of that backend's
// application, and in it no session of that application may hold or wait on 8330002, whichever
// connection of the process it is. The samples must run from before the first retry sample to
// after the last, at most raceSampleBound apart.
func runnerLockOrderCauses(samples []closedSnapshot) (failed, unknown []string, summary map[string]any) {
	var first, last time.Time
	retries, violations := 0, 0
	var violating []closedSnapshot
	for _, s := range samples {
		retrying := map[string]bool{}
		for _, b := range s.Sessions {
			if !b.Runner && strings.HasPrefix(b.query, "select pg_try_advisory_lock(hashtextextended('cipher-migration-runner:'") {
				retrying[b.App] = true
			}
		}
		if len(retrying) == 0 {
			continue
		}
		retries++
		if first.IsZero() {
			first = s.At
		}
		last = s.At
		bad := false
		for _, b := range s.Sessions {
			bad = bad || retrying[b.App] && (b.Mixed || b.MixedWait)
		}
		if bad {
			violations++
			if len(violating) < 5 {
				violating = append(violating, s)
			}
		}
	}
	if violations > 0 {
		failed = append(failed, "a sample of Runner B retrying the migration-runner class shows its granted or waiting 8330002")
	}
	if retries == 0 {
		unknown = append(unknown, "no sample saw Runner B retrying the migration-runner class")
	} else {
		unknown = append(unknown, closedSampleGaps(samples, first, last)...)
	}
	return failed, unknown, map[string]any{"samples": len(samples), "retry_samples": retries, "violating_samples": violations, "first_violations": violating,
		"max_gap_ms": closedMaxGap(samples, first, last), "sample_gaps": closedGapRecords(samples, first, last)}
}

// closed-set-boot-lock and closed-set-boot-release judge the samples of one window, and that
// window's gap records agree with closedSampleGaps: a record for each gap or failed sample that
// leaves it UNKNOWN, an open one for a window the samples do not cover, and none for a covered one.
func TestClosedBootSamplesRequireCoverageAndSeparateReleaseGrace(t *testing.T) {
	t.Parallel()
	at := time.Unix(1000, 0)
	base := closedBootObservation{FirstStatement: at, LastRecord: at.Add(40 * time.Millisecond), Health: at.Add(180 * time.Millisecond), RecordedBootServed: true, RecordedBootVersionStatements: 1,
		Samples: []closedSnapshot{
			{At: at.Add(-time.Millisecond)},
			{At: at.Add(20 * time.Millisecond), Sessions: []closedBackend{{Build: true, Mixed: true, Progress: "waiting for writers before build"}}},
			{At: at.Add(80 * time.Millisecond), Sessions: []closedBackend{{Mixed: true}}},
			{At: at.Add(150 * time.Millisecond)},
			{At: at.Add(190 * time.Millisecond)},
		}}
	for _, c := range []struct {
		name          string
		change        func(*closedBootObservation)
		lock, release auditStatus
	}{
		{"covered", func(*closedBootObservation) {}, auditPass, auditPass},
		{"build without key", func(o *closedBootObservation) {
			o.Samples[1].Sessions = []closedBackend{{Build: true, Progress: "waiting for writers before build"}}
		}, auditFail, auditPass},
		{"old key during build", func(o *closedBootObservation) {
			o.Samples[1].Sessions = []closedBackend{{Build: true, Mixed: true, Boot: true, Progress: "waiting for writers before build"}}
		}, auditFail, auditPass},
		{"held after grace", func(o *closedBootObservation) { o.Samples[3].Sessions = []closedBackend{{Mixed: true}} }, auditPass, auditFail},
		{"held at first post-health sample within grace", func(o *closedBootObservation) {
			o.LastRecord = at.Add(160 * time.Millisecond)
			o.Samples[4].Sessions = []closedBackend{{Mixed: true}}
		}, auditPass, auditFail},
		{"held only inside grace", func(o *closedBootObservation) { o.Samples[2].Sessions = []closedBackend{{Mixed: true}} }, auditPass, auditPass},
		{"recorded boot tries key", func(o *closedBootObservation) { o.RecordedBootAttempts = 1 }, auditPass, auditFail},
		{"recorded boot did not serve", func(o *closedBootObservation) { o.RecordedBootServed = false }, auditPass, auditUnknown},
		{"recorded boot's record holds no version-table statement", func(o *closedBootObservation) { o.RecordedBootVersionStatements = 0 }, auditPass, auditUnknown},
		{"held after grace beside an empty recorded-boot record", func(o *closedBootObservation) {
			o.Samples[3].Sessions = []closedBackend{{Mixed: true}}
			o.RecordedBootVersionStatements = 0
		}, auditPass, auditFail},
		{"gap", func(o *closedBootObservation) { o.Samples[2].At = at.Add(125 * time.Millisecond) }, auditUnknown, auditUnknown},
		{"gap beside a violation", func(o *closedBootObservation) {
			o.Samples[1].Sessions = []closedBackend{{Build: true, Progress: "waiting for writers before build"}}
			o.Samples[2].At = at.Add(125 * time.Millisecond)
		}, auditUnknown, auditUnknown},
		{"failed sample", func(o *closedBootObservation) { o.Samples[2].Error = true }, auditUnknown, auditUnknown},
		{"no active sample with progress", func(o *closedBootObservation) { o.Samples[1].Sessions = []closedBackend{{Build: true, Mixed: true}} }, auditUnknown, auditPass},
		{"no post-health sample", func(o *closedBootObservation) { o.Health = at.Add(time.Second) }, auditUnknown, auditUnknown},
	} {
		recorded := map[string]int{"gap": 1, "gap beside a violation": 1, "failed sample": 2}[c.name]
		t.Run(c.name, func(t *testing.T) {
			o := base
			o.Samples = append([]closedSnapshot(nil), base.Samples...)
			c.change(&o)
			if got := raceVerdict(o.lockCauses()); got != c.lock {
				failed, unknown := o.lockCauses()
				t.Errorf("closed-set-boot-lock = %s, want %s; failed %q unknown %q", got, c.lock, failed, unknown)
			}
			failed, unknown, absent := o.releaseCauses()
			if got := raceVerdict(failed, withAbsent(failed, unknown, absent)); got != c.release {
				t.Errorf("closed-set-boot-release = %s, want %s; failed %q unknown %q absent %q", got, c.release, failed, unknown, absent)
			}
			post := o.postHealth()
			gaps, unjudged := closedGapRecords(o.Samples, o.FirstStatement, post), closedSampleGaps(o.Samples, o.FirstStatement, post)
			if len(gaps.Records)+gaps.Unkept != recorded || (recorded > 0 || gaps.Open != nil) != (len(unjudged) > 0) {
				t.Errorf("closed gap records %+v beside closedSampleGaps %q; want %d records, and a record exactly when the samples leave a gap", gaps, unjudged, recorded)
			}
		})
	}
}

func TestRunnerLockOrderReadsOnlyRunnerBRetrySamples(t *testing.T) {
	t.Parallel()
	at := time.Unix(5000, 0)
	const try = "select pg_try_advisory_lock(hashtextextended('cipher-migration-runner:', 0))"
	retry := func(ms int, b closedBackend) closedSnapshot {
		b.query = try
		return closedSnapshot{At: at.Add(time.Duration(ms) * time.Millisecond), Sessions: []closedBackend{b}}
	}
	for _, c := range []struct {
		name    string
		samples []closedSnapshot
		want    auditStatus
	}{
		{"idle retries without the key", []closedSnapshot{{At: at}, retry(20, closedBackend{Idle: true}), retry(40, closedBackend{Idle: true}), {At: at.Add(60 * time.Millisecond)}}, auditPass},
		{"granted key while retrying", []closedSnapshot{{At: at}, retry(20, closedBackend{Mixed: true}), retry(40, closedBackend{Mixed: true})}, auditFail},
		{"waiting on the key while retrying", []closedSnapshot{{At: at}, retry(20, closedBackend{MixedWait: true})}, auditFail},
		{"key held after the class was taken", []closedSnapshot{{At: at}, retry(20, closedBackend{}), retry(40, closedBackend{Runner: true, Mixed: true})}, auditPass},
		{"key on another connection of the retrying process", []closedSnapshot{{At: at}, func() closedSnapshot {
			s := retry(20, closedBackend{App: "b", Idle: true})
			s.Sessions = append(s.Sessions, closedBackend{App: "b", Mixed: true})
			return s
		}()}, auditFail},
		{"another application's key while retrying", []closedSnapshot{{At: at}, func() closedSnapshot {
			s := retry(20, closedBackend{App: "b", Idle: true})
			s.Sessions = append(s.Sessions, closedBackend{App: "a", Mixed: true})
			return s
		}(), {At: at.Add(40 * time.Millisecond)}}, auditPass},
		{"no retry sample", []closedSnapshot{{At: at}}, auditUnknown},
		{"gap during retries", []closedSnapshot{{At: at}, retry(20, closedBackend{}), retry(140, closedBackend{})}, auditUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			failed, unknown, _ := runnerLockOrderCauses(c.samples)
			if got := raceVerdict(failed, unknown); got != c.want {
				t.Errorf("runner-lock-order = %s, want %s; failed %q unknown %q", got, c.want, failed, unknown)
			}
		})
	}
}

func TestClosedIdleRetryRequiresARefusedTryAndRejectsABlockingHold(t *testing.T) {
	t.Parallel()
	idle := closedIdleFacts{Refused: 2, Complete: true, TableCorrect: true, PrefixCompatible: true, OldRecorded: true}
	for _, c := range []struct {
		name   string
		change func(*closedIdleFacts)
		want   auditStatus
	}{
		{"idle retries", func(*closedIdleFacts) {}, auditPass},
		{"blocking hold", func(f *closedIdleFacts) { f.Refused, f.Waiting, f.Complete = 0, 1, false }, auditFail},
		{"no refused try", func(f *closedIdleFacts) { f.Refused = 0 }, auditUnknown},
		{"open transaction between tries", func(f *closedIdleFacts) { f.Busy = 1 }, auditFail},
		{"cleanup during the old build", func(f *closedIdleFacts) { f.Changes = 1 }, auditFail},
		{"version insert of unknown file", func(f *closedIdleFacts) { f.Unnamed = 1 }, auditUnknown},
		{"no predecessor 0061 record", func(f *closedIdleFacts) { f.OldRecorded = false }, auditUnknown},
		{"blocking hold, no predecessor 0061 record", func(f *closedIdleFacts) { f.Refused, f.Waiting, f.OldRecorded = 0, 1, false }, auditFail},
		{"a cleanup beside a version insert of unknown file", func(f *closedIdleFacts) { f.Changes, f.Unnamed = 1, 1 }, auditFail},
		{"in-progress index removed, no predecessor 0061 record", func(f *closedIdleFacts) { f.IndexRemoved, f.OldRecorded = true, false }, auditFail},
		{"process failure alone", func(f *closedIdleFacts) { f.Complete = false }, auditUnknown},
		{"wrong held table", func(f *closedIdleFacts) { f.Waiting, f.TableCorrect = 1, false }, auditUnknown},
		{"prefix blocked", func(f *closedIdleFacts) { f.PrefixCompatible = false }, auditUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := idle
			c.change(&f)
			failed, unknown, absent := closedIdleCauses(f)
			if got := raceVerdict(failed, withAbsent(failed, unknown, absent)); got != c.want {
				t.Errorf("closed-set-idle-retry = %s, want %s; failed %q unknown %q absent %q", got, c.want, failed, unknown, absent)
			}
		})
	}
}

// A closed-set gap runs from one sample's send to the next's, so its query is the one sent at its
// start and its tick to send runs from that query's answer to the next send. Only pairs in the
// judged window count, a failed sample on either side included, and an uncovered window is one
// open record.
func TestClosedGapRecordsSplitFromOneSendToTheNext(t *testing.T) {
	t.Parallel()
	at := time.Unix(4000, 0)
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	snapshot := func(sent int, build bool) closedSnapshot {
		c := clockAt(ms(sent + 10))
		s := closedSnapshot{At: ms(sent), clock: c}
		if build {
			s.Sessions = []closedBackend{{Build: true}}
		}
		return s
	}
	failed := snapshot(330, false)
	failed.Error, failed.clock.failure = true, "ERROR: canceling statement due to user request (SQLSTATE 57014)"
	samples := []closedSnapshot{snapshot(0, false), snapshot(20, true), snapshot(170, true), snapshot(190, false), failed, snapshot(350, false)}
	got := closedGapRecords(samples, ms(10), ms(340))
	if len(got.Records) != 3 || got.Unkept != 0 || got.Open != nil || got.NearMisses != 2 {
		t.Fatalf("closed gaps = %+v; want the 150 ms gap, the 140 ms gap the failed sample ends, and the gap it starts", got)
	}
	first := got.Records[0]
	want := &gapSplit{TickToSendMS: 140, SendToServerMS: new(1.0), ServerMS: new(6.0), BindToStatementMS: new(1.0), ReturnMS: new(3.0), Known: true}
	if first.Milliseconds != 150 || !first.Start.Equal(ms(20)) || first.PhaseAtStart != "closed-set-build-or-cleanup" || !reflect.DeepEqual(first.Split, want) {
		t.Errorf("the 150 ms gap = %+v with split %+v; want its query sent at its start and %+v", first, first.Split, want)
	}
	for _, r := range got.Records[1:] {
		if len(r.FailedSamples) != 1 || r.FailedSamples[0].Error != failed.clock.failure {
			t.Errorf("a gap beside the failed sample = %+v; want the failure's error", r)
		}
	}
	if gaps := closedSampleGaps(samples, ms(10), ms(340)); len(gaps) == 0 {
		t.Errorf("closedSampleGaps judged the recorded gaps covered")
	}
	if inside := closedGapRecords(samples, ms(200), ms(320)); len(inside.Records) != 1 || !inside.Records[0].Start.Equal(ms(190)) {
		t.Errorf("the window 200..320 ms recorded %+v; want only the gap that reaches into it", inside.Records)
	}
	if open := closedGapRecords(samples, ms(10), ms(400)).Open; open == nil || !open.Start.Equal(ms(350)) {
		t.Errorf("a window past the last sample recorded open gap %+v; want one from the last sample", open)
	}
}
