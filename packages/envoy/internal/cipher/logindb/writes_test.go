package logindb_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type signingIn struct {
	login  *logindb.Database
	writer *pgxpool.Pool
	writes *logindb.Writes
	paths  sessionpath.Store
	lists  sessionlist.Store
}

func signingInTogether(t *testing.T) signingIn {
	t.Helper()
	address := storetest.URL(t)
	return signingInAt(t, address, address)
}

func signingInAt(t *testing.T, address, writersAddress string) signingIn {
	t.Helper()
	login := open(t, address)
	writer, err := open(t, writersAddress).OpenPool("the writes", 1, func(ctx context.Context, conn *pgx.Conn) error {
		if err := logindb.PrepareWrites(ctx, conn); err != nil {
			return err
		}
		if err := (sessionpath.Store{Schema: login.Schema}).PrepareAdmit(ctx, conn); err != nil {
			return err
		}
		return sessionlist.Store{Schema: login.Schema}.PrepareHold(ctx, conn)
	})
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	writes := logindb.NewWrites(writer)
	return signingIn{
		login: login, writer: writer, writes: writes,
		paths: sessionpath.Store{Pool: login.Pool, Schema: login.Schema, PoolReadsByKey: true, Writes: writes},
		lists: sessionlist.Store{Pool: login.Pool, Schema: login.Schema, Writes: writes},
	}
}

func row(into ...any) func(pgx.BatchResults) error {
	return func(results pgx.BatchResults) error { return results.QueryRow().Scan(into...) }
}

func (s signingIn) firstPath(ctx context.Context, session string) error {
	admitted, refused, err := s.paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: session})
	if err == nil && (refused != nil || admitted.Path != sessionpath.Legacy) {
		err = fmt.Errorf("%s: admitted %+v, refused %+v", session, admitted, refused)
	}
	return err
}

func (s signingIn) list(ctx context.Context, session string) error {
	id, differs, err := s.lists.Hold(ctx, session, sessionlist.List{Access: "person", Projects: []string{"ACME"}, Identity: "person:example-owner"}, time.Minute)
	if err == nil && id == "" {
		err = fmt.Errorf("%s: its list differs in %q", session, differs)
	}
	return err
}

func (s signingIn) exec(t *testing.T, statement string) {
	t.Helper()
	_, err := s.login.Pool.Exec(testwait.Context(t), statement)
	require.NoError(t, err)
}

func read[T any](t *testing.T, s signingIn, statement string) (value T) {
	t.Helper()
	require.NoError(t, s.login.Pool.QueryRow(testwait.Context(t), statement).Scan(&value))
	return value
}

func (s signingIn) transactions(t *testing.T) int {
	t.Helper()
	return read[int](t, s, `select count(distinct xmin::text) from
		(select xmin from session_paths union all select xmin from session_lists) written`)
}

func (s signingIn) rows(t *testing.T) (count, transactions int) {
	t.Helper()
	return read[int](t, s, `select count(*) from example_rows`), read[int](t, s, `select count(distinct xmin::text) from example_rows`)
}

func (s signingIn) listed(t *testing.T) []string {
	t.Helper()
	return read[[]string](t, s, `select coalesce(array_agg(session order by session), '{}') from session_lists`)
}

type loginAsked struct {
	session string
	ask     func(ctx context.Context, session string) error
	ctx     context.Context
}

type answer struct {
	session string
	err     error
}

func (s signingIn) withLists(t *testing.T, sessions ...string) (all []loginAsked) {
	for _, session := range sessions {
		all = append(all, loginAsked{session, s.list, testwait.Context(t)})
	}
	return all
}

func (s signingIn) withRows(t *testing.T, sessions ...string) (all []loginAsked) {
	t.Helper()
	write := func(ctx context.Context, session string) error {
		var answered string
		return logindb.Write{
			Table: "example_rows", Session: session, Args: []any{session}, Read: row(&answered),
			SQL: `insert into example_rows values ($1) on conflict (session) do update set session = excluded.session returning repeat('x', 100)`,
		}.Send(ctx, s.login.Pool, s.writes)
	}
	for _, session := range sessions {
		all = append(all, loginAsked{session, write, testwait.Context(t)})
	}
	return all
}

