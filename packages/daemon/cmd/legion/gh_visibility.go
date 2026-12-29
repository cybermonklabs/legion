package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

var visibilityAnswerBound = 15 * time.Second

func init() {
	programbound.Register(&visibilityAnswerBound)
}

func visibilityReadRepository(env map[string]string) (ghrepo.Repository, bool) {
	slug := env[leakguard.VisibilityReadVar]
	if slug == "" {
		return ghrepo.Repository{}, false
	}
	repo, err := ghrepo.Parse(leakguard.VisibilityReadVar, slug)
	return repo, err == nil
}
func ghVisibilityReadChild(environ []string, wrapper string, repo ghrepo.Repository, relays *ghRelays) (leakguard.GhReadChild, error) {
	return ghRecordReadChild(ghGuardReadEnviron(environ), wrapper, repo, relays)
}

func ghGuardReadEnviron(environ []string) []string {
	if leakguard.VisibilityTokenOf(environ) == leakguard.TokenOf(environ) {
		return environ
	}
	return slices.DeleteFunc(slices.Clone(environ), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return name == "GH_TOKEN" || name == "GITHUB_TOKEN"
	})
}

func ghRecordReadChild(environ []string, wrapper string, repo ghrepo.Repository, relays *ghRelays) (leakguard.GhReadChild, error) {
	env := clicmd.EnvironmentOf(environ)
	dir := env["GH_CONFIG_DIR"]
	if ghroute.CallerToken(env) == "" {
		var err error
		if dir, err = ghroute.DirFor(env["LEGION_GH_OWNERS_DIR"], strings.ToLower(repo.Owner()), repo.Name()); err != nil {
			return leakguard.GhReadChild{}, err
		}
	}
	if _, err := relays.configs.judged(dir); err != nil {
		return leakguard.GhReadChild{}, err
	}
	gh := env["LEGION_GH_PATH"]
	childEnv, err := withGitHubUseHTTPPath(ghChildEnviron(environ, map[string]string{
		"GH_CONFIG_DIR": dir, "GH_PATH": wrapper, leakguard.RunByRealGhVar: gh, "GH_PAGER": "cat",
	}))
	if err != nil {
		return leakguard.GhReadChild{}, err
	}
	childEnv, err = relays.child(childEnv, ghKindGuardRead)
	if err != nil {
		return leakguard.GhReadChild{}, err
	}
	return leakguard.GhReadChild{Program: gh, Env: childEnv}, nil
}

func ghGuardRead(env map[string]string, relays *ghRelays, onRead func(ghrepo.Repository, []string)) func(slug string, environ []string) (leakguard.GhReadChild, error) {
	if env["LEGION_GH_PATH"] == "" {
		return nil
	}
	if _, err := ghWrapperPath(); err != nil {
		return nil
	}
	return func(slug string, environ []string) (leakguard.GhReadChild, error) {
		repo, err := ghrepo.Parse(leakguard.VisibilityReadVar, slug)
		if err != nil {
			return leakguard.GhReadChild{}, errors.New("the guard's visibility read names no repository GitHub could serve")
		}
		readEnv := clicmd.EnvironmentOf(environ)
		if err := ghUnsetRefusal(readEnv); err != nil {
			return leakguard.GhReadChild{}, err
		}
		_, wrapper, err := ghRunnable(readEnv, &relays.configs)
		if err != nil {
			return leakguard.GhReadChild{}, err
		}
		read, err := ghVisibilityReadChild(environ, wrapper, repo, relays)
		if err != nil {
			return leakguard.GhReadChild{}, err
		}
		if onRead != nil {
			onRead(repo, read.Env)
		}
		return read, nil
	}
}

func ghPrivateNodes(gh, dir string, environ []string, relays *ghRelays) func(context.Context, []byte) ([]byte, error) {
	return func(ctx context.Context, payload []byte) ([]byte, error) {
		bounded, cancel := context.WithTimeout(ctx, programbound.Of(&visibilityAnswerBound))
		defer cancel()
		env, err := relays.child(ghChildEnviron(environ, map[string]string{
			"GH_CONFIG_DIR": dir, "GH_PAGER": "cat", leakguard.RunByRealGhVar: gh,
		}), ghKindGuardRead)
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(bounded, gh, "api", "graphql", "--input", "-")
		cmd.Env = env
		cmd.Stdin = bytes.NewReader(payload)
		procgroup.Configure(cmd)
		return cmd.Output()
	}
}

func (c *ghCallRecord) guardReads(repo ghrepo.Repository, childEnv []string) {
	c.mu.Lock()
	c.kind = ghKindGuardRead
	c.mu.Unlock()
	c.command = "api"
	c.guardRepository(repo, childEnv)
}

func (c *ghCallRecord) guardRepository(repo ghrepo.Repository, childEnv []string) {
	read := clicmd.EnvironmentOf(childEnv)
	if ghroute.CallerToken(read) != "" {
		return
	}
	owner := strings.ToLower(repo.Owner())
	c.repository = owner + "/" + repo.Name()
	c.owner = ghCallOwner(read, ghRoutedDir(childEnv), owner)
	c.appSlug = ghAppSlug(read)
}
