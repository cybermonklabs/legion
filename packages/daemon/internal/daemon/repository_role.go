package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// repositoryRolePath is where a repository keeps its role file for role, `.legion/roles/<role>.md`:
// it is named for the role alone, so a tree's root architect and a child's architect read one file.
func repositoryRolePath(role claim.Role) string {
	return ".legion/roles/" + string(role) + ".md"
}

// repositoryRoles reads a repository's role file (repositoryRolePath), which a launch under
// `role_profile: rebuilt` composes after Legion's own role text (specs.repositoryRole,
// runtime.PromptParts.RepositoryRole): a worker's from its issue's repository at the default
// branch the issue's record names (read), and the controller's from its project's default
// repository at that repository's default branch (controller). Each read asks GitHub, as the
// implement App with a read token for the owner GitHub holds the repository under now
// (repositories.serving), for the file's own bytes at that branch (githubrest.Client.GetRaw); a 404
// is no file, and adds nothing. It is never read at an issue's branch, so a change cannot set the
// rules it is reviewed by.
//
// Every answer GitHub gives is kept, in memory, as the last good copy of that repository's file
// for that role, a missing file's among them. A read that fails in any other way — the mint, the
// call, GitHub's refusal or its rate limit — is answered from that copy, and the daemon logs one
// WARN naming the repository, the role and the error, as it does for an instructions file that no
// longer reads (instructionsCopies.refresh). With no copy kept the read fails, naming the
// repository and the role, and so does the launch, which the supervisor retries after its backoff.
// A read whose context ended is that end and never a fallback.
type repositoryRoles struct {
	tokens    appauth.Tokens
	repos     *repositories
	githubAPI string
	branches  *defaultBranches
	// project is the daemon's project, and defaultRepo its default repository as Dispatch lists it,
	// "" for none (dispatch.HTTPClient.ProjectDefaultRepo).
	project     string
	defaultRepo func(ctx context.Context, project string) (string, error)
	log         *slog.Logger

	mu sync.Mutex
	// kept is the last text GitHub answered for each repository's role file, by its lowercased
	// repository and its role (roleFileKey), "" for a file GitHub answered missing; and, under
	// controllerRoleKey, the controller's last answer.
	kept map[string]string
}

// controllerRoleKey keeps the controller's last answer (repositoryRoles.controller): the reads of
// its project's default repository and that repository's default branch come before any read of a
// file, so the copy a failure of one of those falls back to is not one repository's.
const controllerRoleKey = "the controller"

// newRepositoryRoles is the reader of role files under githubAPI, GitHub's REST root ("" is
// https://api.github.com), minting through tokens for the repository repos serves each one under,
// the controller's default branch read through branches and its repository through defaultRepo
// for project.
func newRepositoryRoles(tokens appauth.Tokens, repos *repositories, githubAPI string, branches *defaultBranches, project string,
	defaultRepo func(ctx context.Context, project string) (string, error), log *slog.Logger) *repositoryRoles {
	return &repositoryRoles{tokens: tokens, repos: repos, githubAPI: githubAPI, branches: branches, project: project, defaultRepo: defaultRepo,
		log: log, kept: map[string]string{}}
}

// roleFileKey is the key kept holds repo's role file for role under.
func roleFileKey(repo ghrepo.Repository, role claim.Role) string {
	return strings.ToLower(repo.String()) + " " + string(role)
}

// read is repo's role file for role at branch: specs.roleFile, at a worker's launch, given the
// issue's repository and the default branch its record names.
func (r *repositoryRoles) read(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (string, error) {
	key := roleFileKey(repo, role)
	text, err := r.fetch(ctx, repo, branch, role)
	switch {
	case err == nil:
		r.keep(key, text)
		return text, nil
	case ctx.Err() != nil:
		return "", err
	}
	return r.fallBack(key, repo.String(), role, err)
}

// controller is the controller's role file: specs.controllerRoleFile, and the controller secret's
// answer to `legion controller start` (api.Options.ControllerRoleFile). It is the file of the
// project's default repository as Dispatch lists it, at that repository's default branch as GitHub
// names it (defaultBranches.Named), and "" for a project with no default repository, which reads
// nothing of GitHub. A failed read of Dispatch's list or of the default branch is answered from the
// controller's last answer, as read answers a failed read of a file.
func (r *repositoryRoles) controller(ctx context.Context) (string, error) {
	repo, branch, err := r.projectRepository(ctx)
	switch {
	case err != nil && ctx.Err() != nil:
		return "", err
	case err != nil:
		return r.fallBack(controllerRoleKey, "the default repository of project "+r.project, claim.RoleController, err)
	case repo.IsZero():
		r.keep(controllerRoleKey, "")
		return "", nil
	}
	text, err := r.read(ctx, repo, branch, claim.RoleController)
	if err != nil {
		return "", err
	}
	r.keep(controllerRoleKey, text)
	return text, nil
}

// projectRepository is the project's default repository and its default branch, the zero
// repository for a project with none.
func (r *repositoryRoles) projectRepository(ctx context.Context) (ghrepo.Repository, string, error) {
	named, err := r.defaultRepo(ctx, r.project)
	if err != nil {
		return ghrepo.Repository{}, "", fmt.Errorf("read the default repository of project %s from Dispatch: %w", r.project, err)
	}
	if named == "" {
		return ghrepo.Repository{}, "", nil
	}
	repo, err := ghrepo.Parse("the default repository of project "+r.project, named)
	if err != nil {
		return ghrepo.Repository{}, "", err
	}
	read, err := r.branches.Named(ctx, repo)
	if err != nil {
		return ghrepo.Repository{}, "", err
	}
	return repo, read.DefaultBranch, nil
}

// fetch is GitHub's answer for repo's role file for role at branch, "" for a file GitHub answers
// 404 for.
func (r *repositoryRoles) fetch(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (string, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	served := r.repos.serving(repo)
	lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return "", fmt.Errorf("mint the implement App's read token for %s: %w", served.Owner(), err)
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(r.githubAPI, served)}
	text, err := github.GetRaw(ctx, "/contents/"+repositoryRolePath(role)+"?ref="+url.QueryEscape(branch))
	var answer *githubrest.Answer
	if errors.As(err, &answer) && answer.Status == http.StatusNotFound {
		return "", nil
	}
	return text, err
}

// keep keeps text as the last good copy under key.
func (r *repositoryRoles) keep(key, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kept[key] = text
}

// fallBack answers a read of key that failed with err from the copy kept under key, logging one
// WARN naming repository, role and err, or fails naming repository and role where none is kept.
func (r *repositoryRoles) fallBack(key, repository string, role claim.Role, err error) (string, error) {
	r.mu.Lock()
	kept, held := r.kept[key]
	r.mu.Unlock()
	if !held {
		return "", fmt.Errorf("read the %s's role file of %s, of which the daemon holds no earlier read: %w", role, repository, err)
	}
	r.log.Warn("legion launch carries the repository role file the daemon last read, since reading it again failed",
		"repo", repository, "role", role, "error", err)
	return kept, nil
}
