package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

const mergeBotProfilesSetting = "DISPATCH_MERGE_BOT_PROFILES"

var mergeBotProfilePrefix = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

func mergeBotProfiles(env settingValues, repos []string) (brokertokens.MergeBotProfiles, error) {
	profiles, err := parseMergeBotProfiles(env.get(mergeBotProfilesSetting), repos, true)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", mergeBotProfilesSetting, err)
	}
	return profiles, nil
}

func mergeBotProfilesWithoutRepos(env settingValues) error {
	if _, err := parseMergeBotProfiles(env.get(mergeBotProfilesSetting), nil, false); err != nil {
		return fmt.Errorf("%s: %w", mergeBotProfilesSetting, err)
	}
	return nil
}

func parseMergeBotProfiles(raw string, repos []string, listed bool) (brokertokens.MergeBotProfiles, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	profiles := brokertokens.MergeBotProfiles{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		name, prefix, found := strings.Cut(entry, "=")
		repo, prefix := strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(prefix)
		_, named := profiles[repo]
		switch {
		case !found || repo == "":
			return nil, fmt.Errorf("entry %q: want owner/name=<prefix>", entry)
		case !listed && conflicts.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		case named:
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		case !mergeBotProfilePrefix.MatchString(prefix):
			return nil, fmt.Errorf("entry %q: the prefix %q is not capital letters and digits in words joined by single underscores, from a letter", entry, prefix)
		}
		profiles[repo] = prefix
	}
	return profiles, nil
}

type mergeBotWriter struct {
	grants brokertokens.Granter
	gitHub *githubapp.Client
	probes *mergeBrokerProbes
}

var errNoMergeBotBroker = errors.New("the merge bot writes to GitHub only with the secrets broker's profiles, and no broker is configured (DISPATCH_BROKER_URL)")

func (w mergeBotWriter) Grant(ctx context.Context, profile string) (brokertokens.Grant, error) {
	if w.grants == nil {
		return brokertokens.Grant{}, errNoMergeBotBroker
	}
	return w.grants.Grant(ctx, profile)
}

func (w mergeBotWriter) BeforeRepositoryWrite(ctx context.Context, repo string) error {
	return w.probes.beforeWrite(ctx, repo)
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
	return fmt.Errorf("the merge bot of %s writes to GitHub with the secrets broker's profiles: set DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL, DISPATCH_BROKER_CA_FILE and DISPATCH_BROKER_SERVICE_ACCOUNT", strings.Join(writing, ", "))
}

func openBroker(boot bootConfig, log *slog.Logger) (*brokertokens.Client, error) {
	if boot.MergeBotBroker == (brokertokens.Config{}) {
		return nil, nil
	}
	cfg := boot.MergeBotBroker
	if cfg.Account == "" {
		return nil, errors.New("DISPATCH_BROKER_SERVICE_ACCOUNT is unset: set it to the Google service account that the secrets broker at DISPATCH_BROKER_URL serves as dispatch-writer")
	}
	cfg.Log = log
	return brokertokens.New(cfg)
}

const (
	brokerWaitFirst = time.Second
	brokerWaitMost  = time.Minute
)

func brokerBackoff() *duty.Backoff { return &duty.Backoff{First: brokerWaitFirst, Max: brokerWaitMost} }

var errStartStopped = errors.New("the start stopped while it asked the secrets broker")

