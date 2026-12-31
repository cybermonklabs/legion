//go:build unix

package natscallout

import (
	"context"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	serviceToken      = "daemon-token"
	budgetOfASlowTest = 20 * time.Second
	commitsStandStill = `create function example_waits() returns trigger language plpgsql as $$ begin
			perform set_config('lock_timeout', '0', true);
			perform pg_advisory_xact_lock_shared(hashtext(tg_table_name));
			return null;
		end $$;
		create constraint trigger example_waits after insert or update on session_paths
			deferrable initially deferred for each row when (new.session like 'ses_slow%') execute function example_waits();
		create constraint trigger example_waits after insert or update on session_lists
			deferrable initially deferred for each row when (new.session like 'ses_slow%') execute function example_waits()`
)

type slowDisk struct {
	aside    *pgxpool.Pool
	url      string
	registry *metrics.Registry
}

var bothPaths = sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}

func startOnASlowDisk(t *testing.T, sessions []*session, options ...replicaOption) slowDisk {
	t.Helper()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	pool := openPool(t, dsn)
	d := slowDisk{aside: openPool(t, dsn), registry: metrics.New()}
	writes, schema := logindb.NewWrites(pool), parsed.Query().Get("search_path")
	paths := sessionpath.Store{Pool: pool, Schema: schema, PoolReadsByKey: true, Writes: writes}
	lists := sessionlist.Store{Pool: pool, Schema: schema, Writes: writes, Looks: true}
	_, err = d.aside.Exec(testwait.Context(t), commitsStandStill)
	require.NoError(t, err)

	keys, now := testnats.NewCalloutKeys(t), time.Now()
	d.url = startPatientCallout(t, keys)
	startTuned(t, d.url, keys, Deps{
		Introspect: introspector(sessions...), NativeGrant: fixtureNativeGrant, Metrics: NewMetrics(d.registry), Lists: lists.Hold,
		ServiceToken: serviceTokens(map[string]platformToken{serviceToken: {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)}}),
		Paths: func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return paths.Admit(ctx, bothPaths, login)
		},
	}, Decide, append([]replicaOption{replicaBudget(budgetOfASlowTest)}, options...)...)
	return d
}

func sessionOn(t *testing.T, id string, path sessionpath.Path) *session {
	t.Helper()
	s := newSession(t, id, 15*time.Minute)
	s.answer.Path = oauthwire.SessionPath{Path: string(path), Programs: []string{string(sessionpath.Legacy), string(sessionpath.Native)}}
	return s
}

