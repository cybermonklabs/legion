package logindb_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pathPool(t *testing.T, login *logindb.Database, size int) *pgxpool.Pool {
	t.Helper()
	pool, err := login.OpenPool("the paths", size, sessionpath.Store{Schema: login.Schema}.PrepareAdmit)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func onEach(t *testing.T, pool *pgxpool.Pool, ask func(conn *pgxpool.Conn)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(ctx)
		require.NoError(t, err, "a pool of %d connections did not open them all", pool.Config().MaxConns)
		defer conn.Release()
		ask(conn)
	}
}

func openAll(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	onEach(t, pool, func(*pgxpool.Conn) {})
}

func requirePrepared(t *testing.T, pool *pgxpool.Pool, when string) {
	t.Helper()
	onEach(t, pool, func(conn *pgxpool.Conn) {
		var statements int
		require.NoError(t, conn.QueryRow(t.Context(), `select count(*) from pg_prepared_statements where statement like '%session_path%'`,
			pgx.QueryExecModeSimpleProtocol).Scan(&statements))
		require.Equal(t, 4, statements, "the statements of a sign-in on a connection of the pool %s", when)
	})
}

func signIn(t *testing.T, login *logindb.Database, pool *pgxpool.Pool, session string) {
	t.Helper()
	paths := sessionpath.Store{Pool: pool, Schema: login.Schema}
	admitted, refused, err := paths.Admit(t.Context(), sessionpath.Rules{}, sessionpath.Login{Session: session})
	require.NoError(t, err)
	require.Nil(t, refused)
	require.Equal(t, sessionpath.Legacy, admitted.Path)
}

type trips struct {
	mu      sync.Mutex
	count   int
	waiting bool
}

func (r *trips) sent([]byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.waiting {
		r.count++
	}
	r.waiting = true
	return true
}

func (r *trips) answered() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting = false
}

func (r *trips) soFar() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

func TestASignInTakesOneTripForEachStatement(t *testing.T) {
	t.Parallel()
	var made trips
	address, _ := relayed(t, storetest.URL(t), func() func([]byte) bool { return made.sent }, made.answered)
	login := open(t, address)
	unused := func(pool *pgxpool.Pool) *pgxpool.Pool {
		t.Helper()
		openAll(t, pool)
		testwait.Pause(1100 * time.Millisecond)
		return pool
	}
	requireTrips := func(what string, want int, ask func()) {
		t.Helper()
		before := made.soFar()
		ask()
		require.Equal(t, want, made.soFar()-before, "the trips to the database of %s", what)
	}
	for n := range 3 {
		paths := unused(pathPool(t, login, 1))
		requireTrips(fmt.Sprintf("first sign-in %d, on a connection of its own", n+1), 3, func() { signIn(t, login, paths, fmt.Sprintf("ses_%d", n)) })
	}
	paths := unused(pathPool(t, login, 1))
	requireTrips("a sign-in with a stored path on a connection that nobody used", 1, func() { signIn(t, login, paths, "ses_0") })
	holds, err := login.OpenPool("the hold", 1, natshold.Store{Schema: login.Schema}.PrepareRead)
	require.NoError(t, err)
	t.Cleanup(holds.Close)
	unused(holds)
	for n := range 2 {
		requireTrips(fmt.Sprintf("read %d of the hold on a connection", n+1), 1, func() {
			_, _, err := natshold.Read(t.Context(), holds, login.Schema)
			require.NoError(t, err)
		})
	}
}

func TestAPoolIsWholeAgainAfterTheServerEndedItsConnections(t *testing.T) {
	t.Parallel()
	const size = 3
	login := open(t, storetest.URL(t)+"&pool_health_check_period=100ms")
	pool := pathPool(t, login, size)
	openAll(t, pool)
	testwait.Pause(1100 * time.Millisecond)
	var ended int
	require.NoError(t, login.Pool.QueryRow(t.Context(), `select count(*) filter (where pg_terminate_backend(pid, 10000))
		from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`).Scan(&ended))
	require.Equal(t, size, ended, "the connections that the server ended")
	signIn(t, login, pool, "ses_after_the_end")
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the pool to open its connections again", func() bool {
		return pool.Stat().IdleConns() == size
	})
	require.EqualValues(t, 2*size, pool.Stat().NewConnsCount(), "the connections that the pool opened")
	requirePrepared(t, pool, "that the pool opened again")
}

func TestAPoolOpensAllItsConnectionsAtTheStart(t *testing.T) {
	t.Parallel()
	pool := pathPool(t, open(t, storetest.URL(t)), 3)
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "a pool that nobody used to open its 3 connections", func() bool {
		return pool.Stat().IdleConns() == 3
	})
}

