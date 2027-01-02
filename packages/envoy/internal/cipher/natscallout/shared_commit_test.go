//go:build unix

package natscallout

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logindb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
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
	d := slowDisk{aside: openPool(t, dsn), registry: metrics.New()}
	login, err := logindb.Open(t.Context(), "the test's database", dsn, time.Minute)
	require.NoError(t, err)
	t.Cleanup(login.Close)
	pool, err := login.OpenPool("the paths", 4, func(ctx context.Context, conn *pgx.Conn) error {
		return errors.Join(logindb.PrepareWrites(ctx, conn), sessionpath.Store{Schema: login.Schema}.PrepareAdmit(ctx, conn),
			sessionlist.Store{Schema: login.Schema}.PrepareHold(ctx, conn))
	})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	login.PreparePools(testwait.Context(t))
	writes := logindb.NewWrites(pool)
	paths := sessionpath.Store{Pool: pool, Schema: login.Schema, PoolReadsByKey: true, Writes: writes}
	lists := sessionlist.Store{Pool: pool, Schema: login.Schema, Writes: writes, Looks: true}
	_, err = d.aside.Exec(testwait.Context(t), commitsStandStill)
	require.NoError(t, err)

	keys, now := testnats.NewCalloutKeys(t), time.Now()
	d.url = startPatientCallout(t, keys)
	startTuned(t, d.url, keys, Deps{
		Introspect: introspector(sessions...), NativeGrant: natsgrant.NativeSession, Metrics: NewMetrics(d.registry), Lists: lists.Hold,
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

// signingIn signs s in until it gets in, as a client does: on a busy machine one question of a sign-in can
// take longer than its limit.
func (d slowDisk) signingIn(t *testing.T, s *session) <-chan error {
	t.Helper()
	ctx, result := testwait.Context(t), make(chan error, 1)
	go func() {
		for {
			nc, err := connectSession(t, d.url, s, nil)
			if err == nil {
				nc.Close()
			}
			if !errors.Is(err, nats.ErrAuthorization) || ctx.Err() != nil {
				result <- err
				return
			}
		}
	}()
	return result
}

func (d slowDisk) signsIn(t *testing.T, s *session) {
	t.Helper()
	require.NoError(t, testwait.Receive(t, s.id+" to get in", d.signingIn(t, s)), s.id)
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
					NativeGrant: natsgrant.NativeSession,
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
			before := refusedFor(t, d.registry, labelPathTryAgain)
			locked, err := d.aside.Begin(testwait.Context(t))
			require.NoError(t, err)
			defer func() { _ = locked.Rollback(context.Background()) }()
			_, err = locked.Exec(testwait.Context(t), hangs)
			require.NoError(t, err)
			began := time.Now()
			_, err = connectSession(t, d.url, other, nil)
			require.ErrorIs(t, err, nats.ErrAuthorization)
			require.Less(t, time.Since(began), budgetOfASlowTest/2, "how long the sign-in waited for the answer")
			testwait.Eventually(t, "the refusal to be counted by its reason", func() bool { return refusedFor(t, d.registry, labelPathTryAgain) > before })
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
		waiting = append(waiting, d.signingIn(t, s))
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
