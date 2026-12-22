package core_test

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
)

var updateGrantFixtures = flag.Bool("update", false, "rewrite the grant fixture in packages/envoy/internal/testnats/testdata")

var grantFixtureDir = filepath.Join("..", "..", "internal", "testnats", "testdata")

// testnats holds the listener's grant, which this module renders, as a fixture
// (testnats.ListenerGrantFixture), and Envoy's tests can run a process under that grant by reading
// it (testnats.ListenerGrant). The grant comes from a fixture because the envoy module cannot
// import this one, and testnats cannot import natsgrant, which builds it: natsgrant imports
// internal/bus, whose own in-package tests import testnats. The fixture must hold the grant
// rendered for testnats.MachinePlaceholder, byte for byte, so a grant change that leaves the
// fixture behind fails here; -update rewrites it.
func TestTheTestGrantFixturesAreTheRenderedGrants(t *testing.T) {
	t.Parallel()
	for name, permissions := range map[string]core.Permissions{
		testnats.ListenerGrantFixture: core.ListenerPermissions(testnats.MachinePlaceholder),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want, err := testnats.EncodeGrant(testnats.Grant{
				Publish:   testnats.GrantRules{Allow: permissions.Publish.Allow, Deny: permissions.Publish.Deny},
				Subscribe: testnats.GrantRules{Allow: permissions.Subscribe.Allow, Deny: permissions.Subscribe.Deny},
			})
			require.NoError(t, err)
			path := filepath.Join(grantFixtureDir, name)
			if *updateGrantFixtures {
				require.NoError(t, os.WriteFile(path, want, 0o644))
			}
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, string(want), string(got),
				"%s is not the grant rendered for %s; rewrite it with: go test ./core -run TestTheTestGrantFixturesAreTheRenderedGrants -update",
				path, testnats.MachinePlaceholder)
		})
	}
}
