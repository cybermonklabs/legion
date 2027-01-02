//go:build multiprocess && testhooks

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	smallRepeatKey        = "graph_tuples_repeat_key"
	smallRepeatKeyVersion = 20261231003000

	statementsOfTheReleaseBefore = "testdata/graph_tuples_sent_by_67_0_0_and_91_0_0/"

	repeatKeySessions   = 8
	repeatKeyFirstEvent = int64(9700000)
)

var repeatKeyWrites = flag.Int("repeat-key-writes", 4000, "the least number of writes of the race over the repeat keys of graph_tuples")

type repeatKeyPhase int

const (
	beforeTheBuild repeatKeyPhase = iota
	duringTheBuild
	withAllThree
	duringTheDrops
	withTheSmallKeyAlone
	repeatKeyPhases
)

func (p repeatKeyPhase) String() string {
	return [...]string{"before the build", "during the build", "with all three keys", "during the drops", "with the small key alone"}[p]
}

type repeatKeys struct {
	small, smallValid       bool
	olderStand, olderUsable int
}

func (k repeatKeys) phase() repeatKeyPhase {
	switch {
	case !k.small:
		return beforeTheBuild
	case !k.smallValid:
		return duringTheBuild
	case k.olderUsable == 2:
		return withAllThree
	case k.olderStand > 0:
		return duringTheDrops
	}
	return withTheSmallKeyAlone
}

func readRepeatKeys(ctx context.Context, q store.Queryer) (keys repeatKeys, err error) {
	err = q.QueryRow(ctx, `
		select coalesce(bool_or(name = $1), false), coalesce(bool_or(name = $1 and indisvalid), false),
		       count(*) filter (where name <> $1), count(*) filter (where name <> $1 and indisvalid)
		from unnest(array[$1, 'graph_tuples_once', 'graph_tuples_value_once']) name
		join pg_index on indexrelid = to_regclass('public.' || name)`, smallRepeatKey).
		Scan(&keys.small, &keys.smallValid, &keys.olderStand, &keys.olderUsable)
	return keys, err
}

type statedAtOnce struct {
	file, sql     string
	params, older []any
	facts         int
}

// sourceLockParams are the leading parameters of a statement of this build that name the rows whose keys it locks.
const sourceLockParams = 8

func statedAt(ctx context.Context, event int64) (statedAtOnce, error) {
	at, who := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "repeats"}
	id := fmt.Sprintf("repeat-%d", event)
	arms := func(file string, facts int, tuples []graphstore.Tuple, claims []graphstore.Claim, conditional graphstore.ConditionalTuples) (statedAtOnce, error) {
		written, params, err := graphstore.WriteArmsWhere(ctx, 1, nil, tuples, claims, conditional)
		if err != nil {
			return statedAtOnce{}, err
		}
		_, unclaimed, err := graphstore.WriteArmsWhere(ctx, 1, nil, tuples, nil, conditional)
		if err != nil {
			return statedAtOnce{}, err
		}
		stated, claimed := params[sourceLockParams:], len(params)-len(unclaimed)
		return statedAtOnce{file: file, sql: "with " + written + "\nselect 1", params: params,
			older: slices.Concat(stated[claimed:], stated[:claimed]), facts: facts}, nil
	}
	link := func(kind graphstore.LinkKind) graphstore.Tuple {
		return graphstore.Tuple{FromKind: "invented_ab", FromID: id, Kind: kind, ToKind: "invented_gh", ToID: "ij", At: at, Who: who, SourceEvent: event, Asserted: true}
	}
	value := func(attribute, stated string) graphstore.Tuple {
		return graphstore.Tuple{FromKind: "invented_ab", FromID: id, Attribute: attribute, ToKind: graphstore.KindValue, ToID: stated, At: at, Who: who, SourceEvent: event, Asserted: true}
	}
	switch event % 3 {
	case 0:
		return arms("arms.sql", 4, []graphstore.Tuple{link(graphstore.LinkMentions), value("stated", "ij")},
			[]graphstore.Claim{{
				FromKind: graphstore.KindRole, FromID: id, Kind: graphstore.LinkHeldBy, ToKind: graphstore.KindSession, ToID: "holder",
				At: at, Who: who, SourceEvent: event,
			}},
			graphstore.ConditionalTuples{Where: "true", Tuples: []graphstore.Tuple{link(graphstore.LinkServes)}})
	case 1:
		return arms("values.sql", 3, []graphstore.Tuple{
			value(graphstore.AttributeProject, "RACE"),
			value(graphstore.AttributeState, graphstore.StateLive),
			value(graphstore.AttributeVisibility, graphstore.VisibilityProject),
		}, nil, graphstore.ConditionalTuples{})
	default:
		var batch pgx.Batch
		frame := graphstore.FrameTuple(id, "a frame", at)
		frame.SourceEvent = event
		if err := graphstore.QueueFrameTuple(&batch, frame); err != nil {
			return statedAtOnce{}, err
		}
		return statedAtOnce{file: "frame.sql", sql: batch.QueuedQueries[0].SQL, params: batch.QueuedQueries[0].Arguments, older: batch.QueuedQueries[0].Arguments, facts: 1}, nil
	}
}

