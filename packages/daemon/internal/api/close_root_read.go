package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// CloseRootReadCaller is the caller kind (githubrate.WithCaller) of the root close check's branch
// and pull request reads, which the daemon's rate reading counts its calls on each installation by.
const CloseRootReadCaller = "close_root_read"

func (s *server) heldRootRead(w http.ResponseWriter, r *http.Request, recorded record.Issue) (*intake.HeldRead, bool) {
	ctx := githubrate.WithCaller(r.Context(), CloseRootReadCaller)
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
		s.writeFailure(w, r, http.StatusBadGateway, intake.CloseBranchesUnread, fmt.Sprintf(
			"could not read the branches of %s on GitHub, which decide whether none of its work ran: %v; nothing was written or recorded; close again", recorded.Key, err))
		return nil, false
	}
	recordedRepo, err := ghrepo.Parse("the GitHub repository of "+recorded.Key, recorded.GitHubRepo)
	if err != nil {
		return unread(err)
	}
	repository := s.serving(recordedRepo)
	lease, err := s.tokens.ReadToken(ctx, appauth.Implement, repository.Owner())
	if err != nil {
		return unread(fmt.Errorf("mint the implement App's read token for %s: %w", repository, err))
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repository)}
	read := &intake.HeldRead{}
	for _, branch := range record.IssueBranches(recorded.Key, plan) {
		comparison, err := github.Compare(ctx, recorded.DefaultBranch, branch)
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.Status == http.StatusNotFound {
			switch _, headErr := ghbranch.Head(ctx, github, repository, branch); {
			case ghbranch.NoBranch(headErr):
				comparison, err = githubrest.Comparison{}, nil
			case headErr == nil:
				s.writeFailure(w, r, http.StatusConflict, "CLOSE_AFTER_PHASE_STARTED", fmt.Sprintf(
					"%s is held, and GitHub holds its branch %s but cannot compare it with %s (%v): %s is missing or shares no history with it, so the branch may hold work; "+
						"a tree past that ends through its workflow or a person. Nothing was written or recorded", recorded.Key, branch, recorded.DefaultBranch, err, recorded.DefaultBranch))
				return nil, false
			default:
				err = headErr
			}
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

func (s *server) refusedBeforeRead(w http.ResponseWriter, r *http.Request, fact intake.CloseRoot) bool {
	if s.acceptance == nil {
		return false
	}
	var refusal *intake.Refusal
	if err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, err = s.acceptance.CloseRootRefusal(ctx, tx, fact)
		return err
	}); err != nil {
		s.logRequestFailure(r, err, "api: judge the close of a held root before its branches are read", "issue", fact.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not judge the close of "+fact.Issue)
		return true
	}
	if refusal == nil || refusal.Code == intake.CloseBranchesUnread {
		return false
	}
	s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
	return true
}
