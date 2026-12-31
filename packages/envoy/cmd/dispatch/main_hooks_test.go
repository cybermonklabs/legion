//go:build testhooks

package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestATestBuildReadsTheGitHubRateFirstRunAndRefusesOneThatIsNoDurationAboveZero(t *testing.T) {
	saved := githubRateFirstAfterBuild
	t.Cleanup(func() { githubRateFirstAfterBuild = saved })
	for value, want := range map[string]time.Duration{"": 0, "3s": 3 * time.Second} {
		githubRateFirstAfterBuild = value
		var build buildOptions
		if err := build.readTestSettings(); err != nil || build.githubRateFirstAfter != want {
			t.Errorf("a test build with main.githubRateFirstAfterBuild=%q: first run after %s, err %v; want %s", value, build.githubRateFirstAfter, err, want)
		}
	}
	for _, value := range []string{"soon", "0s", "-1s"} {
		githubRateFirstAfterBuild = value
		var build buildOptions
		if err := build.readTestSettings(); err == nil || !strings.Contains(err.Error(), "main.githubRateFirstAfterBuild=") {
			t.Errorf("a test build with main.githubRateFirstAfterBuild=%q: err %v, want the setting's refusal", value, err)
		}
	}
}

// TestAProductionBuildReadsNoTestSetting starts Dispatch built with no tag and with a value for each
// test setting that a test build refuses. TestAStopAServeFailureBeganEndsItsWriteByTheFailureWithStandardErrorHeld
// holds the grace, which every build sets before it reads a test setting.
func TestAProductionBuildReadsNoTestSetting(t *testing.T) {
	t.Parallel()
	settings := []string{
		"eventMarkIntervalBuild", "githubRateFirstAfterBuild", "headWriteMaxDeliveriesBuild", "headWriteRedeliverAfterBuild",
		"holdLinesBuild", "holdStopBuild", "serveFailureBuild", "stopGraceBuild",
	}
	flags := make([]string, len(settings))
	for i, setting := range settings {
		flags[i] = "-X main." + setting + "=unread"
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch-production", Flags: []string{"-ldflags", strings.Join(flags, " ")}})
	out, err := exec.CommandContext(testwait.Context(t), binary, "settings").CombinedOutput()
	if err != nil || strings.Contains(string(out), "Build=") {
		t.Fatalf("a production Dispatch given values for the test settings: %v, want it to run and name none of them:\n%.2000s", err, out)
	}
}
