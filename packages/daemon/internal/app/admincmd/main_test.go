package admincmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testtransport"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var (
	admincmdTestDeadline time.Time
	admincmdTestReserve  time.Duration
)

func TestMain(m *testing.M) {
	legiontest.Hermetic()
	snapshotStartupEnvironment()
	fixtureenv.MustGuard("LEGION_GH_PATH")
	testtransport.Install()
	if deadline, ok := testwait.BinaryDeadline(); ok {
		admincmdTestDeadline, admincmdTestReserve = deadline, testwait.Margin()
		programbound.SetDeadline(deadline, testwait.DefaultSpan, admincmdTestReserve)
	}
	controllerLegionExecutable = os.Executable
	os.Exit(testpg.Main("legion_admincmd_test", func() int { return testwait.Run(m) }))
}

func TestProgramBoundsLeaveTheTestWaitReserve(t *testing.T) {
	t.Parallel()
	bound := time.Second
	programbound.Register(&bound)
	before := time.Now()
	got := programbound.Of(&bound)
	after := time.Now()
	t.Logf("TestMain's deadline %s, its reserve %s and the span %s: programbound.Of = %s, ending between %s and %s",
		admincmdTestDeadline.Format(time.RFC3339Nano), admincmdTestReserve, testwait.DefaultSpan, got,
		before.Add(got).Format(time.RFC3339Nano), after.Add(got).Format(time.RFC3339Nano))
	if admincmdTestDeadline.IsZero() {
		if got != bound {
			t.Fatalf("programbound.Of without a test deadline = %s, want the bound's own %s", got, bound)
		}
		return
	}
	reserve := admincmdTestReserve
	end := admincmdTestDeadline.Add(-reserve)
	if after.Add(testwait.DefaultSpan).Before(end) {
		if got != testwait.DefaultSpan {
			t.Fatalf("programbound.Of before the deadline limits it = %s, want the span's %s", got, testwait.DefaultSpan)
		}
		return
	}
	if before.Add(got).After(end) || after.Add(got).Before(end) {
		t.Fatalf("programbound.Of leaves a different reserve than testwait.Margin() at TestMain: its end is between %s and %s, want %s (reserve %s)",
			before.Add(got), after.Add(got), end, reserve)
	}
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
