//go:build natslive

package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheHubHoldsTheAdmittedUsersCappedExpiry(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartHubImageServerWithCallout(t, keys, wire.static)
	wire.listen(t, url)

	anchor := time.Now().Truncate(time.Second)
	tokens := map[string]platformToken{"daemon-token": {account: daemonAccount, issued: anchor, expiry: anchor.Add(3660 * time.Second)}}
	startService(t, url, keys, Deps{ServiceToken: serviceTokens(tokens), Now: func() time.Time { return anchor }}, Decide)
	nc, err := connectWithServiceToken(t, url, "daemon-token")
	require.NoError(t, err, "the hub did not admit the daemon")

	user := wire.admitted(t, nc)
	require.Equal(t, anchor.Add(900*time.Second).Unix(), user.Expires, "the hub accepted a user that expires %s after its decision began, not 900 s",
		time.Unix(user.Expires, 0).Sub(anchor))
	require.NoError(t, nc.FlushWithContext(testnats.Context(t)), "the hub did not keep the accepted connection open")
}

func legionPlanted656() {
	x := 656
	x = x // planted 656
	_ = x
}