func (p *mergeBrokerProbes) askProfile(ctx context.Context, repos []string, profile string, wait bool) error {
	backoff := brokerBackoff()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w for %s: %w", errStartStopped, profile, err)
		}
		if p.unanswered == brokerStartupProbeCap {
			return errBrokerProbeCap
		}
		err := p.probe(ctx, repos, profile)
		if ctx.Err() != nil {
			return fmt.Errorf("%w for %s: %w", errStartStopped, profile, ctx.Err())
		}
		if !brokertokens.Unanswered(err) {
			return err
		}
		p.unanswered++
		if p.unanswered == brokerStartupProbeCap {
			p.capCause = err
			p.parkedAt = p.clock.Now()
			p.nextTry = p.parkedAt.Add(brokerRecoverySpacing)
			p.lastUnanswered = true
			return errBrokerProbeCap
		}
		if !wait {
			return err
		}
		pause := duty.JitteredWithin(backoff.Next())
		p.log.WarnContext(ctx, "dispatch: the secrets broker does not answer; the start waits and asks again",
			"repositories", repos, "profile", profile, "retry_in", pause, "error", err)
		_ = p.clock.Sleep(ctx, pause)
	}
}

func openMergeBotWriter(ctx context.Context, c clock.Clock, boot bootConfig, app *auth.AppConfig, repos []string, broker *brokertokens.Client, log *slog.Logger, options ...githubapp.Option) (mergeBotWriter, error) {
	probes := newMergeBrokerProbes(broker, boot.GitHubAPIBase, c, log)
	writer, err := openMergeBotWriterWith(ctx, probes, boot, app, repos, options...)
	if err == nil {
		probes.startRecovery(ctx)
	}
	return writer, err
}

func openMergeBotWriterWith(ctx context.Context, probes *mergeBrokerProbes, boot bootConfig, app *auth.AppConfig, repos []string, options ...githubapp.Option) (mergeBotWriter, error) {
	broker := probes.broker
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
		for _, named := range brokertokens.Profiles {
			needed := slices.Contains(mergeBotModeProfiles(mode), named)
			profile := boot.MergeBotProfiles.Of(repo, named)
			err := probes.askProfile(ctx, []string{repo}, profile, needed && len(refusals) == 0)
			if errors.Is(err, errStartStopped) {
				return mergeBotWriter{}, err
			}
			if errors.Is(err, errBrokerProbeCap) {
				if needed {
					probes.park(repo, profile)
				}
				continue
			}
			if err == nil {
				probes.log.InfoContext(ctx, "dispatch: merge bot profile served", "repository", repo, "profile", profile)
				continue
			}
			probes.log.WarnContext(ctx, "dispatch: merge bot profile refused", "repository", repo, "profile", profile, "error", err)
			if needed {
				refusals = append(refusals, fmt.Sprintf("%s in %s mode needs %s: %v", repo, mode, profile, err))
			}
		}
	}
	if len(refusals) > 0 {
		return mergeBotWriter{}, errors.New("the secrets broker refused a profile the merge bot needs: " + strings.Join(refusals, "; "))
	}
	gitHub, err := githubapp.New(app, probes.apiBase, append(slices.Clip(options), githubapp.WithHTTPClient(broker.HTTPClient()))...)
	if err != nil {
		return mergeBotWriter{}, err
	}
	if gitHub == nil {
		return mergeBotWriter{}, errors.New("the merge bot's writes need the GitHub App's key")
	}
	return mergeBotWriter{grants: broker, gitHub: gitHub, probes: probes}, nil
}

type mergeBotTokens struct {
	writer   mergeBotWriter
	profiles brokertokens.MergeBotProfiles
}

func (t mergeBotTokens) StagingAccess(ctx context.Context, repo string, workflows bool) (mergebot.StagingAccess, error) {
	if err := t.writer.BeforeRepositoryWrite(ctx, repo); err != nil {
		return mergebot.StagingAccess{}, err
	}
	profile := brokertokens.GITHUB_MERGE_BOT_STAGE
	if workflows {
		profile = brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS
	}
	grant, err := t.writer.Grant(ctx, t.profiles.Of(repo, profile))
	if err != nil {
		return mergebot.StagingAccess{}, err
	}
	return mergebot.StagingAccess{Token: grant.Placeholder, Proxy: &conflicts.Proxy{URL: grant.ProxyURL(), CA: string(grant.CAPEM())}}, nil
}
