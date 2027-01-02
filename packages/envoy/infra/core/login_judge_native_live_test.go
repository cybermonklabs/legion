//go:build natslive

package core_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

func TestTheNativeFileWithAJudgeOnNATSsOwnBuild(t *testing.T) {
	t.Parallel()
	for name, judge := range map[string]bool{"with": true, "without": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCalloutRig(t, false)
			rig.authorization.Users = rig.authorization.Users[1:]
			rig.authorization.Layout = natslayout.StepNative
			rig.authorization.LoginLevel, rig.authorization.LoginJudge = new(natslevel.Newest()), judge
			text := rig.render(t, true)
			level, set, err := core.LoginLevelOf([]byte(text))
			require.NoError(t, err)
			require.True(t, set)
			require.Equal(t, natslevel.Newest(), level)
			tools, _, _ := imageWget(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "nats.conf")
			require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
			server := cmdtest.Start(t, "the nats-server of NATS's own image", exec.Command(filepath.Join(tools, "nats-server"),
				"-c", path, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", filepath.Join(dir, "store")))
			server.WaitForOutput(t, "Server is ready")
			address := releaseClientAddr.FindStringSubmatch(server.Output.String())
			require.Len(t, address, 2, "no loopback client address in:\n%s", server.Output.String())
			url := "nats://" + address[1]

			rig.connectService(t, url, natslevel.Queue(natslevel.Newest()))
			judges := connectWhenUp(t, url, rig.serviceSeed)
			var heard atomic.Int64
			_, err = judges.QueueSubscribe(calloutSubject, "envoy-auth-judge", func(*natsgo.Msg) { heard.Add(1) })
			require.NoError(t, err)
			require.NoError(t, judges.FlushWithContext(testnats.Context(t)))
			client, err := testnats.ConnectSeed(t, url, "", natsgo.Token(sessionToken))
			require.NoError(t, err)
			t.Cleanup(client.Close)
			rig.requireRequests(t, 1, "the auth service answers the sign-in")
			if judge {
				testwait.Until(t, "the judge to hear the sign-in", func() (int64, bool) { return heard.Load(), heard.Load() == 1 })
				return
			}
			require.NoError(t, judges.FlushWithContext(testnats.Context(t)))
			require.Zero(t, heard.Load())
			require.ErrorIs(t, judges.LastError(), natsgo.ErrPermissionViolation)
		})
	}
}

func TestTheNativeTrialIsInThisTarget(t *testing.T) { t.Fatal("it is") }
