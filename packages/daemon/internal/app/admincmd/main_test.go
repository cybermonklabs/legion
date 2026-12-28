package admincmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	"github.com/sjawhar/envoy/testtransport"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	root.AddCommand(Commands(stdout, stderr, "", "")...)
	return clicmd.Execute(ctx, root, argv[1:])
}

func legionRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"legion"}, args...), &out, &stderr)
	return code, out.String(), stderr.String()
}
