package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// mergeBotStageProfiles are the profiles a staging push takes; mergeBotLandProfiles add the
// merges' and the merge-bot check's.
var (
	mergeBotStageProfiles = []string{brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS}
	mergeBotLandProfiles  = append(slices.Clip(mergeBotStageProfiles),
		brokertokens.GITHUB_MERGE_BOT_LAND, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, brokertokens.GITHUB_DISPATCH_CHECKS)
)

// mergeBotModeProfiles is the profiles mode's writes take: stage pushes stagings alone, and land
// and drain also post merge-bot and merge. Off and print write nothing.
func mergeBotModeProfiles(mode string) []string {
	switch mode {
	case mergebot.ModeStage:
		return mergeBotStageProfiles
	case mergebot.ModeLand, mergebot.ModeDrain:
		return mergeBotLandProfiles
	}
	return nil
}

// mergeBotWriter is what the merge bot's writes to GitHub go out with: grants, its session at the
type mergeBotWriter struct {
	grants brokertokens.Granter
	gitHub *githubapp.Client
}

// errNoMergeBotBroker refuses a write of a bot that has no broker, which only stage, land and
// drain need, and which the boot refuses to start them without.
var errNoMergeBotBroker = errors.New("the merge bot writes to GitHub only with the secrets broker's profiles, and no broker is configured (DISPATCH_BROKER_URL)")

func (w mergeBotWriter) Grant(ctx context.Context, profile string) (brokertokens.Grant, error) {
	if w.grants == nil {
		return brokertokens.Grant{}, errNoMergeBotBroker
	}
	return w.grants.Grant(ctx, profile)
}

// mergeBotNeedsAppKey refuses the start where a repository of the merge window is in a mode that
// writes and app holds no private key: the window, which runs the bot, does not run without the
// key, so such a mode would leave undone what it was set for, a drain the successes it clears
// among them. Off and print start without the key, the window then off.
func mergeBotNeedsAppKey(boot bootConfig, app *auth.AppConfig) error {
	if app != nil && app.PEM != "" {
		return nil
	}
	var writing []string
	for _, repo := range boot.MergeWindowRepos {
		if mode := boot.MergeBotModes.Of(repo); mergeBotModeProfiles(mode) != nil {
			writing = append(writing, repo+" in "+mode+" mode")
		}
	}
	if len(writing) == 0 {
		return nil
	}
	return fmt.Errorf("the merge bot of %s runs only in the merge window, which needs the GitHub App private key: set the key, or set the repository's mode to off or print", strings.Join(writing, ", "))
}

func openBroker(boot bootConfig, log *slog.Logger) (*brokertokens.Client, error) {
	if boot.MergeBotBroker == (brokertokens.Config{}) {
		return nil, nil
	}
	cfg := boot.MergeBotBroker
	cfg.Log = log
	return brokertokens.New(cfg)
}

// openMergeBotWriter is the merge bot's writer for repos, the repositories the merge window runs,
func openMergeBotWriter(ctx context.Context, boot bootConfig, app *auth.AppConfig, repos []string, broker *brokertokens.Client, log *slog.Logger, options ...githubapp.Option) (mergeBotWriter, error) {
	var writing []string
	for _, repo := range repos {
		if mergeBotModeProfiles(boot.MergeBotModes.Of(repo)) != nil {
			writing = append(writing, repo)
		}
	}
	if len(writing) == 0 {
		return mergeBotWriter{}, nil
	}
	if broker == nil {
		return mergeBotWriter{}, fmt.Errorf("the merge bot of %s writes to GitHub with the secrets broker's profiles: set DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE", strings.Join(writing, ", "))
	}
	var refusals []string
	for _, repo := range writing {
		mode := boot.MergeBotModes.Of(repo)
		failed := broker.Probe(ctx, boot.GitHubAPIBase, []string{repo}, brokertokens.Profiles)
		for _, profile := range brokertokens.Profiles {
			err, refused := failed[profile]
			if !refused {
				log.InfoContext(ctx, "dispatch: merge bot profile served", "repository", repo, "profile", profile)
				continue
			}
			log.WarnContext(ctx, "dispatch: merge bot profile refused", "repository", repo, "profile", profile, "error", err)
			if slices.Contains(mergeBotModeProfiles(mode), profile) {
				refusals = append(refusals, fmt.Sprintf("%s in %s mode needs %s: %v", repo, mode, profile, err))
			}
		}
	}
	if len(refusals) > 0 {
		return mergeBotWriter{}, errors.New("the secrets broker refused a profile the merge bot needs: " + strings.Join(refusals, "; "))
	}
	gitHub, err := githubapp.New(app, boot.GitHubAPIBase, append(slices.Clip(options), githubapp.WithHTTPClient(broker.HTTPClient()))...)
	if err != nil {
		return mergeBotWriter{}, err
	}
	if gitHub == nil {
		return mergeBotWriter{}, errors.New("the merge bot's writes need the GitHub App's key")
	}
	return mergeBotWriter{grants: broker, gitHub: gitHub}, nil
}

// mergeBotTokens hands the bot each git write's access: the grant of GITHUB_MERGE_BOT_STAGE, or of
// GITHUB_MERGE_BOT_STAGE_WORKFLOWS for a write that may change a workflow file, whose placeholder
// the conflict worker pushes and fetches with through the grant's proxy, trusting the airlock's
// authority alone.
type mergeBotTokens struct{ writer mergeBotWriter }

func (t mergeBotTokens) StagingAccess(ctx context.Context, _ string, workflows bool) (mergebot.StagingAccess, error) {
	profile := brokertokens.GITHUB_MERGE_BOT_STAGE
	if workflows {
		profile = brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS
	}
	grant, err := t.writer.Grant(ctx, profile)
	if err != nil {
		return mergebot.StagingAccess{}, err
	}
	return mergebot.StagingAccess{Token: grant.Placeholder, Proxy: &conflicts.Proxy{URL: grant.ProxyURL(), CA: string(grant.CAPEM())}}, nil
}
