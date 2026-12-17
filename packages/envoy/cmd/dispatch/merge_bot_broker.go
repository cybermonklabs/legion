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

// mergeBotProbedProfiles is every profile the merge bot writes with, in the order the boot asks for
// them. The boot asks for all of them whatever the mode, so stage mode's log already says whether
// land's profiles are served.
var mergeBotProbedProfiles = []string{
	brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS,
	brokertokens.GITHUB_MERGE_BOT_QUEUE, brokertokens.GITHUB_MERGE_BOT_QUEUE_WORKFLOWS,
	brokertokens.GITHUB_DISPATCH_CHECKS,
}

// mergeBotModeProfiles is the profiles mode's writes take: stage pushes stagings alone, and land
// and drain also post merge-bot and write the queue. Off and print write nothing.
func mergeBotModeProfiles(mode string) []string {
	switch mode {
	case mergebot.ModeStage:
		return mergeBotProbedProfiles[:2]
	case mergebot.ModeLand, mergebot.ModeDrain:
		return mergeBotProbedProfiles
	}
	return nil
}

// brokerGrants is the session at the secrets broker the merge bot's writes take each profile's
// grant from (brokertokens.Client).
type brokerGrants interface {
	Grant(ctx context.Context, profile string) (brokertokens.Grant, error)
}

// mergeBotWriter is what the merge bot's writes to GitHub go out with: grants, its session at the
// broker, and gitHub, an App client whose every call goes through the broker's airlock proxy with
// the grant its context carries (brokertokens.Client.HTTPClient). The zero writer refuses every
// write (errNoMergeBotBroker).
type mergeBotWriter struct {
	grants brokerGrants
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

// openMergeBotWriter is the merge bot's writer for repos, the repositories the merge window runs,
// with the App client's options. Where no repository's mode writes, it is the zero writer and the
// broker is asked nothing. Else it asks the broker once for each profile the bot writes with and
// reads each writing repository through it, logging `merge bot profile served` or `merge bot
// profile refused` for each, and refuses, naming each, a profile a repository's mode needs that
// failed; a writing mode with no broker configured is refused too.
func openMergeBotWriter(ctx context.Context, boot bootConfig, app *auth.AppConfig, repos []string, log *slog.Logger, options ...githubapp.Option) (mergeBotWriter, error) {
	var writing []string
	for _, repo := range repos {
		if mergeBotModeProfiles(boot.MergeBotModes.Of(repo)) != nil {
			writing = append(writing, repo)
		}
	}
	if len(writing) == 0 {
		return mergeBotWriter{}, nil
	}
	if boot.MergeBotBroker == (brokertokens.Config{}) {
		return mergeBotWriter{}, fmt.Errorf("the merge bot of %s writes to GitHub with the secrets broker's profiles: set DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE", strings.Join(writing, ", "))
	}
	cfg := boot.MergeBotBroker
	cfg.Log = log
	broker, err := brokertokens.New(cfg)
	if err != nil {
		return mergeBotWriter{}, err
	}
	failed := broker.Probe(ctx, boot.GitHubAPIBase, writing, mergeBotProbedProfiles)
	for _, profile := range mergeBotProbedProfiles {
		if err, refused := failed[profile]; refused {
			log.WarnContext(ctx, "dispatch: merge bot profile refused", "profile", profile, "repositories", writing, "error", err)
		} else {
			log.InfoContext(ctx, "dispatch: merge bot profile served", "profile", profile, "repositories", writing)
		}
	}
	var refusals []string
	for _, repo := range writing {
		mode := boot.MergeBotModes.Of(repo)
		for _, profile := range mergeBotModeProfiles(mode) {
			if err, refused := failed[profile]; refused {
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
// authority alone. The profiles hold a token of one repository, which GitHub alone enforces.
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
