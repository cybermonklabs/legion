//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const sessionLine = "natscallout: refused a session for its mail path"

const sessionAddress = "<the address the hub took the session from>"

func TestARefusalForAPathIsLoggedWithItsSessionOnceAMinute(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	unreachable := projectaccess.New(closed.URL, projectaccesstest.StaticAccount("token"), nil)
	for _, row := range []struct {
		name string
		deps Deps
		says string
	}{
		{"the store of the paths does not answer", Deps{Paths: pathAnswer(sessionpath.Admission{}, nil, errors.New("connect: connection refused"))}, "connect: connection refused"},
		{"the store answers a path that this release does not know", Deps{Paths: onPath("of-a-later-release")},
			"the stored path cannot be told now (session from " + sessionAddress + "): natscallout: this release knows no path"},
		{"the store of the lists does not answer", Deps{Paths: onPath(sessionpath.Native), NativeGrant: natsgrant.NativeSession, Lists: listAnswer("", nil, errors.New("connect: connection refused"))},
			"the session cannot be given its rights now (session from " + sessionAddress + "): connect: connection refused"},
		{"Dispatch does not answer", Deps{Member: func(ctx context.Context, person string) (rights.Member, error) {
			_, err := unreachable.MemberKind(ctx, person)
			return rights.MemberUnknown, err
		}}, "the broker could not ask Dispatch"},
		{"Dispatch answers a kind that this release does not know", Deps{Member: func(_ context.Context, person string) (rights.Member, error) {
			return projectaccess.ClassifyMember("of-a-later-release", person, nil)
		}}, "Dispatch answered a member kind this broker does not know"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			keys := testnats.NewCalloutKeys(t)
			server, hub := testnats.StartWithCalloutServer(t, keys)
			a := newSession(t, "ses_a", time.Hour).saysMember(t, native.TokenMemberFull)
			b := newSession(t, "ses_b", time.Hour).saysMember(t, native.TokenMemberFull)
			log := &logtest.Buffer{}
			registry := metrics.New()
			deps := row.deps
			deps.Introspect, deps.Clock, deps.Metrics, deps.Log = introspector(a, b), fake, NewMetrics(registry), slog.New(slog.NewTextHandler(log, nil))
			if deps.Member == nil {
				deps.Member = memberAnswer(rights.MemberFull, nil)
			}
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
			says := strings.ReplaceAll(row.says, sessionAddress, refusedFrom(t, server, refusals))
			require.Contains(t, log.Lines("path_try_again_first="), says, "the log does not say why the sessions were refused")
			require.NotContains(t, log.String(), "person@example.com")
			require.NotContains(t, log.String(), url.QueryEscape("person@example.com"))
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
	require.NotContains(t, log.String(), "person@example.com")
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
