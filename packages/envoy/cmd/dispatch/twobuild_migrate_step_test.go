//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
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

// TestTheAsksNodeMigrationAppliesThroughMigrateWhileReadsOverlapThenStop holds the runner to
// its own policy: it retries through a 20-second overlap and applies once the readers drain.
func TestTheAsksNodeMigrationAppliesThroughMigrateWhileReadsOverlapThenStop(t *testing.T) {
	const (
		version     = 20261125163550
		migration   = "20261125163550_asks_node.up.sql"
		sampleEvery = 100 * time.Millisecond
		overlap     = 20 * time.Second
		// PR #6918's lull test allows the 500 ms lock wait and 300 ms for the
		// rollback and catalog-only DDL. This workload does not read ask_followers.
		extraWait = 800 * time.Millisecond
	)
	b := unmigratedPair(t, openFirstRolloutBuild(t))
	dsn := b.databaseURL(t)
	apps := []string{"twobuild-asks-old-a", "twobuild-asks-old-b"}
	var old []*dispatchProcess
	for _, app := range apps {
		options := b.options(nil)
		options.Binary, options.WebDist = b.build.path("envoy-dispatch"), b.build.path("web")
		p := startDispatchProcessWith(t, releaseDSN(t, dsn, "application_name", app), options)
		p.waitHealthy(t)
		old = append(old, p)
	}
	instances := laneRegistry(t, b.database)
	if len(instances) != len(old) {
		t.Fatalf("registry before migration = %v, want both earlier processes", instances)
	}
	applied := func() bool {
		return migrateRead[bool](t, b.database, `select exists (select from schema_migrations where version = $1)`, version)
	}
	if applied() {
		t.Fatalf("the first-rollout build already applied %s", migration)
	}
	// The first-rollout boot leaves several earlier migrations pending, including a trigger
	// on asks. Apply through the preceding version before starting the measured workload so
	// it is the asks-node migration, not an earlier change, that waits on these reads.
	if err := b.database.MigrateThrough(testwait.Context(t), 20261125144002); err != nil {
		t.Fatalf("prepare the schema immediately before %s: %v", migration, err)
	}
	old[0].createProject(t, "ASKLOCK", "The asks read during migration")
	issue, _ := old[0].createIssueIn(t, "ASKLOCK", "A large list of asks", "# Asks\n")
	path := "/api/v1/asks/open?project=ASKLOCK"

	// The pinned build's project-scoped open-asks route aggregates all open rows in one
	// statement. Bulk seed until pg_locks witnesses it holding ACCESS SHARE for more
	// than two lock waits on both servers. Keep HTTP baselines per server.
	var baseline, lockAge [2]time.Duration
	for seeded, batch := 0, 2048; seeded < 65536; batch *= 2 {
		batch = min(batch, 65536-seeded)
		migrateSQL(t, b.database, `insert into asks (issue_key, author, question)
			select $1, '{"kind":"user","id":"alice"}', 'Fixture question ' || n
			from generate_series($2::int, $3::int) n`, issue, seeded+1, seeded+batch)
		seeded += batch
		migrateSQL(t, b.database, `analyze asks`)
		for i, p := range old {
			baseline[i], lockAge[i] = measureAsksRead(t, b.database, p, path, apps[i])
		}
		t.Logf("%d asks: HTTP baselines %v, sampled lock ages %v", seeded, baseline, lockAge)
		if lockAge[0] > time.Second && lockAge[1] > time.Second {
			break
		}
	}
	if lockAge[0] <= time.Second || lockAge[1] <= time.Second {
		t.Fatalf("the two reads did not hold ACCESS SHARE longer than 1 s: %v", lockAge)
	}

	// Start four back-to-back clients one at a time and witness each joining the overlap.
	// A queued exclusive lock holds off new readers for 500 ms, so a reader that was
	// already running must still hold the relation during that wait.
	streams := make([]*laneReadStream, 0, 4)
	for i := range 4 {
		side := i % len(old)
		streams = append(streams, startLaneReadStream(t, old[side], path, 0))
		testwait.Eventually(t, "another earlier reader to acquire ACCESS SHARE", func() bool {
			return len(laneAsksHolders(t, b.database, apps)) >= i+1
		})
	}
	for _, stream := range streams {
		testwait.Eventually(t, "two replies from the overlapping read stream", func() bool { return stream.answers.Load() >= 2 })
	}
	// Also measure the same concurrency without migration, so the bound does not count
	// contention between the readers themselves as time spent behind migrate.
	for i, stream := range streams {
		side := i % len(old)
		baseline[side] = max(baseline[side], time.Duration(stream.longest.Load()))
	}
	t.Logf("HTTP baselines with overlapping readers: %v", baseline)
	step := startLaneMigrate(t, b.binary, dsn, lanePage(t))
	testwait.Eventually(t, "migrate to time out once on "+migration, func() bool {
		select {
		case <-step.Exited:
			t.Fatalf("migrate ended before the overlap: %s", step.Output)
		default:
		}
		for line := range strings.SplitSeq(step.Output.String(), "\n") {
			if strings.Contains(line, migration) && strings.Contains(line, "the runner tries it again") {
				return true
			}
		}
		return false
	})
	begin := time.Now()
	ticker := time.NewTicker(sampleEvery)
	defer ticker.Stop()
	missing := 0
	samples := int(overlap / sampleEvery)
	for range samples {
		<-ticker.C
		holders := laneAsksHolders(t, b.database, apps)
		t.Logf("asks ACCESS SHARE sample +%s: %v", time.Since(begin).Round(time.Millisecond), holders)
		if len(holders) == 0 {
			missing++
		}
	}
	if missing > 0 {
		t.Errorf("%d of the %d samples had no earlier reader holding ACCESS SHARE on asks", missing, samples)
	}
	if applied() {
		t.Errorf("%s applied before the earlier readers stopped", migration)
	}
	// Signal every client before waiting for any one to drain, so no client starts a
	// new request while another finishes. Each started request must still answer.
	for _, stream := range streams {
		stream.stopSubmitting()
	}
	for i, stream := range streams {
		stream.finish(t, baseline[i%len(old)]+extraWait)
	}
	requireLaneMigrate(t, step)
	if !applied() {
		t.Fatalf("migrate succeeded without applying %s", migration)
	}
	for _, p := range old {
		getJSON(t, p, laneReadProjects, nil)
	}
	if got := laneRegistry(t, b.database); !slices.Equal(got, instances) {
		t.Errorf("registry after migrate = %v, want the same earlier instances %v", got, instances)
	}
}

