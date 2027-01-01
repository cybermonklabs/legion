package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotbuild"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
)

// mergeBotNewStagingTester is DISPATCH_MERGE_BOT_NEW_STAGING_TESTER: the tester of each new
// staging, github unless it names build.
func mergeBotNewStagingTester(env settingValues) (string, error) {
	switch v := strings.TrimSpace(env.get("DISPATCH_MERGE_BOT_NEW_STAGING_TESTER")); v {
	case "", mergebot.TesterGitHub:
		return mergebot.TesterGitHub, nil
	case mergebot.TesterBuild:
		return mergebot.TesterBuild, nil
	default:
		return "", fmt.Errorf("DISPATCH_MERGE_BOT_NEW_STAGING_TESTER: %q is neither github nor build", v)
	}
}

// mergeBotBuildTester reads the build-service tester's settings file that
// DISPATCH_MERGE_BOT_BUILD_TESTER_FILE names. A file that leaves a name of the build service unset
// refuses startup, and so does the build tester chosen with no file.
func mergeBotBuildTester(env settingValues, tester string) (*mergebotbuild.Loaded, error) {
	path := strings.TrimSpace(env.get("DISPATCH_MERGE_BOT_BUILD_TESTER_FILE"))
	if path == "" {
		if tester == mergebot.TesterBuild {
			return nil, errors.New("DISPATCH_MERGE_BOT_BUILD_TESTER_FILE: unset, and DISPATCH_MERGE_BOT_NEW_STAGING_TESTER is build")
		}
		return nil, nil
	}
	loaded, err := mergebotbuild.LoadConfig(path)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_BUILD_TESTER_FILE: %w", err)
	}
	return &loaded, nil
}

// withBuildTester gives the bot the build-service tester that boot's settings name. A tester
// whose clients cannot be built is left out and logged; a bot set to the build tester then starts
// no staging, and none starts on GitHub's tester in its place.
func withBuildTester(bot *mergebot.Bot, boot bootConfig, journal *mergebotstore.Store) {
	bot.NewStagingTester = boot.MergeBotNewStagingTester
	if boot.MergeBotBuildTester == nil {
		return
	}
	tester, err := mergebotbuild.NewTester(context.Background(), *boot.MergeBotBuildTester, journal, slog.Default())
	if err != nil {
		slog.Default().Error("dispatch: merge bot: the build-service tester could not be built; no build-service staging starts", "error", err)
		return
	}
	tester.MainRunsAt = journal.MainBuildRunsAt
	bot.BuildTester = tester
}
