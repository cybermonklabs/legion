//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const sessionLine = "natscallout: refused a session for its mail path"

func TestARefusalForAPathIsLoggedWithItsSessionOnceAMinute(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	a, b := newSession(t, "ses_a", time.Hour), newSession(t, "ses_b", time.Hour)
	log := &logtest.Buffer{}
	registry := metrics.New()
	opening := openingPool(t, 2)
	var first sync.Once
	service := startTuned(t, url, keys, Deps{Clock: fake, Metrics: NewMetrics(registry), Log: slog.New(slog.NewTextHandler(log, nil)),
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			first.Do(func() { fake.Advance(340 * time.Millisecond) })
			return introspector(a, b)(ctx, token)
		},
		Paths: func(ctx context.Context, _ sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return sessionpath.Admission{}, nil, sessionpath.Reading(holdDecisionContext{ctx, fake.Now().Add(pathLimit)}, fake, opening)(errors.New("connect: connection refused"))
		}}, Decide, replicaLiveness(10*time.Millisecond, 10*time.Second))
	refuse := func(s *session, times int) {
		t.Helper()
		before := refusedFor(t, registry, "path_try_again")
		for range times {
			_, err := connectSession(t, url, s, nil)
			require.ErrorIs(t, err, nats.ErrAuthorization)
		}
		testwait.Eventually(t, "each refusal to be counted", func() bool { return refusedFor(t, registry, "path_try_again") == before+times })
	}
	lines := func(id string) int {
		return strings.Count(log.Lines(sessionLine), "session="+id+" reason=path_try_again")
	}

	refuse(a, 3)
	refuse(b, 1)
	testwait.Until(t, "a line for each session", func() (string, bool) { return log.String(), lines("ses_a") == 1 && lines("ses_b") == 1 })
	require.Contains(t, log.Lines("natscallout: refused NATS connections"), " at "+start.Add(340*time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")+
		"): connect: connection refused; used_ms=340 left_ms=200 pool_busy=0 pool_open=0 pool_opening=2 pool_busy_at_end=0 pool_open_at_end=0 pool_opening_at_end=2",
		"the first refusal of the sign-ins")
	fake.Advance(hubReadingWindow + time.Second)
	refuse(a, 2)
	service.Close()
	require.Equal(t, 2, lines("ses_a"), "the lines of a session that was refused in two minutes:\n%s", log.String())
	require.Equal(t, 1, lines("ses_b"), "the lines of a session that was refused once:\n%s", log.String())
	require.NotContains(t, log.String(), "person@example.com")
}

func openingPool(t *testing.T, connections int) *pgxpool.Pool {
	t.Helper()
	settings, err := testpool.ParseConfig("postgres://127.0.0.1:1/none")
	require.NoError(t, err)
	settings.BeforeConnect = func(ctx context.Context, _ *pgx.ConnConfig) error {
		<-ctx.Done()
		return ctx.Err()
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), settings)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	for range connections {
		go func() { _, _ = pool.Acquire(t.Context()) }()
	}
	testwait.Eventually(t, "the pool's connections to be on their way", func() bool { return pool.Stat().ConstructingConns() == int32(connections) })
	return pool
}

func TestASessionIsDueALineOnceAMinute(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	refused := &refusedSessions{clock: fake}
	refused.add("ses_a", labelPathTryAgain)
	require.Equal(t, []refusedSession{{"ses_a", labelPathTryAgain}}, refused.take())
	fake.Advance(time.Minute - time.Nanosecond)
	refused.add("ses_a", labelPathNotMoved)
	require.Empty(t, refused.take(), "a second line within a minute")
	fake.Advance(time.Nanosecond)
	refused.add("ses_a", labelPathNotMoved)
	refused.add("ses_a", labelPathTryAgain)
	require.Equal(t, []refusedSession{{"ses_a", labelPathNotMoved}}, refused.take())
}

func TestTheMemoryOfRefusedSessionsIsBounded(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	refused := &refusedSessions{clock: fake}
	for i := range maxRefusedSessions + 10 {
		refused.add(fmt.Sprintf("ses_%d", i), labelPathTryAgain)
	}
	require.Len(t, refused.logged, maxRefusedSessions)
	due := refused.take()
	require.Len(t, due, maxRefusedSessions)
	require.Equal(t, refusedSession{"ses_0", labelPathTryAgain}, due[0])
	require.Empty(t, refused.take(), "a line was given out twice")

	fake.Advance(time.Minute)
	require.Empty(t, refused.take())
	require.Empty(t, refused.logged, "a session is remembered past its minute")
	refused.add("ses_later", labelPathNotMoved)
	require.Equal(t, []refusedSession{{"ses_later", labelPathNotMoved}}, refused.take())
}

func TestLinesThatTheLogDoesNotTakeAreBounded(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	refused := &refusedSessions{clock: fake}
	for range 3 {
		for i := range maxRefusedSessions {
			refused.add(fmt.Sprintf("ses_%d", i), labelPathTryAgain)
		}
		fake.Advance(time.Minute)
	}
	require.Len(t, refused.take(), maxRefusedSessions)
}

//nolint:paralleltest // the hub must read each refusal within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestARefusalForAPathIsAnsweredWhileTheLogCannotBeWritten(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	server, url := startDebugCalloutServer(t, keys)
	a := newSession(t, "ses_a", 15*time.Minute)
	log, service := startWithStalledLog(t, url, keys, Deps{Introspect: introspector(a),
		Paths: pathAnswer(sessionpath.Admission{}, &sessionpath.Refused{Code: sessionpath.RefusedGetNewToken}, nil)}, replicaSlots(1))
	stallWithALine(t, server, url, log, noCredentialReason)
	_, err := connectSession(t, url, a, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization)
	requireHoldsNothing(t, service)
}