func TestAPoolKeepsAConnectionFromBeforeTheTablesAreMade(t *testing.T) {
	t.Parallel()
	var made trips
	address, _ := relayed(t, storetest.DatabaseURL(t), func() func([]byte) bool { return made.sent }, made.answered)
	login := open(t, address)
	pool := pathPool(t, login, 3)
	openAll(t, pool)
	require.NoError(t, login.Migrate(t.Context()))
	login.PreparePools(t.Context())
	requirePrepared(t, pool, "from before the tables were made")
	before := made.soFar()
	signIn(t, login, pool, "ses_after")
	require.Equal(t, 3, made.soFar()-before, "the trips to the database of the first sign-in once the tables are made")
	require.EqualValues(t, 3, pool.Stat().NewConnsCount(), "the connections that the pool opened")
}

func TestAConnectionThatOpensWhileTheTablesAreMadeIsPrepared(t *testing.T) {
	t.Parallel()
	var made trips
	address, _ := relayed(t, storetest.DatabaseURL(t), func() func([]byte) bool { return made.sent }, made.answered)
	login := open(t, address)
	refused, goOn := make(chan error, 1), make(chan struct{})
	letItOpen := sync.OnceFunc(func() { close(goOn) })
	defer letItOpen()
	var first sync.Once
	pool, err := login.OpenPool("the paths", 1, func(ctx context.Context, conn *pgx.Conn) error {
		err := sessionpath.Store{Schema: login.Schema}.PrepareAdmit(ctx, conn)
		first.Do(func() {
			refused <- err
			<-goOn
		})
		return err
	})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.Error(t, testwait.Receive(t, "the opening connection to be refused its statements", refused))
	require.NoError(t, login.Migrate(t.Context()))
	prepared := make(chan struct{})
	go func() {
		login.PreparePools(t.Context())
		close(prepared)
	}()
	testwait.Pause(200 * time.Millisecond)
	letItOpen()
	testwait.Receive(t, "the pools to be prepared", prepared)
	before := made.soFar()
	signIn(t, login, pool, "ses_after")
	require.Equal(t, 3, made.soFar()-before, "the trips to the database of the first sign-in once the tables are made")
}

func TestAPoolWhoseConnectionsWentSilentIsWholeAgainBeforeTheFirstSignIn(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	require.NoError(t, open(t, databaseURL).Migrate(t.Context()))
	var silence atomic.Bool
	address, _ := relayed(t, databaseURL, func() func([]byte) bool {
		openedAfter := silence.Load()
		return func([]byte) bool { return openedAfter || !silence.Load() }
	}, func() {})
	login := open(t, address)
	pool := pathPool(t, login, 3)
	requirePrepared(t, pool, "before its connections go silent")
	silence.Store(true)

	login.PreparePools(t.Context())
	require.EqualValues(t, 3, pool.Stat().IdleConns(), "the open connections once the pool is prepared")
	require.EqualValues(t, 6, pool.Stat().NewConnsCount(), "the connections that the pool opened, of which 3 went silent")
	requirePrepared(t, pool, "that took the place of a silent one")
}

func TestAPoolWhoseConnectionsWentSilentWhileTheyOpenedIsWholeBeforeTheFirstSignIn(t *testing.T) {
	t.Parallel()
	address, err := url.Parse(storetest.URL(t))
	require.NoError(t, err)
	query := address.Query()
	query.Del("connect_timeout")
	address.RawQuery = query.Encode()
	require.NoError(t, open(t, address.String()).Migrate(t.Context()))
	var silence atomic.Bool
	silence.Store(true)
	var halfOpen atomic.Int32
	relay, _ := relayed(t, address.String(), func() func([]byte) bool {
		silent := silence.Load()
		return func([]byte) bool {
			if silent {
				halfOpen.Add(1)
			}
			return !silent
		}
	}, func() {})
	broker, err := store.New(t.Context(), setting, relay)
	require.NoError(t, err)
	t.Cleanup(broker.Close)
	login := logindb.In(broker, "broker_test")
	pool := pathPool(t, login, 3)
	testwait.Until(t, "the pool's 3 connections to be half open", func() (int32, bool) { return halfOpen.Load(), halfOpen.Load() == 3 })
	silence.Store(false)

	testwait.WithinPolling(t, 15*time.Second, 100*time.Millisecond, "the half-open connections to give their places up", func() bool { return pool.Stat().ConstructingConns() == 0 })
	login.PreparePools(t.Context())
	require.EqualValues(t, 3, pool.Stat().IdleConns(), "the open connections once the pool is prepared")
	requirePrepared(t, pool, "that took the place of a half-open one")
}

