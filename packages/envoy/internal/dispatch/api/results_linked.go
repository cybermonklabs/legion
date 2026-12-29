package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// to. The record route takes such a commit (refuseUnknownCommit) and keeps the repository with

// GitHub (refuseUnknownCommit, linkedRepositoryHolds). Each read is a GitHub call the record
const linkedPullRequestReads = 10

// refuseUnknownCommit resolves a result's repository before its transaction opens.
func (s *server) refuseUnknownCommit(ctx context.Context, q store.Queryer, issueKey string, repo *string, sha string) (*string, error) {
	if repo == nil {
		return nil, nil
	}
	heads, headsErr := s.deps.Attributor.HeadsAttributedTo(ctx, q, issueKey, delivery.HeadAnswers{}, nil, nil)
	if at := slices.IndexFunc(heads, func(head delivery.AttributedHead) bool { return head.HeadSHA == sha }); at >= 0 {
		return headRepositoryOther(heads[at], *repo), nil
	}
	held, err := delivery.RepositoryHoldsCommit(ctx, s.deps.resultsGitHub(), *repo, sha)
	if err == nil && held {
		return nil, nil
	}
	if headsErr != nil {
		return nil, headsErr
	}
	unread := err != nil
	if unread {
		slog.Info("dispatch: GitHub could not say whether a recorded result's commit is held",
			"repo", *repo, "commit", sha, "error", err)
	}
	checked := []string{*repo}
	asked := []string{*repo}
	for _, other := range otherHeadRepositories(heads, *repo) {
		asked = append(asked, other)
		held, err := delivery.RepositoryHoldsCommit(ctx, s.deps.resultsGitHub(), other, sha)
		switch {
		case err != nil:
			slog.Info("dispatch: GitHub could not say whether the repository of a pull request of the issue holds a recorded result's commit",
				"issue", issueKey, "repo", other, "commit", sha, "error", err)
			unread = true
		case held:
			return &other, nil
		default:
			checked = append(checked, other)
		}
	}
	links, err := s.linkedRepositories(ctx, q, issueKey)
	if err != nil {
		return nil, err
	}
	var failed error
	var failedRepo string
	reads := linkedReads{left: linkedPullRequestReads}
	for _, link := range links {
		if slices.ContainsFunc(asked, func(name string) bool { return strings.EqualFold(name, link.repo) }) {
			continue
		}
		counts, held, err := s.linkedRepositoryHolds(ctx, link, sha, &reads)
		switch {
		case err != nil:
			slog.Info("dispatch: GitHub could not say whether a linked repository holds a recorded result's commit",
				"issue", issueKey, "repo", link.repo, "commit", sha, "error", err)
			if failed == nil {
				failed, failedRepo = err, link.repo
			}
		case held:
			return &link.repo, nil
		case counts:
			checked = append(checked, link.repo)
		}
	}
	switch {
	case failed != nil:
		return nil, linkedReadRefusal(failedRepo, sha, failed)
	case unread:
		return nil, nil
	}
	return nil, errorf(apicode.ResultCommitUnknown,
		"%s no commit %s: record the result once the commit is pushed, or link the issue to an open or merged pull request of the repository that holds it%s%s%s",
		repositoriesHold(checked), sha, reads.couldNotRead(), reads.setAside(), reads.leftUnread())
}

func headRepositoryOther(head delivery.AttributedHead, repo string) *string {
	switch {
	case head.LinkedRepo != "":
		return &head.LinkedRepo
	case !strings.EqualFold(head.CommitRepo(), repo):
		commitRepo := head.CommitRepo()
		return &commitRepo
	}
	return nil
}

// request's repository is not among them: refuseUnknownCommit reads it as a linked repository.
func otherHeadRepositories(heads []delivery.AttributedHead, repo string) []string {
	var others []string
	for _, head := range heads {
		if head.LinkedRepo != "" || strings.EqualFold(head.CommitRepo(), repo) {
			continue
		}
		if !slices.ContainsFunc(others, func(name string) bool { return strings.EqualFold(name, head.CommitRepo()) }) {
			others = append(others, head.CommitRepo())
		}
	}
	slices.Sort(others)
	return others
}

func linkedReadRefusal(repo, sha string, err error) error {
	reason := githubapp.Reason(err)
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
	refusal := errorf(apicode.GitHubUnreadable, "%s: %s. Nothing was recorded: %s", failed, reason, again)
	refusal.retryAfter = retryAfter
	return refusal
}

func repositoriesHold(repos []string) string {
	if len(repos) == 1 {
		return repos[0] + " holds"
	}
	return joinAnd(repos) + " hold"
}

