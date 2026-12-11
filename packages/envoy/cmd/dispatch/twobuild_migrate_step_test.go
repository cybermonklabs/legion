//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestAFailedMigrateStepLeavesTheEarlierBuildServingEveryRequest(t *testing.T) {
	b := unmigratedPair(t, openPreviousBuild(t))
	binary := candidateWithLaneMigration(t, "blocked", `alter table projects add column twobuild_pending int;`)
	var old [2]*dispatchProcess
	var pids [len(old)]int
	var instances [len(old)]string
	for i := range old {
		old[i] = b.startPrevious(t, nil)
		pids[i] = old[i].Cmd.Process.Pid
		registered := testwait.Until(t, fmt.Sprintf("PID %d to join the registry", pids[i]), func() ([]string, bool) {
			instances := laneRegistry(t, b.database)
			return instances, len(instances) == i+1
		})
		for _, instance := range registered {
			if !slices.Contains(instances[:i], instance) {
				instances[i] = instance
				break
			}
		}
	}
	ctx := testwait.Context(t)
	// Apply the candidate's own migrations first, beside the earlier processes, as a migrate step
	// does while they serve. A real migration of the candidate that also takes projects would
	// otherwise fail on the lock below before migrate reached the planted one, so only
	// twobuild_blocked is left pending when the lock is taken.
	if err := b.database.Migrate(ctx); err != nil {
		t.Fatalf("apply the candidate's migrations before the planted one: %v", err)
	}
	holder, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table projects in access share mode`); err != nil {
		t.Fatal(err)
	}

	reads := make([]*laneReadStream, 0, len(old))
	for _, p := range old {
		stream := startLaneReadStream(t, p, laneReadProjects, 20*time.Millisecond)
		stream.waitForAnswer(t)
		reads = append(reads, stream)
	}
	step := startLaneMigrate(t, binary, b.databaseURL(t), lanePage(t))
	testwait.Eventually(t, "the planted migration waiting for ACCESS EXCLUSIVE on projects", func() bool {
		select {
		case <-step.Exited:
			t.Fatalf("migrate did not reach the planted lock:\n%s", step.Output)
		default:
		}
		return migrateRead[bool](t, b.database, `select exists (
			select from pg_locks where relation = 'public.projects'::regclass
			and database = (select oid from pg_database where datname = current_database())
			and mode = 'AccessExclusiveLock' and not granted
		)`)
	})
	releaseProcessExit(t, step, 1)
	output := step.Output.String()
	if !strings.Contains(output, "twobuild_blocked.up.sql") ||
		(!strings.Contains(output, "lock timeout") && !strings.Contains(output, "lock_timeout")) {
		t.Fatalf("migrate did not fail on the planted migration's lock wait:\n%s", output)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for i, stream := range reads {
		stream.finish(t, 0)
		select {
		case <-old[i].Exited:
			t.Fatalf("earlier process %d exited: %s", pids[i], old[i].Output)
		default:
		}
		if err := syscall.Kill(pids[i], 0); err != nil {
			t.Errorf("original PID %d (registry instance %s) is not running: %v", pids[i], instances[i], err)
		}
		getJSON(t, old[i], laneReadProjects, nil)
	}
	registered := laneRegistry(t, b.database)
	if len(registered) != len(instances) {
		t.Errorf("registry after failed migrate = %v, want exactly %v", registered, instances)
	}
	for i, instance := range instances {
		if !slices.Contains(registered, instance) {
			t.Errorf("registry no longer names instance %s of PID %d: %v", instance, pids[i], registered)
		}
	}
}

func TestAnOlderBuildGivenTheStepSettingBootsAsItDidBefore(t *testing.T) {
	build := openPreviousBuild(t)
	if hasLaneMigrate(t, build.path("envoy-dispatch")) {
		// CI also pairs the candidate with itself; use the pinned historical binary if present.
		build = openFirstRolloutBuild(t)
	}
	for _, mode := range []string{"unset", "on"} {
		t.Run(mode, func(t *testing.T) {
			b := unmigratedPair(t, build)
			var env map[string]string
			if mode == "on" {
				env = map[string]string{"DISPATCH_MIGRATE_STEP": "on"}
			}
			old := b.startPrevious(t, env)
			old.createProject(t, "OLD", "The earlier build wrote this")
			if got := getJSON(t, old, laneReadProjects, nil); !strings.Contains(string(got), "The earlier build wrote this") {
				t.Fatalf("the earlier build did not read its project: %s", got)
			}
			if count := migrateRead[int](t, b.database, `select count(*) from schema_migrations`); count == 0 {
				t.Fatal("the earlier build did not migrate the empty database")
			}
		})
	}
}

const candidateTickApplication = "twobuild-candidate-tick"

// An ask a process of the first-rollout build opens without its node after the step-on
// candidate's first /readyz 200 is stated by the first candidate DecisionStep.Run tick whose
// read of the asks owed follows the committed write, and every /readyz read answers 200
// meanwhile. requireAskTick says how the candidate's log shows which tick that was.
func TestAnAskAnOlderBuildWritesAfterTheFirstReadyIsStatedByTheCandidatesTick(t *testing.T) {
	b, old, issue := mixedDecisionPair(t)
	b.b = b.launchCurrent(t, releaseDSN(t, b.databaseURL(t), "application_name", candidateTickApplication), nil)
	waitReadyz(t, b.b)
	ready := startLaneReadStream(t, b.b, "/readyz", 25*time.Millisecond)
	ready.waitForAnswer(t)
	ask, answered := openEarlierAsk(t, old, issue)
	requireAskTick(t, b, ask, answered)
	ready.finish(t, 0)
	requireReadyz(t, b.b.url(""), time.Second)
}

// The candidate reads ready though the earlier build opens an ask after the migrate step, while
// the candidate waits to register, and the ask has no node until the candidate's decisions tick
// states it (requireAskTick). The ask is written before the candidate's first /readyz 200, so the
// test holds its node to no tick interval and records neither time.
func TestTheFirstCandidateIsReadyThoughAnOlderBuildWroteAnAskAfterTheStep(t *testing.T) {
	b, old, issue := mixedDecisionPair(t)
	reads := startLaneReadStream(t, old, laneReadProjects, 25*time.Millisecond)
	reads.waitForAnswer(t)
	unlock := holdServingRegistry(t, b.database)
	b.b = b.launchCurrent(t, releaseDSN(t, b.databaseURL(t), "application_name", candidateTickApplication), nil)
	ask, _ := openEarlierAsk(t, old, issue)
	testwait.Eventually(t, "the candidate's registration waiting on the held registry", func() bool {
		return migrateRead[bool](t, b.database, `select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1
			and query like '%pg_advisory_xact_lock($1)%' and `+lockwaittest.WaitingOn("advisory")+`)`, candidateTickApplication)
	})
	waitReadyz(t, b.b, "registry")
	if migrateRead[bool](t, b.database, `select node_kind is not null or node_address is not null
		or exists (select from graph_nodes n where n.kind = 'ask' and n.id = a.id::text)
		from asks a where a.id = $1::uuid`, ask) {
		t.Fatalf("ask %s has a node while the candidate is still waiting to register", ask)
	}
	unlock()
	waitReadyz(t, b.b)
	requireAskTick(t, b, ask, time.Time{})
	reads.finish(t, 0)
}

func mixedDecisionPair(t *testing.T) (*twoBuilds, *dispatchProcess, string) {
	t.Helper()
	b := unmigratedPair(t, openFirstRolloutBuild(t))
	old := b.startPrevious(t, nil)
	b.migrateLane(t, b.binary)
	old.createProject(t, "TICK", "The earlier build writes asks")
	issue, _ := old.createIssueIn(t, "TICK", "The decisions step", "# Decisions\n")
	// Phase 1 logs its count, not each ID. Record the actual insert and the null-to-node
	// transition, with the writer's backend name and database time, in this test's database.
	migrateSQL(t, b.database, `
		create schema twobuild_harness;
		create table twobuild_harness.ask_writes (
			ask_id uuid not null, action text not null, marked boolean not null, writer text not null,
			written_at timestamptz not null, primary key (ask_id, action)
		);
		create function twobuild_harness.witness_ask() returns trigger language plpgsql as $$
		begin
			insert into twobuild_harness.ask_writes
			values (new.id, tg_op, new.node_kind is not null or new.node_address is not null or
				exists (select from graph_nodes n where n.kind = 'ask' and n.id = new.id::text),
				current_setting('application_name'), clock_timestamp());
			return new;
		end $$;
		create trigger lane_open_ask after insert on asks for each row execute function twobuild_harness.witness_ask();
		create trigger lane_mark_ask after update on asks for each row
			when (old.node_kind is null and new.node_kind is not null) execute function twobuild_harness.witness_ask();`)
	return b, old, issue
}

func openEarlierAsk(t *testing.T, old *dispatchProcess, issue string) (string, time.Time) {
	t.Helper()
	body := old.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"When should this be stated?"}`, http.StatusCreated)
	answered := time.Now()
	var ask struct{ ID string }
	if err := json.Unmarshal(body, &ask); err != nil || ask.ID == "" {
		t.Fatalf("earlier build's create ask: %v: %s", err, body)
	}
	return ask.ID, answered
}