func (s signingIn) waitTogether(t *testing.T, all []loginAsked) (answers chan answer, goOut func()) {
	t.Helper()
	busy, err := s.writer.Acquire(testwait.Context(t))
	require.NoError(t, err)
	t.Cleanup(busy.Release)
	answers = make(chan answer, len(all))
	for n, one := range all {
		go func() { answers <- answer{one.session, one.ask(one.ctx, one.session)} }()
		testwait.Eventually(t, one.session+" to wait for the connection", func() bool { return s.writes.Waiting() == n+1 })
	}
	return answers, busy.Release
}

func (s signingIn) goOutTogether(t *testing.T, all []loginAsked) chan answer {
	t.Helper()
	answers, goOut := s.waitTogether(t, all)
	goOut()
	return answers
}

func requireIn(t *testing.T, answers <-chan answer, count int) {
	t.Helper()
	for range count {
		got := testwait.Receive(t, "a sign-in's answer", answers)
		require.NoError(t, got.err, got.session)
	}
}

const whileTheGateIsShut = `create function example_waits() returns trigger language plpgsql as $$
	begin
		while not pg_try_advisory_xact_lock_shared(1) loop perform pg_sleep(0.005); end loop;
		return null;
	end $$;`

func (s signingIn) shutTheGate(t *testing.T) (open func()) {
	t.Helper()
	gate := connectTo(t, s.login)
	_, err := gate.Exec(testwait.Context(t), `select pg_advisory_lock(1)`)
	require.NoError(t, err)
	return sync.OnceFunc(func() {
		_, err := gate.Exec(testwait.Context(t), `select pg_advisory_unlock(1)`)
		require.NoError(t, err)
	})
}

func connectTo(t *testing.T, login *logindb.Database) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(testwait.Context(t), login.Pool.Config().ConnConfig)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func (s signingIn) holdTheCommitOf(t *testing.T, session string) (open func()) {
	t.Helper()
	s.exec(t, whileTheGateIsShut+fmt.Sprintf(`create table example_rows (session text primary key);
		create constraint trigger example_waits after insert or update on example_rows
		deferrable initially deferred for each row when (new.session = '%s') execute function example_waits()`, session))
	return s.shutTheGate(t)
}

func (s signingIn) awaitWhoWaitsAtTheGate(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "a transaction to wait at the gate", func() bool {
		return read[bool](t, s, `select exists(select from pg_stat_activity where datname = current_database() and wait_event = 'PgSleep')`)
	})
}

func TestTheSignInsThatWaitAtTheSameMomentShareOneCommit(t *testing.T) {
	t.Parallel()
	const each = 20
	s := signingInTogether(t)
	var all []loginAsked
	for n := range each {
		all = append(all, loginAsked{fmt.Sprintf("ses_path_%d", n), s.firstPath, testwait.Context(t)})
		all = append(all, loginAsked{fmt.Sprintf("ses_list_%d", n), s.list, testwait.Context(t)})
	}
	requireIn(t, s.goOutTogether(t, all), 2*each)
	require.Equal(t, 1, s.transactions(t), "the transactions that wrote the rows of %d sign-ins", 2*each)

	require.NoError(t, s.list(testwait.Context(t), "ses_alone"))
	require.Equal(t, 2, s.transactions(t), "the transactions after one more sign-in, which goes out at once")
}

