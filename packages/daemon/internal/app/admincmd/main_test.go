package admincmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testtransport"

	"github.com/cybermonklabs/legion/packages/daemon/internal/app/legiontest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	legiontest.Hermetic()
	snapshotStartupEnvironment()
	fixtureenv.MustGuard("LEGION_GH_PATH")
	testtransport.Install()
	if deadline, ok := testwait.BinaryDeadline(); ok {
		programbound.SetDeadline(deadline, testwait.DefaultSpan)
	}
	controllerLegionExecutable = os.Executable
	os.Exit(testpg.Main("legion_admincmd_test", func() int { return testwait.Run(m) }))
}

func run(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	root := clicmd.Root(argv[0], os.Stdin, stdout, stderr)
	root.AddCommand(Commands(stdout, stderr, "")...)
	return clicmd.Execute(ctx, root, argv[1:])
}

func legionRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"legion"}, args...), &out, &stderr)
	return code, out.String(), stderr.String()
}