func (d slowDisk) standStill(t *testing.T, table string) (goOn func(), holder pgx.Tx) {
	t.Helper()
	holder, err := d.aside.Begin(testwait.Context(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(testwait.Context(t), `select pg_advisory_xact_lock(hashtext($1))`, table)
	require.NoError(t, err)
	return func() { require.NoError(t, holder.Rollback(testwait.Context(t))) }, holder
}

func (d slowDisk) signsIn(t *testing.T, s *session) {
	t.Helper()
	nc, err := connectSession(t, d.url, s, nil)
	require.NoError(t, err, s.id)
	nc.Close()
}

func TestACommitThatStandsStillRefusesNoSignIn(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		known  bool
		stands time.Duration
		tables []string
	}{
		"a-new-session/200ms":   {false, 200 * time.Millisecond, []string{"session_paths", "session_lists"}},
		"a-new-session/500ms":   {false, 500 * time.Millisecond, []string{"session_paths", "session_lists"}},
		"a-known-session/200ms": {true, 200 * time.Millisecond, []string{"session_lists"}},
		"a-known-session/500ms": {true, 500 * time.Millisecond, []string{"session_lists"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := sessionOn(t, "ses_slow", sessionpath.Native)
			d := startOnASlowDisk(t, []*session{s})
			if row.known {
				d.signsIn(t, s)
			}
			type stop struct {
				goOn   func()
				holder pgx.Tx
			}
			var stops []stop
			for _, table := range row.tables {
				goOn, holder := d.standStill(t, table)
				stops = append(stops, stop{goOn, holder})
			}
			result := connectSessionInBackground(t, d.url, s)
			for _, commit := range stops {
				storetest.AwaitLockWaiters(t, d.aside, commit.holder, 1)
				testwait.Quiet(t, "the sign-in's answer", result, row.stands, "the commit stands still for that long")
				commit.goOn()
			}
			require.NoError(t, testwait.Receive(t, "the sign-in's answer", result))
		})
	}
}

func TestADecisionGivesEachPartItsTimeAtTheLoginsDatabase(t *testing.T) {
	t.Parallel()
	const never, usual, lastMoment = time.Hour, 20 * time.Millisecond, time.Millisecond
	type part struct{ asks, commits time.Duration }
	for name, row := range map[string]struct {
		gate       time.Duration
		path, list part
		ends       time.Duration
		refused    bool
	}{
		"two-commits-of-500ms":       {usual, part{usual, 500 * time.Millisecond}, part{0, 500 * time.Millisecond}, 1040 * time.Millisecond, false},
		"commits-after-a-slow-gate":  {decideBudget - pathLimit - listLimit, part{0, pathLimit - lastMoment}, part{0, listLimit - lastMoment}, decideBudget - 2*lastMoment, false},
		"the-stored-path-never":      {usual, part{asks: never}, part{}, usual + pathLimit, true},
		"the-list-never":             {usual, part{}, part{asks: never}, usual + listLimit, true},
		"the-commit-of-a-path-never": {usual, part{commits: never}, part{}, decideBudget - listLimit - answerReserve, true},
		"the-commit-of-a-list-never": {usual, part{}, part{commits: never}, decideBudget - answerReserve, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := sessionOn(t, "ses_example", sessionpath.Native)
				takes := func(ctx context.Context, long time.Duration) error {
					select {
					case <-time.After(long):
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				asksAndWrites := func(ctx context.Context, p part) error {
					asking, end, err := logindb.Ask(ctx)
					if err != nil {
						return err
					}
					defer end()
					if err := takes(asking, p.asks); err != nil {
						return err
					}
					waiting, end, err := logindb.Wait(ctx)
					if err != nil {
						return err
					}
					defer end()
					return takes(waiting, p.commits)
				}
				deps := Deps{
					Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
						if err := takes(ctx, row.gate); err != nil {
							return oauthwire.Introspection{}, err
						}
						return introspector(s)(ctx, token)
					},
					NativeGrant: fixtureNativeGrant,
					Paths: func(ctx context.Context, _ sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
						return sessionpath.Admission{Path: sessionpath.Native}, nil, asksAndWrites(ctx, row.path)
					},
					Lists: func(ctx context.Context, _ string, _ sessionlist.List, _ time.Duration) (string, []string, error) {
						return "a-list", nil, asksAndWrites(ctx, row.list)
					},
				}
				began := time.Now()
				turn := &turn{deciding: make(chan struct{}, 1), committing: make(chan struct{}, 1), ends: began.Add(decideBudget)}
				ctx, cancel := context.WithDeadline(t.Context(), turn.ends)
				defer cancel()
				_, refused := (&answerer{deps: deps, decide: Decide, clock: clock.Real()}).decideWithin(ctx, turn)(s.request(t, "nonce"))
				require.Equal(t, row.ends, time.Since(began), "when the sign-in was answered with %v", refused)
				if !row.refused {
					require.Nil(t, refused)
					return
				}
				require.NotNil(t, refused, "a sign-in was let in with no answer of the database")
				require.Equal(t, labelPathTryAgain, refused.Label)
			})
		})
	}
}

func TestAQuestionThatHangsIsGivenUpLongBeforeACommitIs(t *testing.T) {
	t.Parallel()
	for name, hangs := range map[string]string{
		"the-stored-path":       `lock table session_paths in access exclusive mode`,
		"the-list-that-differs": `lock table session_list_looks in exclusive mode`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, other := sessionOn(t, "ses_known", sessionpath.Native), sessionOn(t, "ses_known", sessionpath.Native)
			other.token, other.answer.Projects = "another-token", []string{"ACME"}
			d := startOnASlowDisk(t, []*session{s, other}, replicaSlots(1))
			d.signsIn(t, s)
			locked, err := d.aside.Begin(testwait.Context(t))
			require.NoError(t, err)
			defer func() { _ = locked.Rollback(context.Background()) }()
			_, err = locked.Exec(testwait.Context(t), hangs)
			require.NoError(t, err)
			began := time.Now()
			_, err = connectSession(t, d.url, other, nil)
			require.ErrorIs(t, err, nats.ErrAuthorization)
			require.Less(t, time.Since(began), budgetOfASlowTest/2, "how long the sign-in waited for the answer")
			testwait.Eventually(t, "the refusal to be counted by its reason", func() bool { return refusedFor(t, d.registry, labelPathTryAgain) == 1 })
		})
	}
}

