package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// TestASuppliedTLSURLStaysValid: every listener component that takes its NATS URLs from its caller
// (host:Listener's natsUrls, host/listener.go; aws:WebhookListener's natsUrls,
// aws/webhooklistener.go; gcp:Dispatch's natsUrl, gcp/dispatch_kube.go) renders them through
// ListenerConfig.Env, and Env renders a supplied tls:// or wss:// URL into NATS_URLS as written,
// with the remote opt-in a hub's URL needs, exactly as it renders a nats:// one. The generator rows
// (gcp's TestTheVMHubEmitsPlainNATSAndNoTLS and the rest) bound what envoy-infra itself writes to
// nats://; this row is why they are a scope and not a ban: the bus serves a supplied TLS URL, with
// close_notify's lag on its loss witness (internal/bus severableDialer). It fails on an Env that
// refuses a URL for its TLS scheme.
func TestASuppliedTLSURLStaysValid(t *testing.T) {
	t.Parallel()
	for _, url := range []string{"tls://hub.internal.example:4222", "wss://hub.internal.example:443", "nats://hub.internal.example:4222"} {
		t.Run(url, func(t *testing.T) {
			t.Parallel()
			env, err := core.ListenerConfig{MachineID: "m", Port: core.DefaultListenerPort}.Env([]string{url})
			require.NoError(t, err, "Env refused a supplied URL")
			require.Equal(t, []string{"PORT=9020", "ENVOY_MACHINE_ID=m", "NATS_URLS=" + url, "ENVOY_ALLOW_REMOTE_NATS=1"}, env)
		})
	}
}
