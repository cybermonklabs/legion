package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// Bound the entire fork lookup so Git does not wait indefinitely for metadata.
var forkReadBound = 10 * time.Second

const gitCredentialConfigDir = "LEGION_GIT_CREDENTIAL_CONFIG_DIR"

type gitForkSource struct {
	name, dir  string
	socketOnly bool
	observe    func(*leakguard.Options)
	finish     func(int)
}

func init() {
	programbound.Register(&forkReadBound)
}

// A fork may use its served parent's or source's Git credential. If metadata
// cannot establish that route, report why without returning a credential.
func forkUpstreamDir(ctx context.Context, ownersDir string, repo ghrepo.Repository, refused error, source gitForkSource) (dir, route string, err error) {
	dir, route, err = readForkUpstream(ctx, ownersDir, repo, source)
	if err != nil {
		// A line break in the reason, such as one of curl's own, would make git show the refusal
		// as two lines.
		reason := strings.Join(strings.FieldsFunc(err.Error(), func(r rune) bool { return r == '\n' || r == '\r' }), " ")
		return "", "", fmt.Errorf("%w, and %s", refused, reason)
	}
	return dir, route, nil
}

// Closing the pane cancels the GitHub read and stops its process group.
func readForkUpstream(ctx context.Context, ownersDir string, repo ghrepo.Repository, source gitForkSource) (dir, route string, err error) {
	ctx, stopHangup := hangupCancels(ctx)
	defer stopHangup()
	ctx, cancel := context.WithTimeout(ctx, programbound.Of(&forkReadBound))
	defer cancel()
	var response leakguard.CurlResponse
	if source.socketOnly {
		response, err = readForkViaSession(ctx, repo)
	} else {
		token, tokenErr := forkReadToken(ownersDir, source, repo)
		if tokenErr != nil {
			return "", "", tokenErr
		}
		var options leakguard.Options
		if source.observe != nil {
			source.observe(&options)
		}
		response, err = leakguard.New(leakguardOptions(options)).CurlGet(ctx, "repos/"+repo.String(), token, leakguard.DirectoryToken)
	}
	if err != nil {
		return "", "", fmt.Errorf("the helper could not read %s from GitHub: %w", repo, err)
	}
	answer, err := readForkAnswer(response, repo)
	if err != nil {
		return "", "", err
	}
	return ghroute.ForkDir(ownersDir, repo, answer.Parent.FullName, answer.Source.FullName)
}

func readForkViaSession(ctx context.Context, repo ghrepo.Repository) (leakguard.CurlResponse, error) {
	guard := leakguard.New(leakguard.Options{NoDirectGitHub: true})
	response, err := guard.GhRepositoryGet(ctx, repo.String())
	if err != nil {
		return leakguard.CurlResponse{}, err
	}
	if response.Exit != 0 {
		status, _ := response.Status()
		if status < 300 || status > 599 {
			return leakguard.CurlResponse{}, fmt.Errorf("gh exited %d: %s", response.Exit, strings.TrimSpace(response.Stderr))
		}
		// gh exits nonzero on HTTP errors; the repository parser uses the HTTP response.
		response.Exit = 0
	}
	return response, nil
}

// Read only the Git bundle's token; the API session's config is not a Git credential.
func forkReadToken(ownersDir string, source gitForkSource, repo ghrepo.Repository) (string, error) {
	if source.dir == "" {
		return "", fmt.Errorf("%s is unset, so there is no token to read %s from GitHub with", source.name, repo)
	}
	dir := filepath.Clean(source.dir)
	if filepath.Dir(dir) != filepath.Clean(ownersDir) || !ghconfig.IsOwner(filepath.Base(dir)) {
		return "", fmt.Errorf("%s %s is no directory of the bundle %s, so the helper does not read %s from GitHub with its token",
			source.name, source.dir, ownersDir, repo)
	}
	token, err := ghconfig.DirToken(dir)
	if err != nil {
		return "", fmt.Errorf("there is no token to read %s from GitHub with: %w", repo, err)
	}
	return token, nil
}

// readForkAnswer is GitHub's answer to the fork read of repo, where it is a 200 that says repo is
// a fork, and an error naming the answer otherwise: each error of leakguard.ReadRepositoryAnswer,
// which reads GitHub's answer for the helper as it does for the leak guard, and then an answer
// with no "fork" field or a false one.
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