type repeatKeyRace struct {
	sessions []*pgx.Conn
	watcher  *pgx.Conn
	stop     chan struct{}
	done     chan error

	mu      sync.Mutex
	rounds  [repeatKeyPhases]int
	again   [repeatKeyPhases]int
	longest [repeatKeyPhases]time.Duration
	writes  int
	facts   int
}

func startRepeatKeyRace(t *testing.T, database *store.Store) *repeatKeyRace {
	t.Helper()
	ctx := testwait.Context(t)
	connect := func() *pgx.Conn {
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect a session of the race: %v", err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	race := &repeatKeyRace{watcher: connect(), stop: make(chan struct{}), done: make(chan error, 1)}
	for range repeatKeySessions {
		race.sessions = append(race.sessions, connect())
	}
	recorded := map[string]string{}
	for _, file := range []string{"arms.sql", "values.sql", "frame.sql"} {
		sent, err := os.ReadFile(statementsOfTheReleaseBefore + file)
		if err != nil {
			t.Fatalf("read a statement of the release before: %v", err)
		}
		recorded[file] = string(sent)
	}
	go func() { race.done <- race.run(ctx, recorded) }()
	return race
}

func (r *repeatKeyRace) run(ctx context.Context, recorded map[string]string) error {
	for event := repeatKeyFirstEvent; ; event++ {
		select {
		case <-r.stop:
			return nil
		default:
		}
		before, err := readRepeatKeys(ctx, r.watcher)
		if err != nil {
			return fmt.Errorf("read the keys before event %d: %w", event, err)
		}
		if !before.smallValid && before.olderUsable != 2 {
			return fmt.Errorf("before event %d the keys are %+v: an older key is gone while the small one is not valid", event, before)
		}
		facts, longest, err := r.round(ctx, recorded, event)
		if err != nil {
			return fmt.Errorf("event %d, with the keys %+v before it: %w", event, before, err)
		}
		after, err := readRepeatKeys(ctx, r.watcher)
		if err != nil {
			return fmt.Errorf("read the keys after event %d: %w", event, err)
		}
		r.mu.Lock()
		r.writes += repeatKeySessions
		r.facts += facts
		if phase := before.phase(); phase == after.phase() {
			r.rounds[phase]++
			r.again[phase] += (repeatKeySessions - 1) * facts
			r.longest[phase] = max(r.longest[phase], longest)
		}
		r.mu.Unlock()
	}
}

func (r *repeatKeyRace) round(ctx context.Context, recorded map[string]string, event int64) (facts int, longest time.Duration, err error) {
	stated, err := statedAt(ctx, event)
	if err != nil {
		return 0, 0, err
	}
	type answer struct {
		took time.Duration
		err  error
	}
	answers := make(chan answer, len(r.sessions))
	start := make(chan struct{})
	for index, session := range r.sessions {
		sql, params, sender := stated.sql, stated.params, "this build"
		if index%2 == 0 {
			sql, params, sender = recorded[stated.file], stated.older, "the release before"
		}
		go func() {
			<-start
			began := time.Now()
			_, err := session.Exec(ctx, sql, params...)
			if err != nil {
				err = fmt.Errorf("%s of %s: %w", stated.file, sender, err)
			}
			answers <- answer{time.Since(began), err}
		}()
	}
	close(start)
	for range r.sessions {
		got := <-answers
		longest, err = max(longest, got.took), errors.Join(err, got.err)
	}
	return stated.facts, longest, err
}

func (r *repeatKeyRace) await(t *testing.T, what string, done func() bool) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		select {
		case err := <-r.done:
			t.Fatalf("the race ended before %s: %v", what, err)
		default:
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return done()
	})
}

