package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

func TestClusteredNatsHubRouteSecretKeyIsASecretsKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		key string
		ok  bool
	}{{"route", true}, {".route", true}, {".", false}, {"..", false}, {"..route", false},
		{strings.Repeat("k", 253), true}, {strings.Repeat("k", 254), false}} {
		args := clusteredArgs()
		args.RouteAuthorization = &gcp.ClusteredHubRouteAuthorizationArgs{SecretName: "envoy-nats-route", SecretKey: row.key, Stage: "env"}
		_, err := gcp.ResolveClusteredNatsHub(args)
		if row.ok {
			require.NoError(t, err, "control: %q", row.key)
		} else {
			require.ErrorContains(t, err, "routeAuthorization.secretKey", "%q is no Secret key", row.key)
		}
	}
}
