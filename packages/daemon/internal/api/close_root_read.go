package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// heldRootRead is GitHub's answer on each branch of recorded, a held root its architect closes:
// each branch the plan of its generation names (record.IssueBranches), with the commits it holds
// that the root's default branch lacks and the open pull requests on it, which the workflow's
// judgement of the close reads (intake.CloseRoot.Held, workflow's heldCloseRefusal). The route
// reads it before it writes anything, with the implement App's token narrowed to reading
// (appauth.Tokens.ReadToken), at the repository GitHub serves the recorded one under now
// (ghrepo.Renames.Serving): the token is minted for that owner, and GitHub's pull request list
// filters by it. A branch GitHub
// answers 404 for holds no commit; its list of open pull requests still has to answer, so a
// repository the token cannot read fails there rather than reading clean. Any other failure is
// answered 502 CLOSE_BRANCHES_UNREAD, and nothing is written or recorded; the plan's read failing
// is 500 RECORD_UNAVAILABLE, and a server with no token source 500
// GITHUB_TOKEN_SOURCE_UNAVAILABLE.
func (s *server) heldRootRead(w http.ResponseWriter, r *http.Request, recorded record.Issue) (*intake.HeldRead, bool) {
	ctx := r.Context()
	if s.tokens == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", "GitHub token source is unavailable")
		return nil, false
	}
	var plan *record.StoredPlan
	if err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		plan, err = s.records.Plan(ctx, tx, recorded.Key, recorded.Generation)
		return err
	}); err != nil {
		s.logRequestFailure(r, err, "api: read the plan of a held root its architect closes", "issue", recorded.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the plan of "+recorded.Key)
		return nil, false
	}
	unread := func(err error) (*intake.HeldRead, bool) {
		s.logRequestFailure(r, err, "api: read the branches of a held root its architect closes", "issue", recorded.Key, "repo", recorded.GitHubRepo)
		s.writeFailure(w, r, http.StatusBadGateway, "CLOSE_BRANCHES_UNREAD", fmt.Sprintf(
			"could not read the branches of %s on GitHub, which decide whether none of its work ran: %v; nothing was written or recorded; close again", recorded.Key, err))
		return nil, false
	}
	recordedRepo, err := ghrepo.Parse("the GitHub repository of "+recorded.Key, recorded.GitHubRepo)
	if err != nil {
		return unread(err)
	}
	repository := s.serving(recordedRepo)
	lease, err := s.tokens.ReadToken(ctx, appauth.Implement, repository.Owner(), []string{repository.Name()})
	if err != nil {
		return unread(fmt.Errorf("mint the implement App's read token for %s: %w", repository, err))
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repository)}
	read := &intake.HeldRead{}
	for _, branch := range record.IssueBranches(recorded.Key, plan) {
		comparison, err := github.Compare(ctx, recorded.DefaultBranch, branch)
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.Status == http.StatusNotFound {
			comparison, err = githubrest.Comparison{}, nil
		}
		if err != nil {
			return unread(fmt.Errorf("compare %s with %s in %s: %w", branch, recorded.DefaultBranch, repository, err))
		}
		pulls, err := github.OpenPullRequestsOn(ctx, repository.Owner(), branch)
		if err != nil {
			return unread(fmt.Errorf("list the open pull requests on %s in %s: %w", branch, repository, err))
		}
		shown := intake.BranchRead{Branch: branch, Ahead: comparison.AheadBy}
		for _, pull := range pulls {
			shown.OpenPullRequests = append(shown.OpenPullRequests, pull.Number)
		}
		read.Branches = append(read.Branches, shown)
	}
	return read, true
}
