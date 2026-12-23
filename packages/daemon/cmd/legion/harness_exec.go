package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"
)

const harnessBinary = "legion-harness"

// harnessInvocation includes Cobra's own entry points for help and shell completion.
// The companion owns the harness's help, flags and subcommand list.
func harnessInvocation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "harness" {
		return true
	}
	if len(args) < 2 {
		return false
	}
	switch args[0] {
	case "help":
		return args[1] == "harness"
	case cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return args[1] == "harness" || args[1] == "help" && len(args) > 2 && args[2] == "harness"
	default:
		return false
	}
}

func newHarnessProxy() *cobra.Command {
	return &cobra.Command{
		Use:                "harness",
		Short:              "run the agent harness: sessions kept as event logs in Postgres, served over ACP",
		DisableFlagParsing: true,
		RunE: func(_ *cobra.Command, args []string) error {
			return execHarness(append([]string{"harness"}, args...))
		},
	}
}

// Exec keeps the caller's process ID, descriptors, environment and working directory.
func execHarness(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find %s beside this executable: %w", harnessBinary, err)
	}
	path := filepath.Join(filepath.Dir(self), harnessBinary)
	if err := syscall.Exec(path, append([]string{path}, args...), os.Environ()); err != nil {
		return fmt.Errorf("exec %s: %w", path, err)
	}
	return nil
}