func TestNoSignInIsAnsweredBeforeItsBatchIsCommitted(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	const rowsThatOverflowTheServersBuffer = 200
	var sessions []string
	for n := range rowsThatOverflowTheServersBuffer {
		sessions = append(sessions, fmt.Sprintf("ses_%03d", n))
	}
	open := s.holdTheCommitOf(t, "ses_000")
	answers := s.goOutTogether(t, s.withRows(t, sessions...))
	s.awaitWhoWaitsAtTheGate(t)
	testwait.Quiet(t, "the answers to the sign-ins", answers, 200*time.Millisecond, "an answer that comes too early has no other sign, and the database's commit is outside of the process")
	stored, _ := s.rows(t)
	require.Zero(t, stored, "the rows that others see while the commit waits")
	open()
	requireIn(t, answers, rowsThatOverflowTheServersBuffer)
	stored, transactions := s.rows(t)
	require.Equal(t, rowsThatOverflowTheServersBuffer, stored)
	require.Equal(t, 1, transactions, "the transactions that wrote the rows")
}

func TestAStatementThatTheDatabaseRefusesKeepsNobodyElseOut(t *testing.T) {
	t.Parallel()
	for name, trigger := range map[string]string{
		"at-the-statement": `create trigger example_refuses after insert on session_lists for each row`,
		"at-the-commit":    `create constraint trigger example_refuses after insert on session_lists deferrable initially deferred for each row`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := signingInTogether(t)
			s.exec(t, `create function example_refuses() returns trigger language plpgsql as $$ begin raise exception 'example refusal'; end $$;`+
				trigger+` when (new.session = 'ses_bad') execute function example_refuses()`)
			var others []string
			for n := range 40 {
				others = append(others, fmt.Sprintf("ses_%02d", n))
			}
			answers := s.goOutTogether(t, s.withLists(t, slices.Insert(slices.Clone(others), 20, "ses_bad")...))
			for range len(others) + 1 {
				got := testwait.Receive(t, "a sign-in's answer", answers)
				if got.session == "ses_bad" {
					require.ErrorContains(t, got.err, "example refusal")
				} else {
					require.NoError(t, got.err, got.session)
				}
			}
			require.Equal(t, others, s.listed(t))
		})
	}
}

type whenItAsks func(ctx context.Context) error

func (asks whenItAsks) Ask(ctx context.Context) (context.Context, context.CancelFunc, error) {
	return ctx, func() {}, asks(ctx)
}

func (whenItAsks) Wait(ctx context.Context) (context.Context, context.CancelFunc, error) {
	return ctx, func() {}, nil
}

func TestAListOfABatchThatFailedCountsAsNone(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	s.exec(t, `create function example_refuses() returns trigger language plpgsql as $$ begin raise exception 'example refusal'; end $$;
		create constraint trigger example_refuses after insert on session_lists deferrable initially deferred for each row
			when (new.session = 'ses_bad') execute function example_refuses()`)
	all := s.withLists(t, "ses_a", "ses_bad")
	var id string
	var differs []string
	all[0].ask = func(ctx context.Context, session string) (err error) {
		id, differs, err = s.lists.Hold(ctx, session, sessionlist.List{Access: "person", Projects: []string{"PRIV"}, Identity: "person:example-owner"}, time.Minute)
		return err
	}
	all[0].ctx = logindb.WithPlace(all[0].ctx, whenItAsks(func(ctx context.Context) error {
		return s.list(logindb.WithPlace(ctx, whenItAsks(func(context.Context) error { return nil })), "ses_a")
	}))
	answers := s.goOutTogether(t, all)
	for range all {
		if got := testwait.Receive(t, "a sign-in's answer", answers); got.session == "ses_a" {
			require.NoError(t, got.err)
		}
	}
	require.Empty(t, id, "the id of a list that the failed batch did not store, while another list is held")
	require.Equal(t, []string{sessionlist.DiffersInProjects}, differs)
}

func TestASignInWhoseTimeIsOverLeavesTheQueue(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	all := s.withLists(t, "ses_a", "ses_late", "ses_c")
	ctx, end := context.WithCancel(all[1].ctx)
	defer end()
	all[1].ctx = ctx
	answers, goOut := s.waitTogether(t, all)
	end()
	late := testwait.Receive(t, "the answer to the sign-in whose time is over", answers)
	require.Equal(t, "ses_late", late.session)
	require.ErrorIs(t, late.err, context.Canceled)
	goOut()
	requireIn(t, answers, 2)
	require.Equal(t, []string{"ses_a", "ses_c"}, s.listed(t))
	require.Equal(t, 1, s.transactions(t), "the transactions that wrote the lists of the others")
}

