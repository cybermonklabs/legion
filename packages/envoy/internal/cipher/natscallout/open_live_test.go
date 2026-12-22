//go:build natslive

package natscallout

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The pinned hub release lets an empty-publish user publish anywhere. The service must
// refuse that grant on the release binary as well as on the linked test server.
func TestAnEmptyAllowListIsRefusedOnThePinnedHubRelease(t *testing.T) {
	t.Parallel()
	requireAnEmptyPublishListRefused(t, func(keys testnats.CalloutKeys, static ...testnats.StaticUser) string {
		_, url := testnats.StartPinned(t, testnats.PinnedHub, testnats.CalloutConfig(keys, static...), []string{"-js"})
		conn, err := testnats.AwaitConnectSeed(t, url, keys.ServiceSeed)
		if err != nil {
			t.Fatalf("connect the authorization service to the pinned server: %v", err)
		}
		conn.Close()
		return url
	})
}
