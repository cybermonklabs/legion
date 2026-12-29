package leakguard

import (
	"fmt"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	fixtureenv.MustGuard(PrepushStraceVar, "LEGION_PREPUSH_FIXTURE")
	os.Exit(runWithTempDirs(m))
}

const PrepushStraceVar = "LEGION_PREPUSH_STRACE"

var PrepushHarnessDir string

func runWithTempDirs(m *testing.M) int {
	dir, err := os.MkdirTemp("", "legion-leakguard-role-state")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	roleStateBase = dir
	harness, err := os.MkdirTemp("", "legion-leakguard-prepush-harness")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(harness)
	PrepushHarnessDir = harness
	return testwait.Run(m)
}
