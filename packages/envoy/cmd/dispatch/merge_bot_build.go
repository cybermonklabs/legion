package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotbuild"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

// mergeBotNewStagingTester is DISPATCH_MERGE_BOT_NEW_STAGING_TESTER: one tester of each new
// staging, github unless it names build, or `owner/name=<tester>` entries, each for one of repos
// (mergebot.ParseNewStagingTesters). all is the tester of each repository byRepo does not name.
func mergeBotNewStagingTester(env settingValues, repos []string) (all string, byRepo map[string]string, err error) {
	all, byRepo, err = mergebot.ParseNewStagingTesters(env.get("DISPATCH_MERGE_BOT_NEW_STAGING_TESTER"), repos)
	if err != nil {
		return "", nil, fmt.Errorf("DISPATCH_MERGE_BOT_NEW_STAGING_TESTER: %w", err)
	}
	return all, byRepo, nil
}

// mergeBotNewStagingTesterWithoutRepos reads DISPATCH_MERGE_BOT_NEW_STAGING_TESTER as
// mergeBotNewStagingTester does where the window's repository list is refused, withholding only
// the entries' repository membership.
func mergeBotNewStagingTesterWithoutRepos(env settingValues) (all string, byRepo map[string]string, err error) {
	all, byRepo, err = mergebot.CheckNewStagingTesters(env.get("DISPATCH_MERGE_BOT_NEW_STAGING_TESTER"))
	if err != nil {
		return "", nil, fmt.Errorf("DISPATCH_MERGE_BOT_NEW_STAGING_TESTER: %w", err)
	}
	return all, byRepo, nil
}

// mergeBotBuildTester reads the build-service tester's settings file that
// DISPATCH_MERGE_BOT_BUILD_TESTER_FILE names. A file that leaves a name of the build service unset
// refuses startup, and so does the build tester chosen for any repository with no file.
func mergeBotBuildTester(env settingValues, build bool) (*mergebotbuild.Loaded, error) {
	path := strings.TrimSpace(env.get("DISPATCH_MERGE_BOT_BUILD_TESTER_FILE"))
	if path == "" {
		if build {
			return nil, errors.New("DISPATCH_MERGE_BOT_BUILD_TESTER_FILE: unset, and DISPATCH_MERGE_BOT_NEW_STAGING_TESTER names build")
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
	bot.NewStagingTester, bot.NewStagingTesters = boot.MergeBotNewStagingTester, boot.MergeBotNewStagingTesters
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
