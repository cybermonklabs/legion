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

var (
	mergeBotStageProfiles = []string{brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS}
	mergeBotLandProfiles  = append(slices.Clip(mergeBotStageProfiles),
		brokertokens.GITHUB_MERGE_BOT_LAND, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, brokertokens.GITHUB_DISPATCH_CHECKS)
)

func mergeBotModeProfiles(mode string) []string {
	switch mode {
	case mergebot.ModeStage:
		return mergeBotStageProfiles
	case mergebot.ModeLand, mergebot.ModeDrain:
		return mergeBotLandProfiles
	}
	return nil
}

type mergeBotWriter struct {
	grants brokertokens.Granter
	gitHub *githubapp.Client
}

var errNoMergeBotBroker = errors.New("the merge bot writes to GitHub only with the secrets broker's profiles, and no broker is configured (DISPATCH_BROKER_URL)")

func (w mergeBotWriter) Grant(ctx context.Context, profile string) (brokertokens.Grant, error) {
	if w.grants == nil {
		return brokertokens.Grant{}, errNoMergeBotBroker
	}
	return w.grants.Grant(ctx, profile)
}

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

func writingMergeBotRepos(modes mergebot.Modes, repos []string) []string {
	return slices.DeleteFunc(slices.Clone(repos), func(repo string) bool { return mergeBotModeProfiles(modes.Of(repo)) == nil })
}

func mergeBotWithoutBroker(modes mergebot.Modes, repos []string) error {
	writing := writingMergeBotRepos(modes, repos)
	if len(writing) == 0 {
		return nil
	}
	return fmt.Errorf("the merge bot of %s writes to GitHub with the secrets broker's profiles: set DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE", strings.Join(writing, ", "))
}

func openBroker(boot bootConfig, log *slog.Logger) (*brokertokens.Client, error) {
	if boot.MergeBotBroker == (brokertokens.Config{}) {
		return nil, nil
	}
	cfg := boot.MergeBotBroker
	cfg.Log = log
	return brokertokens.New(cfg)
}

func openMergeBotWriter(ctx context.Context, boot bootConfig, app *auth.AppConfig, repos []string, broker *brokertokens.Client, log *slog.Logger, options ...githubapp.Option) (mergeBotWriter, error) {
	if broker == nil {
		return mergeBotWriter{}, mergeBotWithoutBroker(boot.MergeBotModes, repos)
	}
	writing := writingMergeBotRepos(boot.MergeBotModes, repos)
	if len(writing) == 0 {
		return mergeBotWriter{}, nil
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