func TestSignInsThatWaitForACommitHoldUpNobodyElse(t *testing.T) {
	t.Parallel()
	slow := []*session{sessionOn(t, "ses_slow_1", sessionpath.Native), sessionOn(t, "ses_slow_2", sessionpath.Native), sessionOn(t, "ses_slow_3", sessionpath.Legacy)}
	known := sessionOn(t, "ses_known", sessionpath.Legacy)
	d := startOnASlowDisk(t, append(slow, known), replicaSlots(1))
	d.signsIn(t, known)
	goOn, holder := d.standStill(t, "session_paths")
	var waiting []<-chan error
	for _, s := range slow {
		waiting = append(waiting, connectSessionInBackground(t, d.url, s))
	}
	storetest.AwaitLockWaiters(t, d.aside, holder, 1)

	_, err := connectWithServiceToken(t, d.url, serviceToken)
	require.NoError(t, err, "a service while the commit stands still")
	d.signsIn(t, known)
	for n, result := range waiting {
		require.Empty(t, result, "%s was answered while the commit stood still", slow[n].id)
	}
	goOn()
	for n, result := range waiting {
		require.NoError(t, testwait.Receive(t, "the answer to a sign-in that waited", result), slow[n].id)
	}
}

func TestASignInPastTheBoundOnThoseThatWaitGivesUpAsSoonAsAQuestionDoes(t *testing.T) {
	t.Parallel()
	first, second := sessionOn(t, "ses_slow_1", sessionpath.Legacy), sessionOn(t, "ses_slow_2", sessionpath.Legacy)
	d := startOnASlowDisk(t, []*session{first, second}, replicaSlots(1), replicaCommits(1))
	goOn, holder := d.standStill(t, "session_paths")
	waits := connectSessionInBackground(t, d.url, first)
	storetest.AwaitLockWaiters(t, d.aside, holder, 1)
	_, err := connectSession(t, d.url, second, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization)
	require.Empty(t, waits, "the first sign-in was answered while the commit stood still")
	testwait.Eventually(t, "the refusal to be counted by its reason", func() bool { return refusedFor(t, d.registry, labelPathTryAgain) == 1 })
	_, err = connectWithServiceToken(t, d.url, serviceToken)
	require.NoError(t, err, "a service after the refusal, which gave the place back")
	goOn()
	require.NoError(t, testwait.Receive(t, "the first sign-in's answer", waits))
}

func TestADecisionHasOnePlaceAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		deciding, committing := make(chan struct{}, 1), make(chan struct{}, 1)
		one := &turn{deciding: deciding, committing: committing, ends: time.Now().Add(decideBudget)}
		requirePlaces := func(decides, commits int, when string) {
			t.Helper()
			require.Equal(t, []int{decides, commits}, []int{len(deciding), len(committing)}, "the places taken among those that decide and those that wait for a commit, %s", when)
		}
		require.NoError(t, one.take(t.Context(), deciding))
		ctx, cancel := askTheLoginsDatabase(context.WithValue(t.Context(), turnKey{}, one), clock.Real(), pathLimit, listLimit+answerReserve)
		defer cancel()
		_, end, err := logindb.Wait(ctx)
		require.NoError(t, err)
		end()
		requirePlaces(0, 1, "while it waits for a commit")

		deciding <- struct{}{}
		_, _, err = logindb.Ask(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded, "a question while another one has the place")
		<-deciding

		ctx, cancel = askTheLoginsDatabase(context.WithValue(t.Context(), turnKey{}, one), clock.Real(), pathLimit, 0)
		defer cancel()
		_, end, err = logindb.Ask(ctx)
		require.NoError(t, err)
		end()
		requirePlaces(1, 0, "at its next question")

		committing <- struct{}{}
		began := time.Now()
		waiting, end, err := logindb.Wait(ctx)
		require.NoError(t, err)
		defer end()
		requirePlaces(1, 1, "where nobody more may wait")
		<-waiting.Done()
		require.Equal(t, pathLimit, time.Since(began), "how long it waits in the place that it keeps")
		one.leave()
		requirePlaces(0, 1, "once it is decided")
	})
}
