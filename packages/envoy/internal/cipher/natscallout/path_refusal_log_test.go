//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testpool"
)

const sessionLine = "natscallout: refused a session for its mail path"

const firstRefused = "<the address the hub took the session from, and the time of the refusal>"

func TestARefusalForAPathIsLoggedWithItsSessionOnceAMinute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		deps Deps
		says string
	}{
		{"the store of the paths does not answer", Deps{Paths: pathAnswer(sessionpath.Admission{}, nil, errors.New("connect: connection refused"))}, "connect: connection refused"},
		{"the store answers a path that this release does not know", Deps{Paths: onPath("of-a-later-release")},
			"the stored path cannot be told now (session from " + firstRefused + "): natscallout: this release knows no path"},
		{"the store of the lists does not answer", Deps{Paths: onPath(sessionpath.Native), NativeGrant: natsgrant.NativeSession, Lists: listAnswer("", nil, errors.New("connect: connection refused"))},
			"the session cannot be given its rights now (session from " + firstRefused + "): connect: connection refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			keys := testnats.NewCalloutKeys(t)
			server, hub := testnats.StartWithCalloutServer(t, keys)
			a := newSession(t, "ses_a", time.Hour).saysMember(t, "full")
			b := newSession(t, "ses_b", time.Hour).saysMember(t, "limited")
			b.answer.Person = "other@example.com"
			log := &logtest.Buffer{}
			registry := metrics.New()
			deps := row.deps
			deps.Introspect, deps.Clock, deps.Metrics, deps.Log = introspector(a, b), fake, NewMetrics(registry), slog.New(slog.NewTextHandler(log, nil))
			service := startTuned(t, hub, keys, deps, Decide, replicaLiveness(10*time.Millisecond, 10*time.Second))
			refusals := 0
			refuse := func(s *session, times int) {
				t.Helper()
				before := refusedFor(t, registry, "path_try_again")
				for range times {
					_, err := connectSession(t, hub, s, nil)
					require.ErrorIs(t, err, nats.ErrAuthorization)
				}
				refusals += times
				testwait.Eventually(t, "each refusal to be counted", func() bool { return refusedFor(t, registry, "path_try_again") == before+times })
			}
			lines := func(id string) int {
				return strings.Count(log.Lines(sessionLine), "session="+id+" reason=path_try_again")
			}

			refuse(a, 3)
			refuse(b, 1)
			testwait.Until(t, "a line for each session", func() (string, bool) { return log.String(), lines("ses_a") == 1 && lines("ses_b") == 1 })
			fake.Advance(hubReadingWindow + time.Second)
			refuse(a, 2)
			service.Close()
			require.Equal(t, 2, lines("ses_a"), "the lines of a session that was refused in two minutes:\n%s", log.String())
			require.Equal(t, 1, lines("ses_b"), "the lines of a session that was refused once:\n%s", log.String())
			says := strings.ReplaceAll(row.says, firstRefused, refusedFrom(t, server, refusals)+" at "+start.UTC().Format("2006-01-02T15:04:05.000Z"))
			require.Contains(t, log.Lines("path_try_again_first="), says, "the log does not say why the sessions were refused")
			require.NotContains(t, log.Lines("natscallout: refused NATS connections"), "person@example.com")
			full := regexp.MustCompile(`session=ses_a reason=path_try_again person=(p_[0-9a-f]{16}) member_kind=full`).FindAllStringSubmatch(log.Lines(sessionLine), -1)
			limited := regexp.MustCompile(`session=ses_b reason=path_try_again person=(p_[0-9a-f]{16}) member_kind=limited`).FindStringSubmatch(log.Lines(sessionLine))
			require.Len(t, full, 2)
			require.Len(t, limited, 2)
			require.Equal(t, full[0][1], full[1][1])
			require.NotEqual(t, full[0][1], limited[1])
			for _, fixture := range []string{"person@example.com", "other@example.com"} {
				require.NotContains(t, strings.ToLower(log.Lines(sessionLine)), fixture)
			}
			t.Log(log.Lines(sessionLine))
		})
	}
}

func refusedFrom(t *testing.T, hub *testnats.Server, refusals int) string {
	t.Helper()
	from := testwait.Until(t, fmt.Sprintf("the hub to record its %d refused connections", refusals), func() (map[string]int, bool) {
		seen, recorded := map[string]int{}, 0
		for _, connection := range hub.Connections(t) {
			if connection.Reason == natsserver.AuthenticationViolation.String() {
				seen[connection.IP]++
				recorded++
			}
		}
		return seen, recorded == refusals
	})
	require.Len(t, from, 1, "the hub refused connections from %v, want each from one address", from)
	return slices.Collect(maps.Keys(from))[0]
}