// laneAskLocks selects only locks held by the earlier servers' list statements, not by their
// other queries or by migrate. query_start measures the statement on the database's clock.
const laneAskLocks = `
	from pg_locks l join pg_stat_activity a using (pid)
	where l.database = (select oid from pg_database where datname = current_database())
	  and l.relation = 'public.asks'::regclass and l.mode = 'AccessShareLock' and l.granted
	  and a.application_name = any($1::text[]) and a.state = 'active'
	  and a.query like '%from asks a%'`

func laneAsksHolders(t *testing.T, db *store.Store, apps []string) []string {
	t.Helper()
	return migrateRead[[]string](t, db, `select coalesce(array_agg(
		format('%s pid=%s statement_age=%s', a.application_name, a.pid, clock_timestamp()-a.query_start)
		order by a.pid), '{}')`+laneAskLocks, apps)
}

func measureAsksRead(t *testing.T, db *store.Store, p *dispatchProcess, path, app string) (elapsed, lockAge time.Duration) {
	t.Helper()
	type answer struct {
		elapsed time.Duration
		err     error
	}
	result := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		elapsed, err := laneRead(ctx, p, path)
		result <- answer{elapsed, err}
	}()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case answer := <-result:
			if answer.err != nil {
				t.Fatalf("measure %s on %s: %v", path, app, answer.err)
			}
			return answer.elapsed, lockAge
		case <-ticker.C:
			ms := migrateRead[float64](t, db, `select coalesce(max(extract(epoch from (clock_timestamp()-a.query_start))), 0)::float8 * 1000`+laneAskLocks, []string{app})
			lockAge = max(lockAge, time.Duration(ms*float64(time.Millisecond)))
		}
	}
}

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
	holder, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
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

