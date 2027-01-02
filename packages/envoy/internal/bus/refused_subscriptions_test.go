package bus

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDialLogsEachOtherRefusalBesideThoseOfItsSubscriptions(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "authorization { users: [{ user: service, password: service, permissions: { publish: [allowed], subscribe: [allowed] } }] }\n", nil, false)
	logs := captureLogs()
	conn, err := Dial(t.Name(), []string{url}, func(string) (string, bool) { return "", false },
		WithCredential(nats.UserInfo("service", "service"), nil), WithRefusedSubscriptions(), WithLogger(logs.logger))
	require.NoError(t, err)
	t.Cleanup(conn.Close)

	sub, err := conn.SubscribeSync("refused.subscription")
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	_, err = sub.NextMsg(time.Nanosecond)
	require.ErrorIs(t, err, nats.ErrPermissionViolation)
	require.NoError(t, conn.Publish("refused.publish", nil))
	var logged []string
	testwait.Until(t, "the refused publish to be logged", func() ([]string, bool) {
		logged = nil
		for _, record := range logs.recordsWithMsg(t, "envoy nats async error") {
			logged = append(logged, record["error"].(string))
		}
		return logged, len(logged) > 0
	})
	require.False(t, slices.ContainsFunc(logged, func(line string) bool { return line != logged[0] }), "%q", logged)
	require.Contains(t, logged[0], `Publish to "refused.publish"`)
}

// TestDialLeavesACredentialsRefusalsToItsCaller has a server refuse the connection before it has stood and after.
// The clock of the throttled lines jumps a minute at each reading, so none is held back.
func TestDialLeavesACredentialsRefusalsToItsCaller(t *testing.T) {
	t.Parallel()
	config := func(password string) string {
		return "authorization { users: [{ user: service, password: " + password + " }] }\n"
	}
	server, url := testnats.StartConfig(t, config("another"), nil, false)
	logs := captureLogs()
	var minutes, refused, failed, connected atomic.Int64
	conn, err := Dial(t.Name(), []string{url}, func(string) (string, bool) { return "", false },
		WithCredential(nats.UserInfo("service", "service"), nil), WithConnectInBackground(), WithCredentialRefusalsUnlogged(), WithLogger(logs.logger),
		WithReconnectErrClock(func() time.Time { return time.Unix(minutes.Add(1)*60, 0) }),
		WithRedialWait(func(int, time.Duration) time.Duration { return 200 * time.Millisecond }),
		WithConnectionChanges(func(up bool, err error) {
			switch {
			case up:
				connected.Add(1)
			case AuthorizationRefused(err):
				refused.Add(1)
			default:
				failed.Add(1)
			}
		}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	await := func(what string, count *atomic.Int64, more int64) {
		t.Helper()
		enough := count.Load() + more
		testwait.Until(t, what, func() (int64, bool) { return count.Load(), count.Load() >= enough })
	}

	await("refusals for more than a second before the connection has stood", &refused, 8)
	server.Restart(t, config("service"))
	testwait.Until(t, "the connection to stand", func() (int64, bool) { return connected.Load(), connected.Load() > 0 })
	server.Stop(t)
	await("the loss of the connection and two tries at a server that is down", &failed, 3)
	server.Restart(t, config("another"))
	await("refusals of the connection that stood", &refused, 3)

	require.NotEmpty(t, logs.recordsWithMsg(t, "envoy nats reconnect attempt failed"), "no try that failed for another reason was logged")
	for _, record := range logs.records(t) {
		require.NotEqual(t, refusalLine, record["msg"])
		require.NotContains(t, strings.ToLower(fmt.Sprint(record["error"])), "authorization", "%v", record)
	}
}