func TestAPoolServesWhileAnotherOneIsStillPrepared(t *testing.T) {
	t.Parallel()
	login := open(t, storetest.URL(t))
	asked := make(chan struct{}, 2)
	quick, err := login.OpenPool("the quick one", 1, func(context.Context, *pgx.Conn) error {
		asked <- struct{}{}
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(quick.Close)
	goOn := make(chan struct{})
	var opened atomic.Bool
	slow, err := login.OpenPool("the slow one", 1, func(context.Context, *pgx.Conn) error {
		if opened.Swap(true) {
			<-goOn
		}
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(slow.Close)
	letSlowGoOn := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(letSlowGoOn)
	openAll(t, quick)
	openAll(t, slow)
	testwait.Receive(t, "the quick pool's connection to open", asked)

	prepared := make(chan struct{})
	go func() {
		login.PreparePools(t.Context())
		close(prepared)
	}()
	testwait.Receive(t, "the quick pool to be prepared", asked)
	conn, err := quick.Acquire(testwait.Context(t))
	require.NoError(t, err, "a connection of the quick pool while the slow one is still prepared")
	conn.Release()
	letSlowGoOn()
	testwait.Receive(t, "both pools to be prepared", prepared)
}

func TestAConnectionThatGoesSilentAtItsStartLeavesThePool(t *testing.T) {
	t.Parallel()
	address, silent, _ := silentFrom(t, storetest.URL(t), "session_paths")
	login := open(t, address)
	pool := pathPool(t, login, 1)
	testwait.Receive(t, "the pool's connection to go silent", silent)
	openAll(t, pool)
	signIn(t, login, pool, "ses_after")
}

func TestAConnectionWithoutAnAnswerGivesItsPlaceUpAtOnceAndItsStatementEnds(t *testing.T) {
	t.Parallel()
	for name, poolOf := range map[string]func(t *testing.T, address string) *pgxpool.Pool{
		"the-pool-that-makes-the-tables": func(t *testing.T, address string) *pgxpool.Pool {
			return open(t, address+"&pool_max_conns=1").Pool
		},
		"a-pool-to-the-brokers-own-database": func(t *testing.T, address string) *pgxpool.Pool {
			broker, err := store.New(t.Context(), setting, address)
			require.NoError(t, err)
			t.Cleanup(broker.Close)
			return pathPool(t, logindb.In(broker, "broker_test"), 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			databaseURL := storetest.URL(t)
			pool, watch := poolOf(t, lostAnswers(t, databaseURL, "pg_sleep")), open(t, databaseURL)
			requireSleeping := func(want int, when string) {
				t.Helper()
				testwait.Until(t, when, func() (sleeping int, as bool) {
					require.NoError(t, watch.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
						where datname = current_database() and state = 'active' and query = 'select pg_sleep(600)'`).Scan(&sleeping))
					return sleeping, sleeping == want
				})
			}
			asking, end := context.WithCancel(t.Context())
			defer end()
			ended := make(chan error, 1)
			go func() {
				_, err := pool.Exec(asking, `select pg_sleep(600)`, pgx.QueryExecModeSimpleProtocol)
				ended <- err
			}()
			requireSleeping(1, "the statement to run on the server")
			end()
			require.Error(t, testwait.Receive(t, "the statement to end with its time", ended))

			began := time.Now()
			conn, err := pool.Acquire(testwait.Context(t))
			require.NoError(t, err)
			conn.Release()
			require.Less(t, time.Since(began), 10*time.Second, "the time until the pool of one connection gave another")
			requireSleeping(0, "the server to end the statement")
		})
	}
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(line))
	return len(line), nil
}

func (l *logLines) naming(text string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(l.lines), func(line string) bool { return !strings.Contains(line, text) })
}

//nolint:paralleltest // it captures the process's default logger (logtest.SetDefault)
func TestThePreparationOfAPoolEndsInTimeAndSaysWhatItLeft(t *testing.T) {
	said := &logLines{}
	logtest.SetDefault(t, slog.NewTextHandler(said, nil))
	login := open(t, storetest.URL(t))
	var asked atomic.Int64
	pool, err := login.OpenPool("the unanswered use", 2, func(ctx context.Context, _ *pgx.Conn) error {
		if asked.Add(1) <= 2 {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	openAll(t, pool)
	ended := make(chan struct{})
	go func() {
		login.PreparePools(t.Context())
		close(ended)
	}()
	testwait.Receive(t, "the preparation of a pool whose statements get no answer to end", ended)
	lines := said.naming("the unanswered use")
	require.Len(t, lines, 1)
	require.Contains(t, lines[0], "connections=2")
	openAll(t, pool)
}