func markedAsk(t *testing.T, db *store.Store, ask string) bool {
	t.Helper()
	return migrateRead[bool](t, db, `select coalesce(a.node_kind = 'ask' and a.node_address = a.id::text, false)
		and exists (select from graph_nodes n where n.kind = 'ask' and n.id = a.id::text)
		from asks a where a.id = $1::uuid`, ask)
}

// requireAskTick waits for the candidate's decisions tick to state ask on its node, and checks
// that the candidate wrote the node. Where answered is set, it is when the earlier build's 201
// for ask came back, after the step-on candidate's first /readyz 200. Each tick logs when it read
// the asks owed and whether it found one owed. The insert's trigger time (opened) and answered
// bracket the commit. The stating tick must read an ask owed, and no earlier tick may read
// after answered, or after opened and find an ask owed, and leave it. The stating tick must
// start no later than one tick interval after answered. The database, candidate and test share
// one host clock. The wait allows two intervals, so the node write and tick start times are
// logged before the check of one interval fails. A backfill or tick failure while the ask was
// owed is a defect of its own.
func requireAskTick(t *testing.T, b *twoBuilds, ask string, answered time.Time) {
	t.Helper()
	if migrateRead[bool](t, b.database, `select marked from twobuild_harness.ask_writes where ask_id = $1 and action = 'INSERT'`, ask) {
		t.Fatalf("earlier build opened ask %s with its node already marked", ask)
	}
	const backfill = `msg="dispatch: decisions step stated rows written before this release on the store" kind=asks rows=1 `
	testwait.WithinPolling(t, 2*docs.BlockIndexReconcileInterval, 25*time.Millisecond, "the candidate's decisions tick to state ask "+ask, func() bool {
		for range completeLines(b.b.Output.String(), backfill) {
			return markedAsk(t, b.database, ask)
		}
		return false
	})
	if writer := migrateRead[string](t, b.database, `select writer from twobuild_harness.ask_writes where ask_id = $1 and action = 'UPDATE'`, ask); writer != candidateTickApplication {
		t.Fatalf("ask %s was stated by %q, want %q", ask, writer, candidateTickApplication)
	}
	if !answered.IsZero() {
		opened := migrateRead[time.Time](t, b.database, `select written_at from twobuild_harness.ask_writes where ask_id = $1 and action = 'INSERT'`, ask)
		ms := migrateRead[float64](t, b.database, `select extract(epoch from (u.written_at - i.written_at))::float8 * 1000
			from twobuild_harness.ask_writes i join twobuild_harness.ask_writes u using (ask_id)
			where i.ask_id = $1 and i.action = 'INSERT' and u.action = 'UPDATE'`, ask)
		t.Logf("ask %s was stated %.1f ms after the earlier build opened it", ask, ms)
		started := requireStatingTick(t, b.b.Output.String(), backfill, ask)
		t.Logf("the tick that stated ask %s started %.1f ms after the earlier build opened it", ask, float64(started.Sub(opened).Microseconds())/1000)
		output := waitForAskTickRead(t, b.b, started)
		var statingRead time.Time
		for line := range completeLines(output, asksReadLine) {
			tick := decisionStepLogTime(t, line, "tick_started")
			readAt := decisionStepLogTime(t, line, "asks_read_at")
			owed, err := strconv.ParseBool(decisionStepLogAttr(t, line, "asks_owed"))
			if err != nil {
				t.Fatalf("parse the asks_owed of the candidate's line %q: %v", line, err)
			}
			if !tick.After(started) && readAt.IsZero() {
				t.Errorf("the candidate tick that started at %s checked asks owed and ran backfill without recording asks_read_at: %q", tick, line)
				continue
			}
			if tick.Equal(started) {
				statingRead = readAt
				if !owed {
					t.Errorf("the tick that stated ask %s started at %s but read asks_owed=false at %s", ask, tick, readAt)
				}
			}
			if tick.Before(started) && (readAt.After(answered) || readAt.After(opened) && owed) {
				t.Errorf("the first tick whose read followed the write did not state ask %s: tick started at %s, read at %s (%s after opened, %s after answered), asks_owed=%t", ask, tick, readAt, readAt.Sub(opened), readAt.Sub(answered), owed)
			}
		}
		t.Logf("the tick that stated ask %s started %s and read the asks owed %s after the earlier build's 201; the 201 was %s after its insert trigger", ask, started.Sub(answered), statingRead.Sub(answered), answered.Sub(opened))
		if started.Sub(answered) > docs.BlockIndexReconcileInterval {
			t.Errorf("the tick that stated ask %s started %s after the earlier build's 201, want at most one %s tick interval", ask, started.Sub(answered), docs.BlockIndexReconcileInterval)
		}
		for line := range strings.Lines(output) {
			if strings.Contains(line, "decisions step backfill; the next tick tries again") ||
				strings.Contains(line, "decisions step tick; the next tick tries again") {
				t.Errorf("the candidate had a decisions step failure while ask %s was owed: %s", ask, line)
			}
		}
	}
	t.Logf("the candidate's decisions tick stated ask %s", ask)
}

