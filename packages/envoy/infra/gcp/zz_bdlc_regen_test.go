package gcp_test

// Throwaway generator (bdlc-y12, row 14726): writes cloud-config.golden as
// TestCloudConfigRendersTheListenersBrokerCheck defines it. Deleted after use.

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func TestBdlcRegenCloudConfig(t *testing.T) {
	if os.Getenv("BDLC_REGEN") != "1" {
		t.Skip("BDLC_REGEN unset")
	}
	_, unset, err := gcp.CloudConfigOf(exampleArgs())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile("testdata/cloud-config.golden", []byte(unset), 0o644))
}