func TestASignInWhoseTimeIsOverLeavesItsBatchToTheOthers(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	open := s.holdTheCommitOf(t, "ses_a")
	all := s.withRows(t, "ses_a", "ses_late", "ses_c")
	ctx, end := context.WithCancel(all[1].ctx)
	defer end()
	all[1].ctx = ctx
	answers := s.goOutTogether(t, all)
	s.awaitWhoWaitsAtTheGate(t)
	end()
	late := testwait.Receive(t, "the answer to the sign-in whose time is over", answers)
	require.Equal(t, "ses_late", late.session)
	require.ErrorIs(t, late.err, context.Canceled)
	open()
	requireIn(t, answers, 2)
	stored, transactions := s.rows(t)
	require.Equal(t, []int{3, 1}, []int{stored, transactions}, "the rows of the batch, and the transactions that wrote them")
}

func TestABatchThatNobodyWaitsForHoldsUpNobody(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	s.holdTheCommitOf(t, "ses_a")
	all := s.withRows(t, "ses_a", "ses_b")
	ctx, end := context.WithCancel(all[0].ctx)
	defer end()
	all[0].ctx, all[1].ctx = ctx, ctx
	answers := s.goOutTogether(t, all)
	s.awaitWhoWaitsAtTheGate(t)
	end()
	for range 2 {
		require.ErrorIs(t, testwait.Receive(t, "the answer to a sign-in whose time is over", answers).err, context.Canceled)
	}
	next := s.withRows(t, "ses_next")[0]
	require.NoError(t, next.ask(next.ctx, next.session), "a sign-in while the commit before it still waits")
}

func TestARowThatIsLockedKeepsNobodyElseOut(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	require.NoError(t, s.list(testwait.Context(t), "ses_locked"))
	locked := connectTo(t, s.login)
	_, err := locked.Exec(testwait.Context(t), `begin; select from session_lists where session = 'ses_locked' for update`)
	require.NoError(t, err)
	answers := s.goOutTogether(t, s.withLists(t, "ses_a", "ses_locked", "ses_z"))
	requireIn(t, answers, 2)
	require.Empty(t, answers, "the answers while the row is locked")
	_, err = locked.Exec(testwait.Context(t), `rollback`)
	require.NoError(t, err)
	requireIn(t, answers, 1)
}

func TestTheBatchesOfTwoCopiesLockTheirRowsInOneOrder(t *testing.T) {
	t.Parallel()
	address := storetest.URL(t)
	s, other := signingInAt(t, address, address), signingInAt(t, address, address)
	s.exec(t, `create table example_order (n bigint generated always as identity, written text);
		create function example_notes() returns trigger language plpgsql as $$ begin
			insert into example_order (written) values (tg_table_name || ' ' || new.session);
			return null;
		end $$;
		create trigger example_notes after insert or update on session_paths for each row execute function example_notes();
		create trigger example_notes after insert or update on session_lists for each row execute function example_notes()`)
	requireIn(t, s.goOutTogether(t, []loginAsked{
		{"ses_b", s.firstPath, testwait.Context(t)}, {"ses_b", s.list, testwait.Context(t)},
		{"ses_a", s.firstPath, testwait.Context(t)}, {"ses_a", s.list, testwait.Context(t)},
	}), 4)
	require.Equal(t, []string{"session_lists ses_a", "session_lists ses_b", "session_paths ses_a", "session_paths ses_b"},
		read[[]string](t, s, `select array_agg(written order by n) from example_order`), "the rows in the order in which one batch wrote them")

	for round := range 10 {
		var sessions []string
		for n := range 20 {
			sessions = append(sessions, fmt.Sprintf("ses_%d_%02d", round, n))
		}
		here, goOutHere := s.waitTogether(t, s.withLists(t, sessions...))
		slices.Reverse(sessions)
		there, goOutThere := other.waitTogether(t, other.withLists(t, sessions...))
		go goOutHere()
		goOutThere()
		requireIn(t, here, len(sessions))
		requireIn(t, there, len(sessions))
	}
}

