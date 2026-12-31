//go:build natslive

package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestTheHubHoldsTheAdmittedUsersCappedExpiry(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartHubImageServerWithCallout(t, keys, wire.static)
	wire.listen(t, url)

	now := time.Now().Truncate(time.Second)
	tokens := map[string]platformToken{"daemon-token": {account: daemonAccount, issued: now, expiry: now.Add(3660 * time.Second)}}
	startService(t, url, keys, Deps{ServiceToken: serviceTokens(tokens), Now: func() time.Time { return now }, LoginDraw: longestLoginDraw}, Decide)
	nc, err := connectWithServiceToken(t, url, "daemon-token")
	require.NoError(t, err, "the hub did not admit the daemon")

	request, user := wire.login(t, nc)
	require.EqualValues(t, 900, user.Expires-request.IssuedAt, "the hub accepted a user that expires so many seconds after its request, not 900")
	require.NoError(t, nc.FlushWithContext(testnats.Context(t)), "the hub did not keep the accepted connection open")
}
