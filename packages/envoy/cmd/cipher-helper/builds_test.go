package main

import (
	"flag"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

const helperTestTag = "legion-envoy-v9.9.9"

func stampedHelperCommand() cmdtest.Command {
	return cmdtest.Command{Name: "stamped", Flags: []string{
		"-ldflags", "-X github.com/sjawhar/envoy/internal/buildversion.tag=" + helperTestTag,
	}}
}

func buildStampedHelper(t testing.TB) string {
	t.Helper()
	return cmdtest.BuildCommand(t, stampedHelperCommand())
}

// runHelperTests runs the package's tests through cmdtest.Run. Before them it starts the stamped
// build when the run selects one of stampedConsumers, the tests of this platform's build that link
// it, and it joins that build before Run removes its directory. A registration copy takes its role
// before this harness is entered.
func runHelperTests(m *testing.M, stampedConsumers ...string) int {
	flag.Parse()
	return cmdtest.Run(func() int {
		if slices.ContainsFunc(stampedConsumers, cmdtest.SelectedTopLevel) {
			defer cmdtest.StartBuild(stampedHelperCommand())()
		}
		return m.Run()
	})
}