// completeLines yields each line of output that ends in a newline and holds every one of parts,
// without its newline, so a line the candidate is still writing is never read.
func completeLines(output string, parts ...string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for line := range strings.Lines(output) {
			if strings.HasSuffix(line, "\n") && holdsAll(line, parts...) && !yield(strings.TrimSuffix(line, "\n")) {
				return
			}
		}
	}
}

// requireStatingTick answers the tick_started of the candidate's only line that holds backfill.
// With one ask owed, no other line can identify the tick that stated it.
func requireStatingTick(t *testing.T, output, backfill, ask string) time.Time {
	t.Helper()
	var line string
	var count int
	for next := range completeLines(output, backfill) {
		line = next
		count++
	}
	if count != 1 {
		t.Fatalf("the candidate logged %d lines stating ask %s, want exactly one holding %q:\n%s", count, ask, backfill, output)
	}
	return decisionStepLogTime(t, line, "tick_started")
}

const asksReadLine = `msg="dispatch: decisions step read the asks owed"`

// waitForAskTickRead waits for the read line of the tick that started at started and answers
// the output through that line, so a caller can read every earlier tick's read too.
func waitForAskTickRead(t *testing.T, p *dispatchProcess, started time.Time) string {
	t.Helper()
	var output string
	testwait.WithinPolling(t, docs.BlockIndexReconcileInterval, 25*time.Millisecond, "the stating tick's read of the asks owed", func() bool {
		output = p.Output.String()
		for line := range completeLines(output, asksReadLine) {
			if decisionStepLogTime(t, line, "tick_started").Equal(started) {
				return true
			}
		}
		return false
	})
	return output
}

