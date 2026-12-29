package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
)

var forkReadBound = 10 * time.Second

func init() {
	programbound.Register(&forkReadBound)
}

func forkUpstreamDir(ctx context.Context, call *ghCallRecord, ownersDir string, repo ghrepo.Repository, refused error) (dir, route string, err error) {
	dir, route, err = readForkUpstream(ctx, call, ownersDir, repo)
	if err != nil {
		reason := strings.Join(strings.FieldsFunc(err.Error(), func(r rune) bool { return r == '\n' || r == '\r' }), " ")
		return "", "", fmt.Errorf("%w, and %s", refused, reason)
	}
	return dir, route, nil
}

func readForkUpstream(ctx context.Context, call *ghCallRecord, ownersDir string, repo ghrepo.Repository) (dir, route string, err error) {
	ctx, stopHangup := hangupCancels(ctx)
	defer stopHangup()
	ctx, cancel := context.WithTimeout(ctx, programbound.Of(&forkReadBound))
	defer cancel()
	token, err := forkReadToken(ownersDir, call.env["GH_CONFIG_DIR"], repo)
	if err != nil {
		return "", "", err
	}
	call.repository, call.owner = repo.String(), ghCallOwner(call.env, call.env["GH_CONFIG_DIR"], "")
	response, err := leakguard.New(leakguardOptions(leakguard.Options{OnCurl: call.curlRead(ghKindCredential)})).
		CurlGet(ctx, "repos/"+repo.String(), token, leakguard.DirectoryToken)
	if err != nil {
		return "", "", fmt.Errorf("the helper could not read %s from GitHub: %w", repo, err)
	}
	answer, err := readForkAnswer(response, repo)
	if err != nil {
		return "", "", err
	}
	return ghroute.ForkDir(ownersDir, repo, answer.Parent.FullName, answer.Source.FullName)
}

func forkReadToken(ownersDir, configDir string, repo ghrepo.Repository) (string, error) {
	if configDir == "" {
		return "", fmt.Errorf("GH_CONFIG_DIR is unset, so there is no token to read %s from GitHub with", repo)
	}
	dir := filepath.Clean(configDir)
	if filepath.Dir(dir) != filepath.Clean(ownersDir) || !ghconfig.IsOwner(filepath.Base(dir)) {
		return "", fmt.Errorf("GH_CONFIG_DIR %s is no directory of the bundle %s, so the helper does not read %s from GitHub with its token",
			configDir, ownersDir, repo)
	}
	token, err := ghconfig.DirToken(dir)
	if err != nil {
		return "", fmt.Errorf("there is no token to read %s from GitHub with: %w", repo, err)
	}
	return token, nil
}

func readForkAnswer(response leakguard.CurlResponse, repo ghrepo.Repository) (leakguard.RepositoryAnswer, error) {
	answer, err := leakguard.ReadRepositoryAnswer(response, repo.String())
	if err != nil {
		return leakguard.RepositoryAnswer{}, err
	}
	switch {
	case answer.Fork == nil:
		return leakguard.RepositoryAnswer{}, fmt.Errorf(`GitHub's answer for %s holds no "fork" field`, repo)
	case !*answer.Fork:
		return leakguard.RepositoryAnswer{}, fmt.Errorf("GitHub answers that %s is no fork, so no repository it was forked from answers for it", repo)
	}
	return answer, nil
}
