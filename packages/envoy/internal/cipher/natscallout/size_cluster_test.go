//go:build unix

package natscallout

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

func TestLoginSizeLongestListSignsIn(t *testing.T) {
	t.Parallel()
	const signInWait = 30
	largest := config.NATSServiceKind(largestSubject.kind)
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.CalloutAccountsConfig(keys, testnats.CalloutAccounts{JetStream: "JETSTREAM", Clients: "CLIENTS"})
	timeout := fmt.Sprintf("timeout: %d\n", testnats.CalloutAuthTimeout)
	require.Equal(t, 1, strings.Count(hub, timeout), "the hub's config sets its sign-in timeout in another form")
	hub = strings.Replace(hub, timeout, fmt.Sprintf("timeout: %d\n", signInWait), 1)
	_, url := testnats.StartConfig(t, "server_tags: [\""+containmentTag+"\"]\n"+hub, []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
	r := newSizeRig(t, url, keys, largest)
	longest := r.longestAccepted(t)
	startServiceWith(t, r.listing(t, longest), r.deps, Decide)
	began := time.Now()
	client, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, string(largest)+"-token"), nats.Timeout(signInWait*time.Second), nats.NoReconnect())
	require.NoError(t, err, "the hub refused the largest answer for %d projects", longest)
	t.Cleanup(client.Close)
	t.Logf("%s signed in with %d projects in %s", largest, longest, time.Since(began))
	require.Equal(t, "CLIENTS", testnats.ConnAccount(t, client))
	_, err = start(t.Context(), r.listing(t, longest+1), r.deps, Decide)
	require.ErrorContains(t, err, "the limit is 838860 bytes", "the service started with %d projects", longest+1)
}
