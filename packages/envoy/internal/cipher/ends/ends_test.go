package ends_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const (
	link    = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	podUID  = "0f7c1c0e-1111-4222-8333-444455556666"
	account = "example-machine@example-project.iam.gserviceaccount.com"
	by      = "system:serviceaccount:envoy-operator:envoy-operator"
	part    = "hub"
)

func fixture(t *testing.T) ends.Store {
	t.Helper()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	pool, err := testpool.NewPool(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return ends.Store{Pool: pool, Schema: parsed.Query().Get("search_path")}
}

func exec(t *testing.T, s ends.Store, sql string, args ...any) {
	t.Helper()
	_, err := s.Pool.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

func value[T any](t *testing.T, s ends.Store, sql string, args ...any) T {
	t.Helper()
	var got T
	require.NoError(t, s.Pool.QueryRow(t.Context(), sql, args...).Scan(&got))
	return got
}

func write(t *testing.T, s ends.Store, kind, record string) int64 {
	t.Helper()
	var number int64
	require.NoError(t, logindb.InTx(t.Context(), s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) (bool, error) {
		var err error
		number, err = s.Write(t.Context(), tx, kind, record, "a test")
		return true, err
	}))
	return number
}

func open(t *testing.T, s ends.Store) []ends.Row {
	t.Helper()
	rows, _, err := s.Open(testwait.Context(t))
	require.NoError(t, err)
	return rows
}

func numbers(rows []ends.Row) []int64 {
	var all []int64
	for _, row := range rows {
		all = append(all, row.Number)
	}
	return all
}

func foundAgo(t *testing.T, s ends.Store, number int64, ago time.Duration) {
	t.Helper()
	exec(t, s, `update nats_cuts set found_at = clock_timestamp() - $2::interval where number = $1`, number, ago)
}

func TestARowStandsOnlyWithTheTransactionThatEndsItsRecord(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	undone := errors.New("the end is undone")
	require.ErrorIs(t, logindb.InTx(t.Context(), s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) (bool, error) {
		if _, err := s.Write(t.Context(), tx, "path", link, "a test"); err != nil {
			return false, err
		}
		return true, undone
	}), undone)
	require.Empty(t, open(t, s))

	number := write(t, s, "path", link)
	rows := open(t, s)
	require.Len(t, rows, 1)
	require.Equal(t, ends.Row{Number: number, Kind: "path", Record: link, Cause: "a test", Age: rows[0].Age}, rows[0])
}

func TestManyEndsGetARowEach(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	want := []ends.End{{Kind: "token", Record: "one", Cause: "first"}, {Kind: "token", Record: "one", Cause: "first"}, {Kind: "path", Record: link, Cause: "second"}}
	for _, commit := range []bool{false, true} {
		require.NoError(t, logindb.InTx(t.Context(), s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) (bool, error) {
			return commit, s.WriteAll(t.Context(), tx, want)
		}))
		rows := open(t, s)
		if !commit {
			require.Empty(t, rows, "rows of ends that were rolled back")
			continue
		}
		var got []ends.End
		for _, row := range rows {
			got = append(got, ends.End{Kind: row.Kind, Record: row.Record, Cause: row.Cause})
		}
		require.ElementsMatch(t, want, got)
	}
}

func TestTheAgeOfARowCountsFromTheFirstLookThatFoundIt(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	number := write(t, s, "path", link)
	testwait.Pause(200 * time.Millisecond)
	before := value[time.Time](t, s, `select clock_timestamp()`)
	first := open(t, s)
	require.Len(t, first, 1)
	found := value[time.Time](t, s, `select found_at from nats_cuts`)
	require.False(t, found.Before(before), "the row was found at %s, before the look began at %s", found, before)
	require.GreaterOrEqual(t, first[0].Age, time.Duration(0))

	foundAgo(t, s, number, 3*time.Second)
	found = value[time.Time](t, s, `select found_at from nats_cuts`)
	again := open(t, s)
	require.Len(t, again, 1)
	require.GreaterOrEqual(t, again[0].Age, 3*time.Second)
	require.Less(t, again[0].Age, time.Minute)
	require.True(t, found.Equal(value[time.Time](t, s, `select found_at from nats_cuts`)), "a second look found the row anew")
}

