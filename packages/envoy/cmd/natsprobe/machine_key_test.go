package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
)

// A pod role whose key directory is set must not trade with a fresh key if its role key cannot be
// read: that key would not match its broker registration.
func TestNatsprobeRefusesAnUnreadablePodRoleKeyBeforeTrade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("pod-token"), 0600))
	called := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		http.Error(w, "unexpected trade", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	env := map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: tokenFile,
		cipherclient.KeyDirVar:           dir,
		cipherclient.SessionVar:          "role-session",
		cipherclient.BrokerURLVar:        server.URL,
	}
	_, _, err := credential(clock.Real(), func(name string) string { return env[name] }, "", "", false)
	require.ErrorContains(t, err, cipherclient.KeyDirVar)
	require.Empty(t, called, "the probe must not trade with a different key")
}