func TestAnAskAnOlderBuildWritesAfterTheFirstReadyIsStatedByTheCandidatesTick(t *testing.T) {
	b, old, issue := mixedDecisionPair(t)
	b.b = b.launchCurrent(t, releaseDSN(t, b.databaseURL(t), "application_name", candidateTickApplication), nil)
	waitReadyz(t, b.b)
	ready := startLaneReadStream(t, b.b, "/readyz", 25*time.Millisecond)
	ready.waitForAnswer(t)
	ask := openEarlierAsk(t, old, issue)
	requireAskTick(t, b, ask, true)
	ready.finish(t, 0)
	requireReadyz(t, b.b.url(""), time.Second)
}

func TestTheFirstCandidateIsReadyThoughAnOlderBuildWroteAnAskAfterTheStep(t *testing.T) {
	b, old, issue := mixedDecisionPair(t)
	reads := startLaneReadStream(t, old, laneReadProjects, 25*time.Millisecond)
	reads.waitForAnswer(t)
	unlock := holdServingRegistry(t, b.database)
	b.b = b.launchCurrent(t, releaseDSN(t, b.databaseURL(t), "application_name", candidateTickApplication), nil)
	ask := openEarlierAsk(t, old, issue)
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
	requireAskTick(t, b, ask, false)
	reads.finish(t, 0)
}

func mixedDecisionPair(t *testing.T) (*twoBuilds, *dispatchProcess, string) {
	t.Helper()
	b := unmigratedPair(t, openFirstRolloutBuild(t))
	old := b.startPrevious(t, nil)
	requireLaneMigrate(t, startLaneMigrate(t, b.binary, b.databaseURL(t), lanePage(t)))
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

func openEarlierAsk(t *testing.T, old *dispatchProcess, issue string) string {
	t.Helper()
	body := old.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"When should this be stated?"}`, http.StatusCreated)
	var ask struct{ ID string }
	if err := json.Unmarshal(body, &ask); err != nil || ask.ID == "" {
		t.Fatalf("earlier build's create ask: %v: %s", err, body)
	}
	return ask.ID
}

func markedAsk(t *testing.T, db *store.Store, ask string) bool {
	t.Helper()
	return migrateRead[bool](t, db, `select coalesce(a.node_kind = 'ask' and a.node_address = a.id::text, false)
		and exists (select from graph_nodes n where n.kind = 'ask' and n.id = a.id::text)
		from asks a where a.id = $1::uuid`, ask)
}

func requireAskTick(t *testing.T, b *twoBuilds, ask string, openedWhileReady bool) {
	t.Helper()
	if migrateRead[bool](t, b.database, `select marked from twobuild_harness.ask_writes where ask_id = $1 and action = 'INSERT'`, ask) {
		t.Fatalf("earlier build opened ask %s with its node already marked", ask)
	}
	const backfill = `msg="dispatch: decisions step stated rows written before this release on the store" kind=asks rows=1 `
	testwait.WithinPolling(t, docs.BlockIndexReconcileInterval, 25*time.Millisecond, "the candidate's decisions tick to state ask "+ask, func() bool {
		return markedAsk(t, b.database, ask) && strings.Contains(b.b.Output.String(), backfill)
	})
	if writer := migrateRead[string](t, b.database, `select writer from twobuild_harness.ask_writes where ask_id = $1 and action = 'UPDATE'`, ask); writer != candidateTickApplication {
		t.Fatalf("ask %s was stated by %q, want %q", ask, writer, candidateTickApplication)
	}
	if openedWhileReady {
		ms := migrateRead[float64](t, b.database, `select extract(epoch from (u.written_at - i.written_at))::float8 * 1000
			from twobuild_harness.ask_writes i join twobuild_harness.ask_writes u using (ask_id)
			where i.ask_id = $1 and i.action = 'INSERT' and u.action = 'UPDATE'`, ask)
		if ms > float64(docs.BlockIndexReconcileInterval.Milliseconds()) {
			t.Errorf("ask %s took %.1f ms to state, want at most one %s tick interval", ask, ms, docs.BlockIndexReconcileInterval)
		}
	}
	t.Logf("the candidate's decisions tick stated ask %s", ask)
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
	defer res.Body.Close()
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