const backlog = 45_000

func writeBacklog(t *testing.T, s ends.Store) {
	t.Helper()
	exec(t, s, `insert into nats_cuts (kind, record, cause) select 'path', number::text, 'a test' from generate_series(1, $1::int) number`, backlog)
}

func TestAFreshEndIsFoundBeforeABacklog(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	writeBacklog(t, s)
	fresh := write(t, s, "pod", podUID)
	found := numbers(open(t, s))
	require.Contains(t, found, fresh)
	require.Less(t, len(found), backlog, "one look found the whole backlog")
	for len(found) <= backlog {
		exec(t, s, `create table before as select number, found_at from nats_cuts where found_at is not null`)
		next := numbers(open(t, s))
		require.Greater(t, len(next), len(found), "a look found nothing of the backlog")
		require.Zero(t, value[int](t, s, `select count(*) from before join nats_cuts cut using (number) where cut.found_at is distinct from before.found_at`), "a look found a row anew")
		exec(t, s, `drop table before`)
		found = next
	}
	require.Len(t, found, backlog+1)
}

func TestWhatALookHasClosedStaysClosed(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	writeBacklog(t, s)
	exec(t, s, `update nats_cuts set found_at = clock_timestamp()`)
	all := numbers(open(t, s))
	require.Len(t, all, backlog)
	holder, err := s.Pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = holder.Rollback(context.Background()) }()
	_, err = holder.Exec(t.Context(), `select from nats_cuts where number = $1 for update`, all[0])
	require.NoError(t, err)
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	finished := make(chan error, 1)
	go func() { finished <- s.Finish(ctx, all) }()
	storetest.AwaitLockWaiters(t, s.Pool, holder, 1)
	end()
	require.ErrorIs(t, testwait.Receive(t, "the look that ran out of time", finished), context.Canceled)
	isFinished := func(number int64) bool {
		t.Helper()
		return value[bool](t, s, `select finished_at is not null from nats_cuts where number = $1`, number)
	}
	require.True(t, isFinished(all[backlog-1]), "what the look closed before its time was over")
	require.False(t, isFinished(all[0]), "the row that somebody held")
	require.NoError(t, holder.Rollback(t.Context()))
	require.NoError(t, s.Finish(t.Context(), all))
	require.Empty(t, open(t, s))
}

func TestTwoProcessesFindARowOnce(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	number := write(t, s, "path", link)
	faster, err := s.Pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = faster.Rollback(context.Background()) }()
	_, err = faster.Exec(t.Context(), `update nats_cuts set found_at = clock_timestamp() - interval '4 seconds' where number = $1`, number)
	require.NoError(t, err)
	type answer struct {
		rows []ends.Row
		err  error
	}
	looked := make(chan answer, 1)
	go func() {
		rows, _, err := s.Open(testwait.Context(t))
		looked <- answer{rows, err}
	}()
	storetest.AwaitLockWaiters(t, s.Pool, faster, 1)
	require.NoError(t, faster.Commit(t.Context()))
	got := testwait.Receive(t, "the slower process to read the row", looked)
	require.NoError(t, got.err)
	require.Len(t, got.rows, 1)
	require.GreaterOrEqual(t, got.rows[0].Age, 4*time.Second, "the slower process found the row a second time")
}

func TestASecondEndOfOneRecordIsARowOfItsOwn(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	first := write(t, s, "service", account)
	foundAgo(t, s, first, 3*time.Second)
	second := write(t, s, "service", account)
	rows := open(t, s)
	require.Equal(t, []int64{first, second}, numbers(rows))
	require.GreaterOrEqual(t, rows[0].Age, 3*time.Second)
	require.Less(t, rows[1].Age, rows[0].Age)
}

