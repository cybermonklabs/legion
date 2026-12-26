package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const CloseRootReadCaller = "close_root_read"

func (s *server) branchesRead(w http.ResponseWriter, r *http.Request, recorded record.Issue) (*intake.BranchesRead, bool) {
	ctx := githubrate.WithCaller(r.Context(), CloseRootReadCaller)
	if s.tokens == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", "GitHub token source is unavailable")
		return nil, false
	}
	var plan *record.StoredPlan
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if plan, err = s.records.Plan(ctx, tx, recorded.Key, recorded.Generation); err != nil {
			return err
		}
		pr, err = s.records.MergePullRequestRow(ctx, tx, recorded.Key)
		return err
	}); err != nil {
		s.logRequestFailure(r, err, "api: read the plan and the merge of a root its architect closes", "issue", recorded.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the plan and the merge of "+recorded.Key)
		return nil, false
	}
	var mergedHeads []string
	if recorded.Merge.Merged() && commitid.Valid(recorded.Merge.Head) {
		mergedHeads = append(mergedHeads, recorded.Merge.Head)
	}
	if record.IssueMerged(pr) && commitid.Valid(pr.HeadSHA) && !slices.Contains(mergedHeads, pr.HeadSHA) {
		mergedHeads = append(mergedHeads, pr.HeadSHA)
	}
	unread := func(err error) (*intake.BranchesRead, bool) {
		s.logRequestFailure(r, err, "api: read the branches of a root its architect closes", "issue", recorded.Key, "repo", recorded.GitHubRepo)
		s.writeFailure(w, r, http.StatusBadGateway, intake.CloseBranchesUnread, fmt.Sprintf(
			"could not read the branches of %s on GitHub, which decide whether work of it would be left behind: %v; nothing was written or recorded; close again", recorded.Key, err))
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
	read := &intake.BranchesRead{}
	for _, branch := range record.IssueBranches(recorded.Key, plan) {
		comparison, err := github.CompareFiles(ctx, recorded.DefaultBranch, branch)
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.Status == http.StatusNotFound {
			switch _, headErr := ghbranch.Head(ctx, github, repository, branch); {
			case ghbranch.NoBranch(headErr):
				comparison, err = githubrest.FileComparison{}, nil
			case headErr == nil:
				s.writeFailure(w, r, http.StatusConflict, "CLOSE_AFTER_PHASE_STARTED", fmt.Sprintf(
					"GitHub holds the branch %s of %s but cannot compare it with %s (%v): %s is missing or shares no history with it, so the branch may hold work; "+
						"a tree past that ends through its workflow or a person. Nothing was written or recorded", branch, recorded.Key, recorded.DefaultBranch, err, recorded.DefaultBranch))
				return nil, false
			default:
				err = headErr
			}
		}
		if err != nil {
			return unread(fmt.Errorf("compare %s with %s in %s: %w", branch, recorded.DefaultBranch, repository, err))
		}
		shown := intake.BranchRead{Branch: branch, Ahead: comparison.AheadBy}
		if shown.Ahead > 0 && len(mergedHeads) > 0 {
			if shown.Head, err = ghbranch.Head(ctx, github, repository, branch); err != nil {
				return unread(fmt.Errorf("read the head of %s in %s: %w", branch, repository, err))
			}
			if shown.InBase, err = mergedHeadHolds(ctx, github, repository, mergedHeads, shown.Head); err != nil {
				return unread(err)
			}
		}
		if shown.Ahead > 0 && !shown.InBase && len(comparison.Files) < githubrest.MaxComparedFiles {
			shown.InBase = len(comparison.Files) == 0
			if !shown.InBase {
				based, err := github.CompareFiles(ctx, branch, recorded.DefaultBranch)
				if err != nil {
					return unread(fmt.Errorf("compare %s with %s in %s: %w", recorded.DefaultBranch, branch, repository, err))
				}
				shown.InBase = len(based.Files) < githubrest.MaxComparedFiles && changesHeld(comparison.Files, based.Files)
			}
		}
		if shown.Unmerged() && shown.Head == "" {
			if shown.Head, err = ghbranch.Head(ctx, github, repository, branch); err != nil {
				return unread(fmt.Errorf("read the head of %s in %s: %w", branch, repository, err))
			}
		}
		pulls, err := github.OpenPullRequestsOn(ctx, repository.Owner(), branch)
		if err != nil {
			return unread(fmt.Errorf("list the open pull requests on %s in %s: %w", branch, repository, err))
		}
		for _, pull := range pulls {
			shown.OpenPullRequests = append(shown.OpenPullRequests, pull.Number)
		}
		read.Branches = append(read.Branches, shown)
	}
	return read, true
}

func mergedHeadHolds(ctx context.Context, github githubrest.Client, repository ghrepo.Repository, mergedHeads []string, head string) (bool, error) {
	if slices.Contains(mergedHeads, head) {
		return true, nil
	}
	for _, merged := range mergedHeads {
		if held, err := ghbranch.Holds(ctx, github, repository, merged, head); err != nil || held {
			return held, err
		}
	}
	return false, nil
}

func changesHeld(branch, base []githubrest.ComparedFile) bool {
	held := make(map[string]githubrest.ComparedFile, len(base))
	for _, file := range base {
		held[file.Filename] = file
		if file.PreviousFilename != "" {
			held[file.PreviousFilename] = githubrest.ComparedFile{Filename: file.PreviousFilename, Status: "removed"}
		}
	}
	stands := func(name, status, sha string) bool {
		file, ok := held[name]
		if status == "removed" {
			return ok && file.Status == "removed"
		}
		return ok && file.Status != "removed" && file.SHA == sha
	}
	for _, file := range branch {
		if !stands(file.Filename, file.Status, file.SHA) || file.PreviousFilename != "" && !stands(file.PreviousFilename, "removed", "") {
			return false
		}
	}
	return true
}

func (s *server) judgedBeforeRead(w http.ResponseWriter, r *http.Request, fact intake.CloseRoot, recorded record.Issue) (read, answered bool) {
	if s.acceptance == nil {
		return recorded.Phase == phase.Held, false
	}
	var refusal *intake.Refusal
	if err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, err = s.acceptance.CloseRootRefusal(ctx, tx, fact)
		return err
	}); err != nil {
		s.logRequestFailure(r, err, "api: judge the close of a root before its branches are read", "issue", fact.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("the daemon could not read its record of %s to judge this close_root, so nothing was written or recorded. The daemon's log names the cause; retry close_root", fact.Issue))
		return false, true
	}
	switch {
	case refusal == nil:
		return false, false
	case refusal.Code == intake.CloseBranchesUnread:
		return true, false
	}
	s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
	return false, true
}
