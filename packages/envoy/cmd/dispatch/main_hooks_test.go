//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/githubrateevents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestATestBuildReadsTheGitHubRateFirstRunAndRefusesOneThatIsNoDurationAboveZero(t *testing.T) {
	saved := githubRateFirstAfterBuild
	t.Cleanup(func() { githubRateFirstAfterBuild = saved })
	for value, want := range map[string]time.Duration{"": 0, "3s": 3 * time.Second} {
		githubRateFirstAfterBuild = value
		var build buildOptions
		if err := build.readTestSettings(); err != nil || build.holds.rateFirst != want {
			t.Errorf("a test build with main.githubRateFirstAfterBuild=%q: first run after %s, err %v; want %s", value, build.holds.rateFirst, err, want)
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

func TestATestBuildsFirstGitHubRatePassMovesNoLaterPass(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 3, 42, 10, 0, time.UTC)
	minute := func(m int) time.Time { return time.Date(2026, 12, 19, 3, m, 0, 0, time.UTC) }
	passes := []time.Time{start.Add(time.Second), minute(43), minute(44)}
	fake := clocktest.New(start)
	var read []time.Time
	pass := githubrateevents.NewPass(githubrateevents.Config{
		Identity:    githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: start.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes: func() []githubrateevents.Scope {
			return []githubrateevents.Scope{githubrateevents.NoneScope(githubrateevents.ProgramDispatch)}
		},
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			var payload githubrateevents.Payload
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
				return err
			}
			if !payload.Leaving {
				read = append(read, payload.ReadAt)
			}
			return nil
		},
		Log: slog.New(slog.DiscardHandler), Clock: fake,
	})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		testHolds{rateFirst: time.Second, rateClock: fake}.beforeRateRun(ctx, pass)
		pass.RunEvery(ctx, githubrateevents.Interval)
	}()
	for i, at := range passes {
		fake.AwaitArmedAt(t, fmt.Sprintf("pass %d of the run", i+1), at)
		fake.Set(at)
	}
	fake.AwaitArmed(t, "the pass after the last the test reads", 1)
	cancel()
	<-ran
	if !slices.EqualFunc(read, passes, time.Time.Equal) {
		t.Fatalf("the run's passes read at %v, want %v", read, passes)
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
	out, err := dispatchCommand(t, binary, nil, "settings").CombinedOutput()
	if err != nil || strings.Contains(string(out), "Build=") {
		t.Fatalf("a production Dispatch given values for the test settings: %v, want it to run and name none of them:\n%.2000s", err, out)
	}
}