func TestAFinishedRowIsReadNoMore(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	first, second := write(t, s, "path", link), write(t, s, "pod", podUID)
	isFinished := func(number int64) bool {
		t.Helper()
		return value[bool](t, s, `select finished_at is not null from nats_cuts where number = $1`, number)
	}
	open(t, s)
	require.False(t, isFinished(first))
	require.NoError(t, s.Finish(t.Context(), []int64{first}))
	require.Equal(t, []int64{second}, numbers(open(t, s)))
	require.True(t, isFinished(first))
	require.False(t, isFinished(second))

	finished := value[time.Time](t, s, `select finished_at from nats_cuts where number = $1`, first)
	require.NoError(t, s.Finish(t.Context(), []int64{first}))
	require.True(t, finished.Equal(value[time.Time](t, s, `select finished_at from nats_cuts where number = $1`, first)), "a row was finished twice")
}

func TestARowStaysOpenUntilALookFinishesItHoweverLongThatTakes(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	number := write(t, s, "path", link)
	for _, ago := range []time.Duration{15 * time.Minute, 30 * 24 * time.Hour} {
		foundAgo(t, s, number, ago)
		rows := open(t, s)
		require.Equal(t, []int64{number}, numbers(rows), "the rows that are open %s after the find", ago)
		require.GreaterOrEqual(t, rows[0].Age, ago)
	}
	require.NoError(t, s.Finish(t.Context(), []int64{number}))
	require.Empty(t, open(t, s))
}

func TestAnAnswerFinishesNothingWhileOtherServersLetLoginsIn(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	s.OtherServers = true
	var ended []int64
	for _, kind := range []string{"path", "token", "pod", "service"} {
		ended = append(ended, write(t, s, kind, "example"))
	}
	asked := write(t, s, "path", link)
	open(t, s)
	require.NoError(t, s.Finish(t.Context(), ended))
	unfinished := func(numbers []int64) int {
		t.Helper()
		return value[int](t, s, `select count(*) from nats_cuts where number = any($1) and finished_at is null`, numbers)
	}
	for _, ago := range []time.Duration{0, 16*time.Minute - 10*time.Second} {
		for _, number := range append(ended, asked) {
			foundAgo(t, s, number, ago)
		}
		require.Equal(t, []int64{asked}, numbers(open(t, s)), "the rows that a look asks about %s after the find", ago)
		require.Equal(t, len(ended), unfinished(ended), "the answered rows that are not finished %s after the find", ago)
	}
	alone := s
	alone.OtherServers = false
	again := open(t, alone)
	require.Equal(t, append(ended, asked), numbers(again), "the rows that a look asks about once no other servers let logins in")
	for _, row := range again {
		require.Equal(t, row.Number != asked, row.Answered, "whether the row of a %s is answered", row.Kind)
	}

	for _, number := range append(ended, asked) {
		foundAgo(t, s, number, 16*time.Minute)
	}
	require.Equal(t, []int64{asked}, numbers(open(t, s)), "the rows that a look asks about once the time is over")
	require.Zero(t, unfinished(ended), "the answered rows that are not finished once their time is over")
	require.Equal(t, 1, unfinished([]int64{asked}), "the row that no server has answered is finished")
	require.NoError(t, s.Finish(t.Context(), []int64{asked}))
	require.Empty(t, open(t, s))
	require.Zero(t, unfinished([]int64{asked}), "a row that is answered late is not finished")
}

func TestALargeBacklogOfAnswersIsFinishedOverSeveralLooks(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	s.OtherServers = true
	writeBacklog(t, s)
	exec(t, s, `update nats_cuts set found_at = clock_timestamp() - interval '16 minutes', answered_at = clock_timestamp()`)
	for left := backlog; left > 0; {
		require.Empty(t, open(t, s))
		now := value[int](t, s, `select count(*) from nats_cuts where finished_at is null`)
		require.Less(t, now, left, "a look finished none of the answered rows")
		require.True(t, left < backlog || now > 0, "one look finished the whole backlog")
		left = now
	}
}

