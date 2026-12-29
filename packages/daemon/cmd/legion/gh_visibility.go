package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
)

var visibilityAnswerBound = 15 * time.Second

func init() {
	programbound.Register(&visibilityAnswerBound)
}

func sharedCheckVisibilityRead(argv []string, env map[string]string) (ghrepo.Repository, bool) {
	repo, ok := visibilityReadRepository(env)
	if !ok || !slices.Equal(argv, leakguard.VisibilityReadArgs(env[leakguard.VisibilityReadVar])) {
		return ghrepo.Repository{}, false
	}
	return repo, true
}

func visibilityReadRepository(env map[string]string) (ghrepo.Repository, bool) {
	slug := env[leakguard.VisibilityReadVar]
	if slug == "" {
		return ghrepo.Repository{}, false
	}
	repo, err := ghrepo.Parse(leakguard.VisibilityReadVar, slug)
	return repo, err == nil
}

var parentLookupUnset = []string{"GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", leakguard.VisibilityReadVar}

func sharedCheckParentLookup(argv []string, env map[string]string) (ghrepo.Repository, bool) {
	if len(argv) < 4 || env["GH_HOST"] != "github.com" {
		return ghrepo.Repository{}, false
	}
	slug, ok := strings.CutPrefix(argv[3], "repos/")
	if !ok || !slices.Equal(argv, leakguard.ParentLookupArgs(slug)) {
		return ghrepo.Repository{}, false
	}
	for _, name := range parentLookupUnset {
		if _, set := env[name]; set {
			return ghrepo.Repository{}, false
		}
	}
	repo, err := ghrepo.Parse("the shared check's parent lookup", slug)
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

func answerVisibilityRead(ctx context.Context, environ []string, repo ghrepo.Repository, stdout, stderr io.Writer, call *ghCallRecord) int {
	call.guardReads(repo, ghGuardReadEnviron(environ))
	if status, ok := signalled(ctx); ok {
		return status
	}
	bounded, cancel := context.WithTimeout(ctx, programbound.Of(&visibilityAnswerBound))
	defer cancel()
	var reading sync.Once
	onRead := func(repo ghrepo.Repository, childEnv []string) {
		reading.Do(func() {
			call.guardRepository(repo, childEnv)
			call.startReporting()
		})
	}
	visibility, err := leakguard.New(leakguardOptions(leakguard.Options{
		OnCurl: call.curlRead(ghKindGuardRead), GhRead: ghGuardRead(call.env, call.relays, onRead), Env: environ,
	})).FreshVisibility(bounded, repo.String())
	if status, ok := signalled(ctx); ok {
		return status
	}
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, visibility)
	return 0
}

func answerParentLookup(ctx context.Context, started time.Time, environ []string, wrapper string, argv []string, repo ghrepo.Repository, stdout, stderr io.Writer, call *ghCallRecord) int {
	call.guardReads(repo, environ)
	if status, ok := signalled(ctx); ok {
		return status
	}
	read, err := ghRecordReadChild(environ, wrapper, repo, call.relays)
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 1
	}
	call.guardRepository(repo, read.Env)
	bound := programbound.Of(&visibilityAnswerBound)
	bounded, cancel := context.WithDeadline(ctx, started.Add(bound))
	defer cancel()
	child := exec.CommandContext(bounded, read.Program, argv...)
	child.Env = read.Env
	child.Stdout, child.Stderr = stdout, stderr
	killed := procgroup.Configure(child)
	call.startReporting()
	if err := child.Start(); err != nil {
		if status, ok := signalled(ctx); ok {
			return status
		}
		if errors.Is(err, context.DeadlineExceeded) {
			ghroute.PrintRefusal(stderr, parentLookupNotStarted(bound))
			return 1
		}
		ghroute.PrintRefusal(stderr, ghRunError(read.Program, err))
		return 1
	}
	err = child.Wait()
	if status, ok := signalled(ctx); ok {
		return status
	}
	if killed() {
		ghroute.PrintRefusal(stderr, parentLookupStopped(bound))
		return 1
	}
	status, err := ghRunStatus(read.Program, err)
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
	}
	return status
}

func parentLookupNotStarted(bound time.Duration) error {
	return fmt.Errorf("the shared check's parent lookup reached its bound of %d ms, counted from the start of this call, before gh started, so gh was not started and the lookup answers nothing", bound.Milliseconds())
}

func parentLookupStopped(bound time.Duration) error {
	return fmt.Errorf("the shared check's parent lookup reached its bound of %d ms, counted from the start of this call, so its gh was stopped and the lookup answers nothing", bound.Milliseconds())
}
