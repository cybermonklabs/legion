package catchuptest

import (
	"net"
	"os"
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
		starts := 0
		_, err = startProcessOn(t, binary, []string{
			catchup.NATSURLsSetting + "=nats://127.0.0.1:1", catchup.IdentitySetting + "=" + testnats.CatchupIdentity,
			catchup.NATSTokenFileSetting + "=" + token, catchup.ContextCapSetting + "=" + strconv.Itoa(ContextCap),
		}, func(t testing.TB) int {
			starts++
			if starts == 1 {
				return taken.Addr().(*net.TCPAddr).Port
			}
			return freePort(t)
		})
		require.NoError(t, err)
		require.Equal(t, 2, starts)
	})

	t.Run("a refused setting", func(t *testing.T) {
		t.Parallel()
		starts := 0
		_, err := startProcessOn(t, binary, nil, func(t testing.TB) int {
			starts++
			return freePort(t)
		})
		require.ErrorContains(t, err, "catch-up settings refused")
		require.Equal(t, 1, starts)
	})
}
