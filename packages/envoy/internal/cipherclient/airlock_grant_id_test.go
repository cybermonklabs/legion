package cipherclient

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
)

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsessiontest.NewRig
func TestAnAirlockReleaseNamesTheGrantItReleased(t *testing.T) {
	rig := accountsessiontest.NewRig(t, sessionAccount)
	session := newAccountSession(t, rig)
	first, err := session.AirlockGrant(t.Context(), "PROFILE_A")
	require.NoError(t, err)
	second, err := session.AirlockGrant(t.Context(), "PROFILE_A")
	require.NoError(t, err)
	require.NotEmpty(t, first.GrantID, "the release names the grant the broker released")
	require.NotEqual(t, first.GrantID, second.GrantID, "each request's release names its own grant")
	for _, release := range []AirlockRelease{first, second} {
		require.NotEqual(t, release.Placeholder, release.GrantID)
		require.NotEqual(t, release.ProxyPassword, release.GrantID)
	}
}