func TestARefusalForAnUnreadableAuthorityIsLoggedWithItsCauseAlone(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	a := newSession(t, "ses_a", time.Hour)
	a.answer.Authority = []byte(`{"later":1,` + string(a.answer.Authority[1:]))
	log := &logtest.Buffer{}
	service := startService(t, url, keys, Deps{Introspect: introspector(a), Log: slog.New(slog.NewTextHandler(log, nil)),
		Paths: onPath(sessionpath.Native), NativeGrant: natsgrant.NativeSession}, Decide)
	_, err := connectSession(t, url, a, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization)
	service.Close()
	require.Contains(t, log.Lines("natscallout: refused NATS connections"), "path_try_again=1")
	require.Contains(t, log.Lines("natscallout: refused NATS connections"), "no context for a session on the path native: native: token answer: unknown field later")
	require.NotContains(t, log.String(), "the stored path cannot be told", "the log blames the store of the paths, which answered")
	require.Contains(t, log.Lines(sessionLine), "session=ses_a reason=path_try_again")
	require.Empty(t, log.Lines("cannot send to a role"), "the refused session is logged as an admitted one")
	require.NotContains(t, log.Lines("natscallout: refused NATS connections"), "person@example.com")
	require.Regexp(t, `person=p_[0-9a-f]{16} member_kind=unknown`, log.Lines(sessionLine))
	require.NotContains(t, strings.ToLower(log.Lines(sessionLine)), "person@example.com")
}

func TestTheFirstRefusalForAPathHasTheNumbersOfItsRead(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	a := newSession(t, "ses_a", time.Hour)
	log := &logtest.Buffer{}
	opening := openingPool(t, 2)
	service := startTuned(t, url, keys, Deps{Clock: fake, Log: slog.New(slog.NewTextHandler(log, nil)),
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			fake.Advance(340 * time.Millisecond)
			return introspector(a)(ctx, token)
		},
		Paths: func(ctx context.Context, _ sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return sessionpath.Admission{}, nil, sessionpath.Reading(holdDecisionContext{ctx, fake.Now().Add(pathLimit)}, fake, opening)(errors.New("connect: connection refused"))
		}}, Decide, replicaLiveness(10*time.Millisecond, 10*time.Second))
	_, err := connectSession(t, url, a, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization)
	service.Close()
	require.Contains(t, log.Lines("path_try_again_first="), " at "+start.Add(340*time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")+
		"): connect: connection refused; used_ms=340 left_ms=200 pool_busy=0 pool_open=0 pool_opening=2 pool_busy_at_end=0 pool_open_at_end=0 pool_opening_at_end=2")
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
	refused.add(refusedSession{id: "ses_a", label: labelPathTryAgain})
	require.Equal(t, []refusedSession{{id: "ses_a", label: labelPathTryAgain}}, refused.take())
	fake.Advance(time.Minute - time.Nanosecond)
	refused.add(refusedSession{id: "ses_a", label: labelPathNotMoved})
	require.Empty(t, refused.take(), "a second line within a minute")
	fake.Advance(time.Nanosecond)
	refused.add(refusedSession{id: "ses_a", label: labelPathNotMoved})
	refused.add(refusedSession{id: "ses_a", label: labelPathTryAgain})
	require.Equal(t, []refusedSession{{id: "ses_a", label: labelPathNotMoved}}, refused.take())
}

func TestTheMemoryOfRefusedSessionsIsBounded(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	refused := &refusedSessions{clock: fake}
	for i := range maxRefusedSessions + 10 {
		refused.add(refusedSession{id: fmt.Sprintf("ses_%d", i), label: labelPathTryAgain})
	}
	require.Len(t, refused.logged, maxRefusedSessions)
	due := refused.take()
	require.Len(t, due, maxRefusedSessions)
	require.Equal(t, refusedSession{id: "ses_0", label: labelPathTryAgain}, due[0])
	require.Empty(t, refused.take(), "a line was given out twice")

	fake.Advance(time.Minute)
	require.Empty(t, refused.take())
	require.Empty(t, refused.logged, "a session is remembered past its minute")
	refused.add(refusedSession{id: "ses_later", label: labelPathNotMoved})
	require.Equal(t, []refusedSession{{id: "ses_later", label: labelPathNotMoved}}, refused.take())
}

func TestLinesThatTheLogDoesNotTakeAreBounded(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	refused := &refusedSessions{clock: fake}
	for range 3 {
		for i := range maxRefusedSessions {
			refused.add(refusedSession{id: fmt.Sprintf("ses_%d", i), label: labelPathTryAgain})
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
