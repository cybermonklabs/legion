//go:build linux

package executor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	toolwrapBinEnv = "LEGION_TEST_TOOLWRAP"
	reaperBinEnv   = "LEGION_TEST_TOOLREAP"
)

var (
	toolwrapBin string
	reaperBin   string
)

func TestMain(m *testing.M) {
	path, cleanup, err := resolveToolwrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	toolwrapBin = path
	reaper, reaperCleanup, err := resolveBinary(reaperBinEnv, ReaperName, "github.com/sjawhar/legion/daemon/cmd/legion-toolreap")
	if err != nil {
		cleanup()
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	reaperBin = reaper
	code := testwait.Run(m)
	reaperCleanup()
	cleanup()
	os.Exit(code)
}

// resolveBinary finds a helper binary the way the test rule names it: an absolute path is used
// as given, a relative one is a runfile, and with neither the binary is built from source. It
// never skips: a test that cannot find its binary fails with the build's own error.
func resolveBinary(env, name, pkg string) (string, func(), error) {
	if named := os.Getenv(env); named != "" {
		if filepath.IsAbs(named) {
			return named, func() {}, nil
		}
		path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), named)
		return path, func() {}, err
	}
	dir, err := os.MkdirTemp("", "legion-"+name+"-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, name)
	build := exec.Command("go", "build", "-o", path, pkg)
	if output, err := build.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("build %s: %v\n%s", name, err, output)
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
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
	build := exec.Command("go", "build", "-o", path, "github.com/sjawhar/legion/daemon/cmd/legion-toolwrap")
	if output, err := build.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("build %s: %v\n%s", ToolwrapName, err, output)
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}