func joinAnd(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

type linkedReads struct {
	left, unread  int
	unreadRepos   []string
	unreadPulls   []string
	unreadCommits []string
	misnamed      []string
}

func (r *linkedReads) cannotRead(link linkedRepository) {
	r.unreadRepos = append(r.unreadRepos, link.repo)
	for _, number := range link.numbers {
		r.unreadPulls = append(r.unreadPulls, unreadPull(link.repo, number))
	}
}

func (r *linkedReads) cannotReadCommit(link linkedRepository, number int) {
	r.unreadRepos = append(r.unreadRepos, link.repo)
	r.unreadCommits = append(r.unreadCommits, unreadPull(link.repo, number))
}

func (r *linkedReads) misnamedRepository(link linkedRepository) {
	r.misnamed = append(r.misnamed, link.repo)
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
		parts = append(parts, noun+joinAnd(pulls))
	}
	switch len(r.unreadCommits) {
	case 0:
	case 1:
		parts = append(parts, "the commit in the repository of the linked pull request "+r.unreadCommits[0])
	default:
		parts = append(parts, "the commit in the repositories of the linked pull requests "+joinAnd(r.unreadCommits))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("; Dispatch could not read %s: grant Dispatch's GitHub App %s, or link a readable pull request",
		strings.Join(parts, ", and "), joinAnd(r.unreadRepos))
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
		joinAnd(r.misnamed))
}

type linkedRepository struct {
	repo    string
	numbers []int
}

func (s *server) linkedRepositories(ctx context.Context, q store.Queryer, issueKey string) ([]linkedRepository, error) {
	pulls, err := s.deps.Attributor.LinkedPullRequests(ctx, q, issueKey)
	if err != nil {
		return nil, err
	}
	var linked []linkedRepository
	for _, pull := range pulls {
		at := slices.IndexFunc(linked, func(l linkedRepository) bool { return strings.EqualFold(l.repo, pull.Repo) })
		if at < 0 {
			linked = append(linked, linkedRepository{repo: pull.Repo})
			at = len(linked) - 1
		}
		linked[at].numbers = append(linked[at].numbers, pull.Number)
	}
	return linked, nil
}

// or merged, which refuseUnknownCommit refuses the record for, to be made again.
func (s *server) linkedRepositoryHolds(ctx context.Context, link linkedRepository, sha string, reads *linkedReads) (counts, held bool, err error) {
	for index, number := range link.numbers {
		if reads.left == 0 {
			reads.unread += len(link.numbers) - index
			return false, false, err
		}
		reads.left--
		open, readErr := delivery.PullRequestOpenOrMerged(ctx, s.deps.resultsGitHub(), link.repo, number)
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
			held, err = delivery.RepositoryHoldsCommit(ctx, s.deps.resultsGitHub(), link.repo, sha)
			if delivery.RepositoryUnreadable(err) {
				reads.cannotReadCommit(link, number)
				return false, false, nil
			}
			return true, held, err
		}
	}
	return false, false, err
}

type commitRepository struct {
	linked string
	named  string
	read   delivery.RepositoryRead
}

// a repository GitHub said holds the commit when the result was recorded (refuseUnknownCommit).
func (c *comparisonReader) commitRepositoryOf(ctx context.Context, issueKey string, commitRepo *string) commitRepository {
	named := c.rowRepository(ctx, issueKey, commitRepo)
	owner := commitRepository{linked: c.spelledOnce(named), named: named}
	if owner.linked != "" {
		_, owner.read = c.defaultBranchIn(ctx, owner.linked)
	}
	return owner
}

func (c *comparisonReader) commitRepositoryName(ctx context.Context, issueKey string, commitRepo *string) string {
	return c.spelledOnce(c.rowRepository(ctx, issueKey, commitRepo))
}

func (c *comparisonReader) rowRepository(ctx context.Context, issueKey string, commitRepo *string) string {
	if commitRepo == nil {
		return ""
	}
	linked := *commitRepo
	own, answered := c.repositoryOf(ctx, issueKey)
	if !answered || own == nil {
		return linked
	}
	if strings.EqualFold(linked, *own) {
		return ""
	}
	if heads, err := c.attributedHeads(ctx, issueKey); err == nil && parentReadThroughOwn(heads, *own, linked) {
		return ""
	}
	return linked
}