func TestTheSweepDeletesOnlyTokensAndPathsADayAfterTheyFinished(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	kept := map[string]bool{}
	for _, kind := range []string{"token", "path", "credential", "signin", "binding", "registration", "person", "service", "pod"} {
		goes := kind == "token" || kind == "path"
		for when, finishedAgo := range map[string]time.Duration{"a-day": 24*time.Hour + time.Minute, "months": 90 * 24 * time.Hour} {
			record := kind + "-" + when
			exec(t, s, `update nats_cuts set found_at = clock_timestamp() - $2::interval, finished_at = clock_timestamp() - $2::interval where number = $1`,
				write(t, s, kind, record), finishedAgo)
			kept[record] = !goes
		}
		recent := kind + "-recent"
		exec(t, s, `update nats_cuts set found_at = clock_timestamp(), finished_at = clock_timestamp() - interval '23 hours' where number = $1`, write(t, s, kind, recent))
		foundAgo(t, s, write(t, s, kind, kind+"-open"), 90*24*time.Hour)
		kept[recent], kept[kind+"-open"] = true, true
	}
	require.NoError(t, s.Sweep(t.Context()))
	left := value[[]string](t, s, `select coalesce(array_agg(record), '{}') from nats_cuts`)
	for record, stays := range kept {
		require.Equal(t, stays, slices.Contains(left, record), "%s stays after the sweep", record)
	}
}

func TestAnEndedPodIsRefusedForEverAndAnAccountUntilItHasANewerToken(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	refused := func(pod, account string, issued time.Time) bool {
		t.Helper()
		ended, err := s.IsEnded(t.Context(), pod, account, issued)
		require.NoError(t, err)
		return ended
	}
	const otherPod, otherAccount = "0f7c1c0e-1111-4222-8333-777788889999", "example-other@example-project.iam.gserviceaccount.com"
	require.False(t, refused(podUID, account, time.Now()))

	pod, err := s.EndPod(t.Context(), podUID, "its token leaked", by)
	require.NoError(t, err)
	require.True(t, refused(podUID, "system:serviceaccount:example-ns:example-reader", pod.At.Add(48*time.Hour)))
	require.False(t, refused(otherPod, "system:serviceaccount:example-ns:example-reader", pod.At.Add(-time.Hour)))
	require.False(t, refused("", podUID, pod.At.Add(-time.Hour)), "a pod's end refuses an account of that name")

	first, err := s.EndAccount(t.Context(), account, "its key leaked", by)
	require.NoError(t, err)
	require.True(t, refused("", account, first.At.Add(-time.Second)))
	require.True(t, refused("", account, first.At))
	require.False(t, refused("", account, first.At.Add(time.Microsecond)))
	require.False(t, refused("", otherAccount, first.At.Add(-time.Second)))

	second, err := s.EndAccount(t.Context(), account, "again", by)
	require.NoError(t, err)
	require.True(t, second.At.After(first.At))
	require.True(t, refused("", account, second.At), "the second end refuses no token from between the two")

	again, err := s.EndPod(t.Context(), podUID, "again", by)
	require.NoError(t, err)
	require.True(t, again.At.Equal(pod.At), "a pod's second end moved the time of its first one")

	rows := open(t, s)
	require.Equal(t, []int64{pod.Number, first.Number, second.Number, again.Number}, numbers(rows))
	for i, want := range [][2]string{{"pod", podUID}, {"service", account}, {"service", account}, {"pod", podUID}} {
		require.Equal(t, want, [2]string{rows[i].Kind, rows[i].Record})
	}
	require.Equal(t, fmt.Sprintf(`(pod,%s,"its token leaked",%s)`, podUID, by),
		value[string](t, s, `select (kind, record, reason, ended_by)::text from nats_ended where kind = 'pod'`))
}