func decisionStepLogTime(t *testing.T, line, key string) time.Time {
	t.Helper()
	value := decisionStepLogAttr(t, line, key)
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse the %s of the candidate's line %q: %v", key, line, err)
	}
	return parsed
}

func decisionStepLogAttr(t *testing.T, line, key string) string {
	t.Helper()
	value, ok := logAttributes(line)[key]
	if !ok {
		t.Fatalf("the candidate's line has no %s: %q", key, line)
	}
	return value
}

// laneRead gives requests a deadline above the runner's per-attempt lock wait. The caller can
// still judge a tighter latency bound against the measured request time.
func laneRead(ctx context.Context, p *dispatchProcess, path string) (time.Duration, error) {
	begin := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 2*pgmigrate.LockTimeout+5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url(path), nil)
	if err != nil {
		return 0, err
	}
	req.Header = asUser(dispatchTestLogin)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return time.Since(begin), err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
		return time.Since(begin), fmt.Errorf("status %d: %s (read error: %v)", res.StatusCode, body, err)
	}
	_, err = io.Copy(io.Discard, res.Body)
	return time.Since(begin), err
}

type laneReadStats struct {
	failed int
	first  error
}

type laneReadStream struct {
	p              *dispatchProcess
	path           string
	answers        atomic.Int64
	longest        atomic.Int64
	stats          laneReadStats
	stopSubmitting func()
	done           <-chan struct{}
}

