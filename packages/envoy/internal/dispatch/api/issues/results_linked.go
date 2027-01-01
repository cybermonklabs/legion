package issues

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

// to. The record route takes such a commit (refuseUnknownCommit) and keeps the repository with

// GitHub (refuseUnknownCommit, linkedRepositoryHolds). Each read is a GitHub call the record
const linkedPullRequestReads = 10

type resultCommitLookup struct {
	AsksGitHub bool `json:"-" dispatch:"private"`
	linked     *string
	heads      []delivery.AttributedHead
}

func (s *Server) LookUpResultCommit(ctx context.Context, q store.Queryer, issueKey string, repo *string, sha string) (resultCommitLookup, error) {
	if repo == nil {
		return resultCommitLookup{}, nil
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, issueKey, delivery.HeadAnswers{}, nil, nil)
	if at := slices.IndexFunc(heads, func(head delivery.AttributedHead) bool { return head.HeadSHA == sha }); at >= 0 {
		return resultCommitLookup{linked: headRepositoryOther(heads[at], *repo)}, nil
	}
	return resultCommitLookup{AsksGitHub: true, heads: heads}, err
}

// refuseUnknownCommit resolves a result's repository before its transaction opens.
func (s *Server) refuseUnknownCommit(ctx context.Context, q store.Queryer, issueKey string, repo *string, sha string) (*string, error) {
	lookup, headsErr := s.LookUpResultCommit(ctx, q, issueKey, repo, sha)
	if !lookup.AsksGitHub {
		return lookup.linked, nil
	}
	heads := lookup.heads
	held, err := s.repositoryHoldsCommit(ctx, *repo, sha)
	if err == nil && held {
		return nil, nil
	}
	if headsErr != nil {
		return nil, headsErr
	}
	unread := err != nil
	if unread {
		slog.Info("dispatch: GitHub could not say whether a recorded result's commit is held",
			append([]any{"repo", *repo, "commit", sha, "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	}
	checked := []string{*repo}
	asked := []string{*repo}
	for _, other := range otherHeadRepositories(heads, *repo) {
		asked = append(asked, other)
		held, err := s.repositoryHoldsCommit(ctx, other, sha)
		switch {
		case err != nil:
			slog.Info("dispatch: GitHub could not say whether the repository of a pull request of the issue holds a recorded result's commit",
				append([]any{"issue", issueKey, "repo", other, "commit", sha, "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
			unread = true
		case held:
			return &other, nil
		default:
			checked = append(checked, other)
		}
	}
	links, err := checkkit.Of(s.Server).LinkedRepositories(ctx, q, issueKey)
	if err != nil {
		return nil, err
	}
	var failed error
	var failedRepo string
	reads := linkedReads{left: linkedPullRequestReads}
	for _, link := range links {
		if slices.ContainsFunc(asked, func(name string) bool { return strings.EqualFold(name, link.Repo) }) {
			continue
		}
		counts, held, err := s.linkedRepositoryHolds(ctx, link, sha, &reads)
		switch {
		case err != nil:
			slog.Info("dispatch: GitHub could not say whether a linked repository holds a recorded result's commit",
				append([]any{"code", apicode.GitHubUnreadable.Name(), "operation", core.RouteName(ctx), "issue", issueKey, "repo", link.Repo, "commit", sha}, apirefusal.LogFields(err)...)...)
			if failed == nil {
				failed, failedRepo = err, link.Repo
			}
		case held:
			return &link.Repo, nil
		case counts:
			checked = append(checked, link.Repo)
		}
	}
	switch {
	case failed != nil:
		return nil, linkedReadRefusal(failedRepo, sha, failed)
	case unread:
		return nil, nil
	}
	return nil, core.Errorf(apicode.ResultCommitUnknown,
		"%s no commit %s: record the result once the commit is pushed, or link the issue to an open or merged pull request of the repository that holds it%s%s%s",
		repositoriesHold(checked), sha, reads.couldNotRead(), reads.setAside(), reads.leftUnread())
}

func (s *Server) repositoryHoldsCommit(ctx context.Context, repo, sha string) (bool, error) {
	type heldCommit struct{ repo, sha string }
	return core.FirstAnswer(ctx, heldCommit{repo, sha}, func() (bool, error) {
		return delivery.RepositoryHoldsCommit(ctx, s.Deps.ResultsGitHubForAPI(), repo, sha)
	})
}

func (s *Server) pullRequestOpenOrMerged(ctx context.Context, repo string, number int) (bool, error) {
	type openPull struct {
		repo   string
		number int
	}
	return core.FirstAnswer(ctx, openPull{repo, number}, func() (bool, error) {
		return delivery.PullRequestOpenOrMerged(ctx, s.Deps.ResultsGitHubForAPI(), repo, number)
	})
}

func headRepositoryOther(head delivery.AttributedHead, repo string) *string {
	switch {
	case head.LinkedRepo != "":
		return &head.LinkedRepo
	case !strings.EqualFold(head.Repo, repo):
		return &head.Repo
	}
	return nil
}

// request's repository is not among them: refuseUnknownCommit reads it as a linked repository.
func otherHeadRepositories(heads []delivery.AttributedHead, repo string) []string {
	var others []string
	for _, head := range heads {
		if head.LinkedRepo != "" || strings.EqualFold(head.Repo, repo) {
			continue
		}
		if !slices.ContainsFunc(others, func(name string) bool { return strings.EqualFold(name, head.Repo) }) {
			others = append(others, head.Repo)
		}
	}
	slices.Sort(others)
	return others
}

func linkedReadRefusal(repo, sha string, err error) error {
	limited, rateLimited := githubapp.AsRateLimit(err)
	again := "record the result again"
	retryAfter := 0
	if rateLimited && limited.Wait > 0 {
		retryAfter = ratelimit.RetryAfterSeconds(limited.Wait)
		again = fmt.Sprintf("record the result again in %s, the wait GitHub named", time.Duration(retryAfter)*time.Second)
	}
	failed := fmt.Sprintf("GitHub could not be read for whether %s, a repository the issue links a pull request in, holds commit %s", repo, sha)
	if errors.Is(err, delivery.ErrTokenMint) {
		failed = fmt.Sprintf("Dispatch could not obtain a GitHub installation token for %s, a repository the issue links a pull request in, so GitHub could not be read for whether it holds commit %s", repo, sha)
	}
	refusal := core.Errorf(apicode.GitHubUnreadable, "%s. Nothing was recorded: %s", failed, again)
	refusal.RetryAfter = retryAfter
	return refusal
}

func repositoriesHold(repos []string) string {
	if len(repos) == 1 {
		return repos[0] + " holds"
	}
	return checkkit.JoinAnd(repos) + " hold"
}

type linkedReads struct {
	left, unread  int
	unreadRepos   []string
	unreadPulls   []string
	unreadCommits []string
	misnamed      []string
}

func (r *linkedReads) cannotRead(link checkkit.LinkedRepository) {
	r.unreadRepos = append(r.unreadRepos, link.Repo)
	for _, number := range link.Numbers {
		r.unreadPulls = append(r.unreadPulls, unreadPull(link.Repo, number))
	}
}

func (r *linkedReads) cannotReadCommit(link checkkit.LinkedRepository, number int) {
	r.unreadRepos = append(r.unreadRepos, link.Repo)
	r.unreadCommits = append(r.unreadCommits, unreadPull(link.Repo, number))
}

func (r *linkedReads) misnamedRepository(link checkkit.LinkedRepository) {
	r.misnamed = append(r.misnamed, link.Repo)
}

func unreadPull(repo string, number int) string {
	return fmt.Sprintf("%s#%d (%s)", repo, number, model.ReasonRepositoryUnreadable)
}

func (r linkedReads) couldNotRead() string {
	var parts []string
	if pulls := r.unreadPulls; len(pulls) > 0 {
		noun := "the linked pull request "
		if len(pulls) > 1 {
			noun = "the linked pull requests "
		}
		if more := len(pulls) - linkedPullRequestReads; more > 0 {
			pulls = append(pulls[:linkedPullRequestReads:linkedPullRequestReads], fmt.Sprintf("%d more", more))
		}
		parts = append(parts, noun+checkkit.JoinAnd(pulls))
	}
	switch len(r.unreadCommits) {
	case 0:
	case 1:
		parts = append(parts, "the commit in the repository of the linked pull request "+r.unreadCommits[0])
	default:
		parts = append(parts, "the commit in the repositories of the linked pull requests "+checkkit.JoinAnd(r.unreadCommits))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("; Dispatch could not read %s: grant Dispatch's GitHub App %s, or link a readable pull request",
		strings.Join(parts, ", and "), checkkit.JoinAnd(r.unreadRepos))
}

func (r linkedReads) leftUnread() string {
	switch r.unread {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("; 1 linked pull request was left unread, past the %d one record reads", linkedPullRequestReads)
	}
	return fmt.Sprintf("; %d linked pull requests were left unread, past the %d one record reads", r.unread, linkedPullRequestReads)
}

func (r linkedReads) setAside() string {
	switch len(r.misnamed) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("; Dispatch set aside the links to pull requests of %s, which GitHub's naming rule refuses as a repository's name",
			r.misnamed[0])
	}
	return fmt.Sprintf("; Dispatch set aside the links to pull requests of %s, which GitHub's naming rule refuses as repositories' names",
		checkkit.JoinAnd(r.misnamed))
}

// or merged, which refuseUnknownCommit refuses the record for, to be made again.
func (s *Server) linkedRepositoryHolds(ctx context.Context, link checkkit.LinkedRepository, sha string, reads *linkedReads) (counts, held bool, err error) {
	for index, number := range link.Numbers {
		if reads.left == 0 {
			reads.unread += len(link.Numbers) - index
			return false, false, err
		}
		reads.left--
		open, readErr := s.pullRequestOpenOrMerged(ctx, link.Repo, number)
		switch {
		case errors.Is(readErr, refs.ErrNotGitHubRepo):
			reads.misnamedRepository(link)
			return false, false, nil
		case delivery.RepositoryUnreadable(readErr):
			reads.cannotRead(link)
			return false, false, nil
		case errors.Is(readErr, delivery.ErrPullRequestNotFound):
		case readErr != nil:
			if err == nil {
				err = readErr
			}
		case open:
			held, err = s.repositoryHoldsCommit(ctx, link.Repo, sha)
			if delivery.RepositoryUnreadable(err) {
				reads.cannotReadCommit(link, number)
				return false, false, nil
			}
			return true, held, err
		}
	}
	return false, false, err
}