func TestAnEndAndItsRowAreStoredTogetherOrNotAtAll(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	exec(t, s, `alter table nats_cuts add constraint no_row check (cause = 'a test')`)
	_, err := s.EndPod(t.Context(), podUID, "example", by)
	require.Error(t, err)
	_, err = s.EndAccount(t.Context(), account, "example", by)
	require.Error(t, err)
	require.Zero(t, value[int](t, s, `select count(*) from nats_ended`), "an end without the row that cuts its connections")
}

func TestASignInWaitsForOneAnswerToAskWhetherItsPodHasEnded(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	conn, err := s.Pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	require.NoError(t, s.PrepareIsEnded(t.Context(), conn.Conn()))
	var prepared int
	require.NoError(t, conn.QueryRow(t.Context(), `select count(*) from pg_prepared_statements where statement like '%nats_ended%'`, pgx.QueryExecModeSimpleProtocol).Scan(&prepared))
	require.Equal(t, 1, prepared)
}

type door struct {
	answers atomic.Int64
	next    atomic.Pointer[heldAnswer]
}

type heldAnswer struct{ there, goOn chan struct{} }

func (d *door) holdNext() *heldAnswer {
	held := &heldAnswer{there: make(chan struct{}), goOn: make(chan struct{})}
	d.next.Store(held)
	return held
}

func (d *door) pass(ctx context.Context, client, server net.Conn) {
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	answer := make([]byte, 64<<10)
	for {
		length, err := server.Read(answer)
		if err != nil {
			return
		}
		d.answers.Add(1)
		if held := d.next.Swap(nil); held != nil {
			close(held.there)
			select {
			case <-held.goOn:
			case <-ctx.Done():
				return
			}
		}
		if _, err := client.Write(answer[:length]); err != nil {
			return
		}
	}
}

func behindADoor(t *testing.T) (direct, behind ends.Store, d *door) {
	t.Helper()
	d = &door{}
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	address, _ := storetest.Relay(t, dsn, "disable", d.pass)
	schema := parsed.Query().Get("search_path")
	stores := make([]ends.Store, 2)
	for i, at := range []string{dsn, address} {
		config, err := pgxpool.ParseConfig(at)
		require.NoError(t, err)
		config.MaxConns = 3
		config.AfterConnect = ends.Store{Schema: schema}.PrepareIsEnded
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		stores[i] = ends.Store{Pool: pool, Schema: schema}
	}
	return stores[0], stores[1], d
}

type isEnded func(ctx context.Context, pod, account string, issued time.Time) (bool, error)

func (ask isEnded) inBackground(t *testing.T, pod, account string, issued time.Time) <-chan bool {
	t.Helper()
	ctx, answer := testwait.Context(t), make(chan bool, 1)
	go func() {
		ended, err := ask(ctx, pod, account, issued)
		if err != nil {
			t.Errorf("whether the pod %q or the account %q has ended: %v", pod, account, err)
		}
		answer <- ended
	}()
	return answer
}

func TestLoginsThatShareAReadEachGetTheirOwnAnswerOfAReadThatBeganAfterThem(t *testing.T) {
	t.Parallel()
	direct, behind, d := behindADoor(t)
	ask := isEnded(behind.IsEndedTogether(1))
	_, err := ask(t.Context(), podUID, account, time.Now())
	require.NoError(t, err)

	held := d.holdNext()
	before := ask.inBackground(t, podUID, account, time.Now())
	testwait.Receive(t, "the answer to the first login to reach the door", held.there)
	pod, err := direct.EndPod(t.Context(), podUID, "its token leaked", by)
	require.NoError(t, err)
	end, err := direct.EndAccount(t.Context(), account, "its key leaked", by)
	require.NoError(t, err)
	reads := d.answers.Load()
	type login struct {
		pod, account string
		issued       time.Time
		ended        bool
	}
	const otherPod, otherAccount = "0f7c1c0e-1111-4222-8333-777788889999", "example-other@example-project.iam.gserviceaccount.com"
	logins := []login{
		{podUID, otherAccount, pod.At.Add(time.Hour), true},
		{otherPod, otherAccount, pod.At.Add(-time.Hour), false},
		{"", account, end.At, true},
		{"", account, end.At.Add(time.Microsecond), false},
		{account, podUID, end.At.Add(-time.Hour), false},
		{podUID, account, end.At.Add(-time.Hour), true},
	}
	var answers []<-chan bool
	for _, one := range logins {
		answers = append(answers, ask.inBackground(t, one.pod, one.account, one.issued))
	}
	testwait.Quiet(t, "the answers to the logins while the read before them is under way", answers[0], 100*time.Millisecond, "that none goes out has no other sign")
	close(held.goOn)
	require.False(t, testwait.Receive(t, "the answer to the login from before the end", before))
	for i, one := range logins {
		require.Equal(t, one.ended, testwait.Receive(t, "the answer to a login from after the end", answers[i]), "login %d: %+v", i, one)
	}
	require.Less(t, d.answers.Load()-reads, int64(len(logins)), "the reads for %d logins that waited at the same moment", len(logins))
}

