//go:build unix

package topology_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestApplyMakesOnlyTheSelectedStore(t *testing.T) {
	const selected = "KV_actorcheck_replay"
	hub := startHub(t, calloutBinary(t), false)
	var stdout, stderr bytes.Buffer
	exit := command.Command(testwait.Context(t), hub.args("apply", "--store", selected), &stdout, &stderr)
	require.Zero(t, exit, "%s", &stderr)
	info, err := hub.admin.StreamInfo(selected)
	require.NoError(t, err)
	require.Equal(t, selected, info.Config.Name)
	account, err := hub.admin.AccountInfo()
	require.NoError(t, err)
	require.Equal(t, 1, account.Streams, "while applying only %s, the command wrote:\n%s", selected, &stdout)
}

func TestApplyRefusesAnInvalidStoreBeforeConnecting(t *testing.T) {
	for _, selected := range []string{"", "KV_missing", "KV_actorcheck_replay*"} {
		var stdout, stderr bytes.Buffer
		args := []string{"apply", "--servers", "nats://127.0.0.1:1", "--token-file", "missing-token", "--store", selected}
		exit := command.Command(testwait.Context(t), args, &stdout, &stderr)
		require.Equal(t, 2, exit, "--store %q: %s", selected, &stderr)
		require.Contains(t, stderr.String(), "--store must name one declared stream")
		require.Empty(t, stdout.String())
	}
}
