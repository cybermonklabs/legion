//go:build natslive

package natscallout

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// TestNoNonOperatorGrantCanSourceTheNotificationStream on the nats-server of the image the hub
// deploys, as well as on v2.15.1 in process (source_test.go): under the answer of the auth
// service to a session and to each kind that serves the hub's programs, a stream that sources
// ENVOY_NOTIFICATIONS and republishes it to the
// connection's inbox is refused, and the connection reads nothing
// (requireNoGrantSourcesTheNotificationStream), while the measurement job's grant before it
// configured no stream reads the private message.
func TestNoNonOperatorGrantCanSourceTheNotificationStream(t *testing.T) {
	t.Parallel()
	requireNoGrantSourcesTheNotificationStream(t, func(keys testnats.CalloutKeys, static ...testnats.StaticUser) string {
		return testnats.StartHubImageServerWithCallout(t, keys, static...)
	})
}
