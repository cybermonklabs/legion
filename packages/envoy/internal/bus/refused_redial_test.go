package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func TestABackgroundConnectionBacksOffFromAServerThatKeepsRefusingIt(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:example-service"
	hub := testnatscallout.Start(t, "dispatch/example-dispatch/*="+account,
		func(context.Context, string) (string, bool, time.Time, time.Time, error) {
			return "", false, time.Time{}, time.Time{}, errors.New("the hub admits no login")
		})
	_, tokenFile := testnatscallout.ServiceToken(t, account, time.Now())
	type redial struct {
		pass int
		wait time.Duration
	}
	redials := make(chan redial, 64)
	conn, err := bus.Dial("refused-redial-test", []string{hub.URL()},
		func(name string) (string, bool) { return tokenFile, name == bus.ServiceTokenFileEnvVar },
		bus.WithConnectInBackground(), bus.WithRedialWait(func(pass int, wait time.Duration) time.Duration {
			select {
			case redials <- redial{pass, wait}:
			default:
			}
			return time.Millisecond
		}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)

	for want := 1; want <= 8; want++ {
		got := testwait.Receive(t, "the next redial of a server that refuses each one", redials)
		require.Equal(t, want, got.pass, "one outage counts its redials on")
		switch {
		case want == 1:
			require.Less(t, got.wait, 100*time.Millisecond, "the first redial is prompt")
		case want < 5:
			require.GreaterOrEqual(t, got.wait, 100*time.Millisecond, "redial %d", want)
			require.Less(t, got.wait, 2*time.Second, "redial %d", want)
		default:
			require.GreaterOrEqual(t, got.wait, time.Second, "redial %d has grown", want)
			require.LessOrEqual(t, got.wait, 2*time.Second, "redial %d", want)
		}
	}
}