// startLaneReadStream stops submitting, but does not cancel, requests when stop is called.
// Joining observes every answer, including any request blocked when the stream stopped.
func startLaneReadStream(t *testing.T, p *dispatchProcess, path string, pace time.Duration) *laneReadStream {
	t.Helper()
	stream := &laneReadStream{p: p, path: path}
	ctx := testwait.Context(t)
	stop, done := make(chan struct{}), make(chan struct{})
	stream.stopSubmitting = sync.OnceFunc(func() { close(stop) })
	stream.done = done
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			elapsed, err := laneRead(ctx, p, path)
			if ns := elapsed.Nanoseconds(); ns > stream.longest.Load() {
				stream.longest.Store(ns)
			}
			if err != nil {
				stream.stats.failed++
				if stream.stats.first == nil {
					stream.stats.first = err
				}
			}
			stream.answers.Add(1)
			if pace > 0 {
				select {
				case <-stop:
					return
				case <-time.After(pace):
				}
			}
		}
	}()
	t.Cleanup(func() { stream.stopSubmitting(); <-stream.done })
	return stream
}

func (s *laneReadStream) waitForAnswer(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "a response from "+s.p.url(s.path), func() bool { return s.answers.Load() > 0 })
}

func (s *laneReadStream) finish(t *testing.T, bound time.Duration) {
	t.Helper()
	s.stopSubmitting()
	<-s.done
	count := s.answers.Load()
	longest := time.Duration(s.longest.Load())
	t.Logf("%s: %d responses, %d failed, longest %s", s.p.url(s.path), count, s.stats.failed, longest)
	if count == 0 || s.stats.failed != 0 {
		t.Errorf("%s: %d requests, %d failed; first failure: %v", s.p.url(s.path), count, s.stats.failed, s.stats.first)
	}
	if bound > 0 && longest > bound {
		t.Errorf("%s: longest read %s exceeded %s", s.p.url(s.path), longest, bound)
	}
}
