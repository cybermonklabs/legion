package bus_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestABackgroundConnectionBacksOffFromAServerThatKeepsRefusingIt(t *testing.T) {
	t.Parallel()
	stranger, _ := testnats.User(t)
	_, admitted := testnats.User(t)
	type redial struct {
		pass int
		wait time.Duration
	}
	redials := make(chan redial, 64)
	conn, err := bus.Dial("refused-redial-test", []string{testnats.StartNkeyAuthorized(t, admitted)}, testnats.SeedOnly(stranger),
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