func parentReadThroughOwn(heads []delivery.AttributedHead, own, repo string) bool {
	held := false
	for _, head := range heads {
		switch {
		case head.LinkedRepo != "" && strings.EqualFold(head.LinkedRepo, repo):
			return false
		case !strings.EqualFold(head.Repo, head.CommitRepo()) && strings.EqualFold(head.Repo, repo) && strings.EqualFold(head.CommitRepo(), own):
			held = true
		}
	}
	return held
}

// linkedParentHeadRecorded is whether result, an ordinary result (neither derived from CI nor
// CI-absent), is recorded at head under the name the results writer gives it there: head is a
// pull request of a parent that the issue links (LinkedRepo, its own key) and whose head is another
// repository's commit (a fork's), and result names the link as its commit's repository
// (headRepositoryOther) at that head's commit. Main named such a head by the parent and counted the
// result there, so the results route (resultBasisAt), the check states settler (checkStatesPlacement)
// and the merge gate (commitStands) count it there too (review of d975b356, finding 1). Each reader's
// ci_repo test still applies before it: a check whose ci_repo names the fork takes no such result. A
// row the issue does not link (review round 1, finding 4) and a result that names another repository
// are not such a result.
func linkedParentHeadRecorded(head delivery.AttributedHead, result displaymodel.CheckResult) bool {
	return linkedParentRecordedAt(head, head.HeadSHA, result)
}

// linkedParentRecordedAt is linkedParentHeadRecorded at sha, a head of head's pull request: its
// current head, or a former one the settler publishes (checkStatesPlacement.linkedParentFormerRecorded,
// review of 49e9b5cf, finding 4).
func linkedParentRecordedAt(head delivery.AttributedHead, sha string, result displaymodel.CheckResult) bool {
	if head.LinkedRepo == "" || !strings.EqualFold(head.LinkedRepo, head.Repo) || strings.EqualFold(head.CommitRepo(), head.Repo) {
		return false
	}
	return sha == result.CommitSHA && result.CommitRepo != nil && strings.EqualFold(*result.CommitRepo, head.Repo) &&
		!result.CIAbsent && !strings.HasPrefix(result.ID, ciResultIDPrefix)
}

func (c *comparisonReader) spelledOnce(repo string) string {
	if repo == "" {
		return ""
	}
	key := strings.ToLower(repo)
	if spelled, met := c.spellings[key]; met {
		return spelled
	}
	c.spellings[key] = repo
	return repo
}

func (c *comparisonReader) linkedBranchBases(ctx context.Context, check displaymodel.CheckBlock, repo string) comparison {
	key := [3]string{check.IssueKey, check.When, strings.ToLower(repo)}
	if compared, held := c.linkedBases[key]; held {
		return compared
	}
	walked := c.spelledOnce(repo)
	if check.When == checkWhenAfterMerge {
		compared := c.repositoryBranchBases(ctx, check, walked, true)
		for index := range compared.bases {
			compared.bases[index].Repo = repo
		}
		c.linkedBases[key] = compared
		return compared
	}
	ownRepo, answered := c.repositoryOf(ctx, check.IssueKey)
	if !answered || ownRepo == nil {
		return noBases(model.ReasonReadFailed)
	}
	own := c.mergesIn(ctx, check.IssueKey, *ownRepo, false)
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read {
		return noBases(model.ReasonReadFailed)
	}
	merged := len(own.pulls) > 0 || len(linked.repos) > 0
	missed := !merged && c.discoveryFailedFor(check.IssueKey, "")
	compared := c.branchesIn(ctx, check, walked, true, merged)
	for index := range compared.bases {
		compared.bases[index].Repo = repo
	}
	if len(compared.bases) == 0 && compared.reason == "" {
		compared = noBases(model.ReasonRepositoryUnreadable)
		if _, read := c.defaultBranchIn(ctx, walked); read == delivery.RepositoryReadFailed {
			compared = noBases(model.ReasonReadFailed)
		}
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	c.linkedBases[key] = compared
	return compared
}

type linkedMergesAnswer struct {
	repos []string
	read  bool
}

func (c *comparisonReader) linkedMergeCandidates(ctx context.Context, issueKey string) linkedMergesAnswer {
	if answer, held := c.linkedMerges[issueKey]; held {
		return answer
	}
	links, err := c.server.linkedRepositories(ctx, c.server.deps.Store.Pool, issueKey)
	answer := linkedMergesAnswer{read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read linked repositories for merged work", "issue", issueKey, "error", err)
	}
	for _, link := range links {
		set := c.mergesIn(ctx, issueKey, link.repo, true)
		answer.read = answer.read && set.read
		if len(set.pulls) > 0 {
			answer.repos = append(answer.repos, link.repo)
		}
	}
	c.linkedMerges[issueKey] = answer
	return answer
}
