package executor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const toolwrapBinEnv = "LEGION_TEST_TOOLWRAP"

var toolwrapBin string

func TestMain(m *testing.M) {
	path, cleanup, err := resolveToolwrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	toolwrapBin = path
	code := testwait.Run(m)
	cleanup()
	os.Exit(code)
}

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
	build := exec.Command("go", "build", "-o", path, "github.com/cybermonklabs/legion/packages/daemon/cmd/legion-toolwrap")
	if output, err := build.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("build %s: %v\n%s", ToolwrapName, err, output)
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}