func (r *repeatKeyRace) awaitRounds(t *testing.T, phase repeatKeyPhase, least int) {
	t.Helper()
	r.await(t, fmt.Sprintf("%d events %s", least, phase), func() bool { return r.rounds[phase] >= least })
}

func (r *repeatKeyRace) end(t *testing.T) {
	t.Helper()
	close(r.stop)
	if err := testwait.Receive(t, "the race to end", r.done); err != nil {
		t.Fatalf("the race ended: %v", err)
	}
	for phase := range repeatKeyPhases {
		t.Logf("%s: %d writes, %d facts stated again, longest write %s", phase, r.rounds[phase]*repeatKeySessions, r.again[phase], r.longest[phase])
		if r.rounds[phase] == 0 {
			t.Errorf("no event lies %s", phase)
		}
	}
	t.Logf("%d writes in all", r.writes)
}

func putTheOlderRepeatKeysBack(t *testing.T, database *store.Store) {
	t.Helper()
	statements := []string{
		`drop index if exists ` + smallRepeatKey,
		`delete from index_build_declarations where index_name = '` + smallRepeatKey + `'`,
		fmt.Sprintf(`delete from schema_migrations where version = %d`, smallRepeatKeyVersion),
		`begin; set local session_replication_role = replica;
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'invented_ab', 'planted-' || n, 'invented_cd', case n % 2 when 0 then 'value' else 'invented_gh' end, 'ij', now(), '{"kind": "user", "id": "planted"}', 1 + n % 1000, true
		from generate_series(1, 100000) n;
		commit`,
	}
	statements = append(statements, slices.DeleteFunc(store.RetiredIndexRebuildsForTest(), func(statement string) bool {
		return !strings.Contains(statement, `"graph_tuples_once"`) && !strings.Contains(statement, `"graph_tuples_value_once"`)
	})...)
	conn, err := pgx.ConnectConfig(testwait.Context(t), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to put the older keys back: %v", err)
	}
	defer conn.Close(context.Background())
	for _, statement := range append([]string{`set statement_timeout = 0`}, statements...) {
		if _, err := conn.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if keys, err := readRepeatKeys(testwait.Context(t), conn); err != nil || keys.phase() != beforeTheBuild || keys.olderUsable != 2 {
		t.Fatalf("the keys of the release before are %+v, %v; want the two older ones alone", keys, err)
	}
}

func holdTheDropsBack(t *testing.T, database *store.Store) (end func()) {
	t.Helper()
	reader, err := pgx.ConnectConfig(testwait.Context(t), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the reader that holds the drops back: %v", err)
	}
	t.Cleanup(func() { reader.Close(context.Background()) })
	if _, err := reader.Exec(testwait.Context(t), `begin; select from graph_tuples limit 1`); err != nil {
		t.Fatalf("read graph_tuples in a transaction that stays open: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := reader.Exec(testwait.Context(t), `commit`); err != nil {
			t.Fatalf("end the reader that holds the drops back: %v", err)
		}
	}
}

func requireNoWriteWaitsForTheBuild(t *testing.T, database *store.Store, build int32) {
	t.Helper()
	if waiting := migrateRead[int](t, database, `select count(*) from pg_stat_activity a
		where a.datname = current_database() and a.`+lockwaittest.WaitingOn("relation")+` and $1 = any(pg_blocking_pids(a.pid))`, build); waiting != 0 {
		t.Fatalf("%d sessions wait for the build of %s", waiting, smallRepeatKey)
	}
}

// Eight sessions state the same facts of one event at one time, four with the statements of the release before. They go on
// from before the build of the small repeat key until it stands alone. Servers of this build make the key, also after the
// test cancels its build, and drop the two older ones, the first of them behind a reader that the test holds open. No
// write waits for a build or fails, and each fact is stored once. The flag -repeat-key-writes sets the least number of
// writes.
func TestNoWriteFailsWhileTheSmallRepeatKeyTakesThePlaceOfTheOlderTwo(t *testing.T) {
	t.Parallel()
	const events = 5
	rig := newIndexBuildRig(t)
	putTheOlderRepeatKeysBack(t, rig.database)
	race := startRepeatKeyRace(t, rig.database)
	race.awaitRounds(t, beforeTheBuild, events)

	env := rig.env("", 1)
	delete(env, "DISPATCH_TEST_MIGRATIONS")
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "2s"
	requireTheOlderKeys := func(when string, small bool) {
		t.Helper()
		keys, err := readRepeatKeys(testwait.Context(t), rig.database.Pool)
		if err != nil || keys.small != small || keys.smallValid || keys.olderUsable != 2 {
			t.Fatalf("%s the keys are %+v, %v; want the two older ones to stand", when, keys, err)
		}
	}
	withoutTheBuildJob := startDispatchProcessWith(t, rig.url, noJobProcessEnv(env))
	waitReadyz(t, withoutTheBuildJob)
	deferred := logLine("dispatch: the retirement of an index is deferred behind maintenance of its table or an unavailable replacement; trying again later")
	race.await(t, "the retirement to be deferred", func() bool { return withoutTheBuildJob.loggedLine(deferred) })
	requireTheOlderKeys("before a build,", false)
	withoutTheBuildJob.Terminate(t)
	withoutTheBuildJob.WaitExit(t, "SIGTERM")

	builds := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	waitReadyz(t, builds)
	pid := waitForBuild(t, rig.database, smallRepeatKey)
	requireBuiltByTheJob(t, rig.database, pid)
	requireNoWriteWaitsForTheBuild(t, rig.database, pid)
	if _, err := rig.database.Pool.Exec(testwait.Context(t), `select pg_cancel_backend($1)`, pid); err != nil {
		t.Fatalf("cancel the build: %v", err)
	}
	testwait.Eventually(t, "the cancelled build to end", func() bool { return !slices.Contains(buildsOf(t, rig.database, smallRepeatKey), pid) })
	requireTheOlderKeys("after the cancelled build,", true)

	looks, pid := 0, waitForBuild(t, rig.database, smallRepeatKey)
	for ; slices.Contains(buildsOf(t, rig.database, smallRepeatKey), pid); looks++ {
		requireNoWriteWaitsForTheBuild(t, rig.database, pid)
	}
	t.Logf("%d looks at the second build", looks)
	awaitValidIndex(t, rig.database, smallRepeatKey)
	race.awaitRounds(t, withAllThree, events)
	builds.Terminate(t)
	builds.WaitExit(t, "SIGTERM")

	letTheDropsEnd := holdTheDropsBack(t, rig.database)
	drops := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	waitReadyz(t, drops)
	race.awaitRounds(t, duringTheDrops, events)
	letTheDropsEnd()
	race.awaitRounds(t, withTheSmallKeyAlone, events)
	race.await(t, fmt.Sprintf("%d writes", *repeatKeyWrites), func() bool { return race.writes >= *repeatKeyWrites })
	race.end(t)

	var stored, distinct int
	if err := rig.database.Pool.QueryRow(testwait.Context(t), `
		select count(*), count(distinct (from_kind, from_id, kind, to_kind, to_id, source_event, asserted))
		from graph_tuples where source_event >= $1`, repeatKeyFirstEvent).Scan(&stored, &distinct); err != nil {
		t.Fatalf("count the stored facts: %v", err)
	}
	if stored != race.facts || distinct != race.facts {
		t.Errorf("graph_tuples holds %d rows of %d facts, want one row for each of the %d facts stated", stored, distinct, race.facts)
	}
}
