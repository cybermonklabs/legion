package executor

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"golang.org/x/sys/unix"
)

// toolwrapBinEnv names the legion-toolwrap binary a run supplies: under Bazel, the runfile path
// of //packages/daemon/cmd/legion-toolwrap (relative to TEST_SRCDIR); for TestToolIdentity's root
// helper, the absolute path its parent resolved. Unset, TestMain builds the binary.
const toolwrapBinEnv = "LEGION_TEST_TOOLWRAP"

// toolwrapBin is the legion-toolwrap binary every executor of these tests starts its tools under.
var toolwrapBin string

func TestMain(m *testing.M) {
	if ready := os.Getenv("LEGION_TEST_NONDUMPABLE_READY"); ready != "" {
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(ready, nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	path, cleanup, err := resolveToolwrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	toolwrapBin = path
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// resolveToolwrap is the binary toolwrapBinEnv names, or one built from this checkout into a
// directory cleanup removes.
func resolveToolwrap() (string, func(), error) {
	if named := os.Getenv(toolwrapBinEnv); named != "" {
		if filepath.IsAbs(named) {
			return named, func() {}, nil
		}
		path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), named)
		return path, func() {}, err
	}
	dir, err := os.MkdirTemp("", "legion-toolwrap-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, ToolwrapName)
	build := exec.Command("go", "build", "-o", path, "github.com/sjawhar/legion/daemon/cmd/legion-toolwrap")
	if output, err := build.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("build %s: %v\n%s", ToolwrapName, err, output)
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}
