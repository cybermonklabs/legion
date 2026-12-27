package pidurabletrial

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

const (
	issueStatus = "in_progress"
	issuePhase  = "testing"
)

const pricePerSearch = 0.01

const placeholderSecret = "trial-placeholder"

var prices = map[string]config.AnswerPrice{
	"anthropic/claude-opus-5-5":   {Input: 5, Output: 25, CacheWrite: 6.25, CacheRead: 0.5},
	"anthropic/claude-sonnet-5-5": {Input: 3, Output: 15, CacheWrite: 3.75, CacheRead: 0.3},
}

var bounds = config.AnswerBounds{
	Answer: 180 * time.Second, ModelCalls: 8, OutputTokens: 4000, GHCall: 30 * time.Second,
	GHOutputChars: 60000, GHCalls: 20, Concurrent: 4, DailyUSD: 50,
}

type toolConfig struct {
	Dir         string
	ModelURL    string
	Model       string
	Destination string
	Legion      string
	GH          string
	Self        string
}

func (c toolConfig) endpoint() config.AnswerEndpoint {
	return config.AnswerEndpoint{BaseURL: strings.TrimRight(c.ModelURL, "/"), Credential: config.AnswerCredential{File: filepath.Join(c.Dir, "model-key")}}
}

func (c toolConfig) price() (config.AnswerPrice, error) {
	price, ok := prices[c.Model]
	if !ok {
		return config.AnswerPrice{}, fmt.Errorf("--model %q has no price here; the priced models are %s", c.Model, strings.Join(slices.Sorted(maps.Keys(prices)), ", "))
	}
	return price, nil
}

func issueFacts() answerloop.IssueFacts {
	return answerloop.IssueFacts{
		Recorded: true, DispatchStatus: issueStatus, Phase: issuePhase, Repository: ghrepo.MustParse(repository),
		PullRequest:    &answerloop.PullRequestFacts{Number: pullRequest, State: "open", Head: prHead},
		HandoffCommits: map[claim.Role]string{claim.RoleTester: prHead},
	}
}

type toolbox struct {
	gh       ghTools
	dispatch dispatchTools
	search   webSearchTools
}

func newToolbox(cfg toolConfig, calls ghtool.Recorder, log *slog.Logger) (toolbox, error) {
	for flag, path := range map[string]string{"--dir": cfg.Dir, "--legion": cfg.Legion, "--gh": cfg.GH} {
		if !filepath.IsAbs(path) {
			return toolbox{}, fmt.Errorf("%s %q is not an absolute path", flag, path)
		}
	}
	price, err := cfg.price()
	if err != nil {
		return toolbox{}, err
	}
	bin, check, state := filepath.Join(cfg.Dir, "bin"), filepath.Join(cfg.Dir, "leak-check"), filepath.Join(cfg.Dir, "state")
	for _, dir := range []string{bin, check, state} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return toolbox{}, err
		}
	}
	forward := func(subcommand, options string) string {
		return "#!/bin/sh\nexec " + shellprefix.Literal(cfg.Self) + " " + subcommand + " --destination " + shellprefix.Literal(cfg.Destination) + options + " -- \"$@\"\n"
	}
	gh, dispatch, leakCheck := filepath.Join(bin, "gh"), filepath.Join(bin, "dispatch"), filepath.Join(check, "public-leak-check.sh")
	for path, script := range map[string]string{
		gh: forward("gh", " --gh "+shellprefix.Literal(cfg.GH)), dispatch: forward("dispatch", ""), leakCheck: "#!/bin/sh\nexit 0\n",
	} {
		if err := programfile.Write(path, os.O_TRUNC, 0o700, strings.NewReader(script)); err != nil {
			return toolbox{}, err
		}
	}
	token := filepath.Join(cfg.Dir, "dispatch-token")
	for _, path := range []string{token, cfg.endpoint().Credential.File} {
		if err := os.WriteFile(path, []byte(placeholderSecret+"\n"), 0o600); err != nil {
			return toolbox{}, err
		}
	}
	_, model, _ := strings.Cut(cfg.Model, "/")
	return toolbox{
		gh: ghTools{ghtool.Host{
			GH: gh, Legion: cfg.Legion, StateDir: state, Credential: credential, Calls: calls, Log: log, Now: time.Now,
			LeakCheck: installedCheck(leakCheck), Environ: []string{"PATH=/usr/bin:/bin", "HOME=" + state, "XDG_STATE_HOME=" + state},
		}},
		dispatch: dispatchTools{dispatchtool.Host{
			Dispatch: dispatch, BunDir: bin, URL: cfg.Destination, TokenFile: token, StateDir: state, Bounds: bounds, Calls: calls, Log: log, Now: time.Now,
		}},
		search: webSearchTools{websearch.Host{
			Endpoint: cfg.endpoint(), Model: model, Price: price, PricePerSearch: pricePerSearch, Bounds: bounds, Calls: calls, Log: log, Now: time.Now,
		}},
	}, nil
}

func credential(_ context.Context, _ string, _ claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	owner := strings.ToLower(repo.Owner())
	return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{
		owner: ghconfig.Render(placeholderSecret, string(appauth.Review), time.Now().Add(time.Hour)),
	}}, nil
}

type installedCheck string

func (c installedCheck) Check() (path, bytecodeEnv string, err error) { return string(c), "", nil }

type ghTools struct{ host ghtool.Host }

func (t ghTools) Open(ctx context.Context, agent ghtool.Agent, question string) (answerloop.Tool, error) {
	opened, err := ghtool.Open(ctx, t.host, agent, question)
	if err != nil {
		return nil, err
	}
	return ghTool{answer.GHTool{Answer: opened, Bounds: bounds}}, nil
}

type ghTool struct{ answer.GHTool }

func (t ghTool) Lookup(ctx context.Context, seq int) (ghtool.Found, error) {
	return ghtool.Lookup(ctx, t.Answer, seq, t.Bounds)
}

func (t ghTool) Close() error { return t.Answer.Close() }

type dispatchTools struct{ host dispatchtool.Host }

func (t dispatchTools) Open(session, question string, place dispatchtool.Place) (answerloop.DispatchTool, error) {
	opened, err := dispatchtool.Open(t.host, session, question, place)
	if err != nil {
		return nil, err
	}
	return opened, nil
}

type webSearchTools struct{ host websearch.Host }

func (t webSearchTools) Open(question string) (answer.WebSearch, error) {
	opened, err := websearch.Open(t.host, question)
	if err != nil {
		return nil, err
	}
	return opened, nil
}

type openTools struct {
	gh       answerloop.Tool
	dispatch answerloop.DispatchTool
	search   answer.WebSearch
}

func (b toolbox) open(ctx context.Context, agent ghtool.Agent, question string, place dispatchtool.Place) (openTools, error) {
	gh, err := b.gh.Open(ctx, agent, question)
	if err != nil {
		return openTools{}, err
	}
	dispatch, err := b.dispatch.Open(agent.Session, question, place)
	if err != nil {
		return openTools{}, errors.Join(err, gh.Close())
	}
	search, err := b.search.Open(question)
	if err != nil {
		return openTools{}, errors.Join(err, dispatch.Close(), gh.Close())
	}
	return openTools{gh: gh, dispatch: dispatch, search: search}, nil
}

func (o openTools) close() error { return errors.Join(o.dispatch.Close(), o.gh.Close()) }
