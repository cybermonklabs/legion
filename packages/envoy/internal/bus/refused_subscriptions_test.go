package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
