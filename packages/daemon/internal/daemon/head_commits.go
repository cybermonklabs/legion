package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// compareCommitsPage is the most commits one page of GitHub's compare lists (per_page's maximum).
const compareCommitsPage = 100

// compareCommit needs only the commit and parent IDs, not the message or tree.
type compareCommit struct {
	SHA     string `json:"sha"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

// errCompareUnread means the comparison did not describe one complete commit set.
var errCompareUnread = errors.New("the comparison is not read whole")

// compareCommits hands validated pages to take. It returns the status and resolved base commit.
// For a move from the recorded head, anything but "ahead" settles the direction on the first page.
func compareCommits(ctx context.Context, github githubrest.Client, base, head string, fromRecordedHead bool, take func([]compareCommit)) (string, string, error) {
	var status, baseSHA string
	var total, read int
	for page := 1; ; page++ {
		var answer struct {
			Status       string          `json:"status"`
			TotalCommits int             `json:"total_commits"`
			Commits      []compareCommit `json:"commits"`
			BaseCommit   struct {
				SHA string `json:"sha"`
			} `json:"base_commit"`
		}
		path := fmt.Sprintf("/compare/%s...%s?per_page=%d&page=%d", githubrest.RefPath(base), githubrest.RefPath(head), compareCommitsPage, page)
		if err := github.Get(ctx, path, &answer); err != nil {
			var refused *githubrest.Answer
			if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
				return "", "", fmt.Errorf("compare %s with %s: GitHub holds no such side: %w", head, base, errCompareUnread)
			}
			return "", "", fmt.Errorf("compare %s with %s: %w", head, base, err)
		}
		if page == 1 {
			status, baseSHA, total = answer.Status, answer.BaseCommit.SHA, answer.TotalCommits
			switch status {
			case "ahead", "behind", "diverged", "identical":
			default:
				return "", "", fmt.Errorf("compare %s with %s: unknown status %q: %w", head, base, status, errCompareUnread)
			}
			if (status == "ahead" || status == "diverged") != (total > 0) {
				return "", "", fmt.Errorf("compare %s with %s: status %q does not match its %d commits: %w", head, base, status, total, errCompareUnread)
			}
			if fromRecordedHead && status != "ahead" {
				return status, baseSHA, nil
			}
		} else if answer.Status != status || answer.BaseCommit.SHA != baseSHA || answer.TotalCommits != total {
			// The default branch can move between pages. Those pages no longer describe one set.
			return "", "", fmt.Errorf("compare %s with %s: the comparison changed between pages: %w", head, base, errCompareUnread)
		}
		read += len(answer.Commits)
		if read > total || len(answer.Commits) == 0 && read < total {
			return "", "", fmt.Errorf("compare %s with %s: the pages list %d of its %d commits: %w", head, base, read, total, errCompareUnread)
		}
		take(answer.Commits)
		if read == total {
			return status, baseSHA, nil
		}
	}
}

// mergeParents tracks only the parents the walk can ask about. A true value means
// the default-branch comparison listed that parent, so the branch does not hold it.
type mergeParents map[string]bool

func mergeParentsOf(since []compareCommit) mergeParents {
	parents := make(mergeParents)
	for _, c := range since {
		if len(c.Parents) == 2 {
			parents[c.Parents[0].SHA] = false
			parents[c.Parents[1].SHA] = false
		}
	}
	return parents
}

func (parents mergeParents) markLacking(page []compareCommit) {
	for _, c := range page {
		if _, candidate := parents[c.SHA]; candidate {
			parents[c.SHA] = true
		}
	}
}

// A forward merge has a parent on the default branch and another that leads back to from.
// Merging the default branch into an older commit does not carry approval from the displaced head.
func headCommitsOf(from, to string, since []compareCommit, defaultLacks mergeParents) intake.HeadCommits {
	read := intake.HeadCommits{From: from, To: to}
	if len(since) == 0 {
		// A rollback brings no commits, but it is not a forward merge from the old head.
		read.NewWork = from != to
		return read
	}
	newCommits := make(map[string]int, len(since))
	for i, c := range since {
		newCommits[c.SHA] = i
	}
	var reachesFrom func(string) bool
	reachesFrom = func(sha string) bool {
		if sha == from {
			return true
		}
		i, ok := newCommits[sha]
		if !ok || len(since[i].Parents) != 2 {
			return false
		}
		// If both parents are on the default branch, either can continue the walk. A
		// successful walk stops the search; a failed branch need not be visited again.
		delete(newCommits, sha)
		p := since[i].Parents
		return (!defaultLacks[p[1].SHA] && reachesFrom(p[0].SHA)) ||
			(!defaultLacks[p[0].SHA] && reachesFrom(p[1].SHA))
	}
	read.NewWork = !reachesFrom(to)
	return read
}

// readHeadCommits reads the evidence for a replacement head before the daemon applies the move.
func (w *workflowRuntime) readHeadCommits(ctx context.Context, repo, from, to string) (*intake.HeadCommits, error) {
	ctx = githubrate.WithCaller(ctx, callerHeadCommits)
	recorded, err := ghrepo.Parse("the pull request's repository", repo)
	if err != nil {
		return nil, err
	}
	github, served, err := w.servedClient(ctx, recorded)
	if err != nil {
		return nil, &intake.HeadComparisonError{Err: err}
	}

	read, _, err := readForwardGraph(ctx, github, served, from, to)
	if errors.Is(err, errCompareUnread) || githubAnswered(err, http.StatusNotFound) {
		w.log.Info("workflow: the commits of a moved head are not read whole; the move counts as new work", "repo", repo, "from", from, "to", to, "error", err)
		return nil, nil
	}
	if err != nil {
		return nil, &intake.HeadComparisonError{Err: err}
	}
	return &read, nil
}

// readForwardGraph reads the parents between two heads and checks their default-branch ancestry.
// compareCommits refuses pages if the default branch moves partway through the read.
func readForwardGraph(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, from, to string) (intake.HeadCommits, string, error) {
	var since []compareCommit
	status, _, err := compareCommits(ctx, github, from, to, true, func(page []compareCommit) {
		since = append(since, page...)
	})
	if err != nil {
		return intake.HeadCommits{}, "", err
	}
	if status != "ahead" {
		return intake.HeadCommits{From: from, To: to, NewWork: from != to}, "", nil
	}
	terminal := len(since) - 1
	for terminal >= 0 && since[terminal].SHA != to {
		terminal--
	}
	if terminal < 0 {
		return intake.HeadCommits{}, "", fmt.Errorf("compare %s with %s omitted its head: %w", to, from, errCompareUnread)
	}
	if len(since[terminal].Parents) != 2 {
		return intake.HeadCommits{From: from, To: to, NewWork: true}, "", nil
	}
	defaultBranch, err := ghbranch.DefaultBranch(ctx, github, repo)
	if err != nil {
		return intake.HeadCommits{}, "", err
	}
	defaultLacks := mergeParentsOf(since)
	if _, base, err := compareCommits(ctx, github, defaultBranch, to, false, defaultLacks.markLacking); err != nil {
		return intake.HeadCommits{}, "", err
	} else {
		return headCommitsOf(from, to, since, defaultLacks), base, nil
	}
}

// recordedHeadCommits runs before a head change is applied, whether a webhook or a daemon read
// found it. No recorded move means no GitHub read. The fact keeps both endpoints so a later
// transaction cannot use this classification for a different move.
func (w *workflowRuntime) recordedHeadCommits(ctx context.Context, repo string, number int, to string) (*intake.HeadCommits, error) {
	if to == "" {
		return nil, nil
	}
	stood, err := ghrepo.Under(w.renames(), repo, func(name string) (string, error) {
		return store.ReadOnly(ctx, w.pool, fmt.Sprintf("read the recorded head of %s#%d", name, number), func(ctx context.Context, tx pgx.Tx) (string, error) {
			return record.RecordedHead(ctx, tx, name, number)
		})
	})
	if err != nil || stood == "" || stood == to {
		return nil, err
	}
	return w.readHeadCommits(ctx, repo, stood, to)
}
