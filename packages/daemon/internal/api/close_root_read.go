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

// heldRootRead is GitHub's answer on each branch of recorded, a held root its architect closes:
// each branch the plan of its generation names (record.IssueBranches), with the commits it holds
// that the root's default branch lacks and the open pull requests on it, which the workflow's
// judgement of the close reads (intake.CloseRoot.Held, workflow's heldCloseRefusal). The route
// reads it before it writes anything, with the implement App's token narrowed to reading
// (appauth.Tokens.ReadToken), at the repository GitHub serves the recorded one under now
// (ghrepo.Renames.Serving): the token is minted for that owner, and GitHub's pull request list
// filters by it. GitHub answers a compare 404 when its base or its head is missing, and when the
// two have no common ancestor, so the branch's own ref decides (ghbranch.Head): a branch whose ref
// GitHub answers 404 for (ghbranch.NoBranch) holds no commit, and a compare 404 for a branch it
// holds — a missing base, such as a default branch renamed after the record took it, or no common
// ancestor — is refused 409 CLOSE_AFTER_PHASE_STARTED, as the workflow refuses a held root whose
// work ran: that branch may hold work, and a retry reads the same. The list of open pull requests
// still has to answer, so a repository the token cannot read, which answers every read 404, fails
// there rather than reading clean. Any other failure is
// answered 502 CLOSE_BRANCHES_UNREAD, and nothing is written or recorded; the plan's read failing
// is 500 RECORD_UNAVAILABLE, and a server with no token source 500
// GITHUB_TOKEN_SOURCE_UNAVAILABLE.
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
			// GitHub answers 404 when the branch is missing, when the base is missing, and when
			// the two have no common ancestor. Only a missing branch holds no commit.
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

// refusedBeforeRead judges the close of a held root as the record alone decides it, before the
// route reads GitHub (heldRootRead), and writes the refusal where there is one: the request's
// fences, a merge, a worker of the root that began a turn, an open pull request the record holds,
// a root already leaving, and the holds of its children. So a root the record refuses is answered
// its 409 whatever GitHub answers, rather than 502 CLOSE_BRANCHES_UNREAD while GitHub is down. The
// judgement carries no read, so the workflow answers a held root that the record does not refuse
// intake.CloseBranchesUnread (workflow's heldCloseRefusal), which is no refusal here: the read
// decides it. A server with no workflow (Options.Acceptance nil) judges nothing here, as
// acceptStatus judges nothing; a read of the record that fails is 500 RECORD_UNAVAILABLE.
func (s *server) refusedBeforeRead(w http.ResponseWriter, r *http.Request, fact intake.CloseRoot) bool {
	if s.acceptance == nil {
		return false
	}
	var refusal *intake.Refusal
	// One snapshot for the whole judgement, as the plan route's read (plan.go): the close's fences,
	// the plan's hold and the close's own refusals read the same record.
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