func TestALoginFindsItsPodAndItsAccountByTheirKeysAfterTheTableFilled(t *testing.T) {
	t.Parallel()
	for _, few := range []int{0, 1, 20} {
		t.Run(fmt.Sprintf("plan-kept-from-%d-ends", few), func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			config := s.Pool.Config()
			config.MaxConns = 1
			config.ConnConfig.RuntimeParams["enable_seqscan"], config.ConnConfig.RuntimeParams["plan_cache_mode"] = "off", "force_generic_plan"
			config.AfterConnect = s.PrepareIsEnded
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			fill := func(prefix string, count int) {
				t.Helper()
				exec(t, s, `insert into nats_ended (kind, record, ended_at, reason, ended_by)
					select kind, $1::text || i, now(), 'example', $3 from generate_series(1, $2::int) i, unnest('{pod,service}'::text[]) kind`, prefix, count, by)
			}
			ask := func(record string) {
				t.Helper()
				_, err := ends.Store{Pool: pool, Schema: s.Schema}.IsEnded(t.Context(), "unknown", record, time.Now())
				require.NoError(t, err)
			}
			read := func() (rows int) {
				t.Helper()
				_, err := pool.Exec(t.Context(), `select pg_stat_force_next_flush()`)
				require.NoError(t, err)
				return value[int](t, s, `select (select seq_tup_read from pg_stat_user_tables where schemaname = $1 and relname = 'nats_ended')
					+ (select sum(idx_tup_read) from pg_stat_user_indexes where schemaname = $1 and relname = 'nats_ended')`, s.Schema)
			}
			exec(t, s, `alter table nats_ended set (autovacuum_enabled = false)`)
			fill("few-", few)
			exec(t, s, `analyze nats_ended`)
			ask("few-1")
			fill("many-", 20000)
			before := read()
			ask("many-10000")
			require.LessOrEqual(t, read()-before, 2, "the rows that a login reads of 40000")
		})
	}
}

func TestEachProcessReadsWhenAnyOfThemLastLooked(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	at, since, err := s.LastLook(t.Context(), part)
	require.NoError(t, err)
	require.Zero(t, at)
	require.Zero(t, since)

	before := value[time.Time](t, s, `select clock_timestamp()`)
	require.NoError(t, s.Looked(t.Context(), part))
	at, since, err = s.LastLook(t.Context(), part)
	require.NoError(t, err)
	require.False(t, at.Before(before))
	require.Less(t, since, time.Minute)

	exec(t, s, `update nats_cut_looks set done_at = done_at - interval '5 minutes'`)
	_, since, err = s.LastLook(t.Context(), part)
	require.NoError(t, err)
	require.GreaterOrEqual(t, since, 5*time.Minute)
	require.NoError(t, s.Looked(t.Context(), part))
	_, since, err = s.LastLook(t.Context(), part)
	require.NoError(t, err)
	require.Less(t, since, time.Minute)
}
