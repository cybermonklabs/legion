//go:build natslive

package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

// On testnats.HubImage, nats-server 2.15.3, the clustered hub's, the hub admits a daemon whose
// platform token lives 3,660 seconds, the longest life the service admits a service's token with,
// with a user that expires 900 seconds after its decision began, and keeps that connection open.
// The decision's clock (Deps.Now) reads one set moment, the anchor that expiry counts from.
//
// The hub gives a test no reading of an admitted user's expiry: its connection listing has no
// such field, and the callout clears the connection's JWT before the listing could show it. So the
// test reads the user off the hub's own authorization exchange (authWire): the request the hub
// sent for the accepted connection, matched by the hub's server ID and the client ID the hub gave
// that connection, and the answer to it, signed for the user key the hub made for that connection.
// This shows the expiry the hub accepted, not the hub closing the connection at it. The negative
// control removes the cap from admit: the hub then accepts a user that lives the token's whole
// 3,660 seconds, and the test fails.
func TestTheHubHoldsTheAdmittedUsersCappedExpiry(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartImageWithCallout(t, keys, wire.static)
	wire.listen(t, url)

	anchor := time.Now().Truncate(time.Second)
	tokens := map[string]platformToken{"daemon-token": {account: daemonAccount, issued: anchor, expiry: anchor.Add(3660 * time.Second)}}
	startService(t, url, keys, Deps{ServiceToken: serviceTokens(tokens), Now: func() time.Time { return anchor }}, Decide)
	nc, err := connectWithServiceToken(t, url, "daemon-token")
	require.NoError(t, err, "the hub did not admit the daemon")

	user := wire.admitted(t, nc)
	require.Equal(t, anchor.Add(900*time.Second).Unix(), user.Expires, "the hub accepted a user that expires %s after its decision began, not 900 s",
		time.Unix(user.Expires, 0).Sub(anchor))
	require.NoError(t, nc.FlushTimeout(5*time.Second), "the hub did not keep the accepted connection open")
}
