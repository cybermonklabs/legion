package catchuptest

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestStartProcessTriesAgainOnlyWhenItsPortIsTaken(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-catchup", Dir: "../../../cmd/catchup"})

	t.Run("a taken port", func(t *testing.T) {
		t.Parallel()
		taken, err := net.Listen("tcp", ":0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = taken.Close() })
		token := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(token, []byte("token\n"), 0o600))
		ports := 0
		process := startProcessOn(t, binary, []string{
			catchup.NATSURLsSetting + "=nats://127.0.0.1:1", catchup.IdentitySetting + "=" + testnats.CatchupIdentity,
			catchup.NATSTokenFileSetting + "=" + token, catchup.ContextCapSetting + "=" + strconv.Itoa(ContextCap),
		}, func(t testing.TB) int {
			ports++
			if ports == 1 {
				return taken.Addr().(*net.TCPAddr).Port
			}
			return freePort(t)
		})
		require.Equal(t, 2, ports)
		require.Contains(t, process.Output.String(), programStarted)
	})

	t.Run("a refused setting", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command(binary)
		cmd.Env = []string{}
		process := cmdtest.Start(t, "envoy-catchup", cmd)
		require.False(t, lostItsPort(t, process))
		require.Contains(t, process.Output.String(), "catch-up settings refused")
	})
}
