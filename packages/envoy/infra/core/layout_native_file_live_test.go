//go:build natslive

package core_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func TestTheNativeFileStartsOnNATSsOwnBuild(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	rig.authorization.Users = rig.authorization.Users[1:]
	rig.authorization.Layout = natslayout.StepNative
	tools, _, _ := imageWget(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(rig.render(t, true)), 0o600))
	server := cmdtest.Start(t, "the nats-server of NATS's own image", exec.Command(filepath.Join(tools, "nats-server"),
		"-c", path, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", filepath.Join(dir, "store")))
	server.WaitForOutput(t, "Server is ready")
	address := releaseClientAddr.FindStringSubmatch(server.Output.String())
	require.Len(t, address, 2, "no loopback client address in:\n%s", server.Output.String())
	url := "nats://" + address[1]

	rig.connectService(t, url, "")
	client, err := testnats.ConnectSeed(t, url, "", natsgo.Token(sessionToken))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	rig.requireRequests(t, 1, "the service that signs in with the auth service's key hears the sign-in")
	answers, err := client.SubscribeSync("_INBOX.native")
	require.NoError(t, err)
	require.NoError(t, client.Publish("_INBOX.native", []byte("here")))
	answer, err := answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err, "the client that the auth service places in $G can use its right")
	require.Equal(t, "here", string(answer.Data))
}