func TestTheSignInsOfACopyThatEndsGetInAtAnotherOne(t *testing.T) {
	t.Parallel()
	address := storetest.URL(t)
	ending, other := signingInAt(t, address, address), signingInAt(t, address, address)
	open := ending.holdTheCommitOf(t, "ses_a")
	all := ending.withRows(t, "ses_a", "ses_b", "ses_c")
	ctx, end := context.WithCancel(all[0].ctx)
	defer end()
	for n := range all {
		all[n].ctx = ctx
	}
	answers := ending.goOutTogether(t, all)
	ending.awaitWhoWaitsAtTheGate(t)
	end()
	_ = read[int](t, other, `select count(*) filter (where pg_terminate_backend(pid, 10000)) from pg_stat_activity
		where datname = current_database() and wait_event = 'PgSleep'`)
	for range all {
		got := testwait.Receive(t, "the answer to a sign-in of the copy that ends", answers)
		require.Error(t, got.err, "%s was let in with no commit behind it", got.session)
	}
	stored, _ := other.rows(t)
	require.Zero(t, stored, "the rows that the ended copy stored")
	open()
	requireIn(t, other.goOutTogether(t, other.withRows(t, "ses_a", "ses_b", "ses_c")), 3)
}

func TestABatchWhoseAnswerIsLostAfterItsCommitKeepsNobodyOut(t *testing.T) {
	t.Parallel()
	address := storetest.URL(t)
	var loseTheNext atomic.Bool
	throughARelay, _ := storetest.Relay(t, address, "disable", func(_ context.Context, client, server net.Conn) {
		go func() { _, _ = io.Copy(server, client) }()
		copyThrough(client, server, func([]byte) bool {
			if loseTheNext.CompareAndSwap(true, false) {
				_, _ = client.Close(), server.Close()
				return false
			}
			return true
		})
	})
	s := signingInAt(t, address, throughARelay)
	s.exec(t, `create table example_ids (session text, id text);
		create function example_notes() returns trigger language plpgsql as $$ begin
			insert into example_ids values (new.session, new.id);
			return null;
		end $$;
		create trigger example_notes after insert or update on session_lists for each row execute function example_notes()`)
	answers, goOut := s.waitTogether(t, []loginAsked{{"ses_a", s.firstPath, testwait.Context(t)}, {"ses_a", s.list, testwait.Context(t)}})
	loseTheNext.Store(true)
	goOut()
	requireIn(t, answers, 2)
	ids := read[[]string](t, s, `select array_agg(id) from example_ids`)
	require.Len(t, ids, 2, "the times that the list was stored: in the batch whose answer was lost, and once more")
	require.Equal(t, ids[0], ids[1], "the id of the list at both times")
}

func TestEachStatementOfABatchSeesWhatWasCommittedBeforeItBegan(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	s.exec(t, strings.Replace(strings.Replace(whileTheGateIsShut, "returns trigger", "returns int", 1), "return null", "return 1", 1)+`create table example_rows (n int)`)
	open := s.shutTheGate(t)
	var first, seen int
	ask := func(table, statement string, into *int) func(context.Context, string) error {
		return func(ctx context.Context, session string) error {
			return logindb.Write{Table: table, Session: session, SQL: statement, Read: row(into)}.Send(ctx, s.login.Pool, s.writes)
		}
	}
	answers := s.goOutTogether(t, []loginAsked{
		{"ses_a", ask("example_a", `select example_waits()`, &first), testwait.Context(t)},
		{"ses_a", ask("example_b", `select count(*) from example_rows`, &seen), testwait.Context(t)},
	})
	s.awaitWhoWaitsAtTheGate(t)
	s.exec(t, `insert into example_rows values (1)`)
	open()
	requireIn(t, answers, 2)
	require.Equal(t, 1, seen, "the rows that the second statement sees of those that were committed while the first one ran")
}
