package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// compareCommitsPage is the most commits one page of GitHub's compare lists (per_page's maximum).
const compareCommitsPage = 100

// compareCommitsLimit is the most commits GitHub's compare lists across its pages
// (GET /compare/{base}...{head}): a comparison of more is not read rather than read short.
const compareCommitsLimit = 250

// compareCommit is one commit of GitHub's compare: its id, its message, and its parents' ids.
type compareCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

// errCompareUnread is a comparison GitHub cannot list whole: more commits than its compare lists,
// pages that list fewer than its total, or a side it does not hold (404). Its commits are not read.
var errCompareUnread = errors.New("the comparison is not read whole")

// compareCommits is every commit head holds that base lacks, as GitHub's compare lists them over
// its pages. A comparison GitHub cannot list whole is errCompareUnread; any other failed read is
// returned as it is, to be read again.
func compareCommits(ctx context.Context, github githubrest.Client, base, head string) ([]compareCommit, error) {
	var all []compareCommit
	for page := 1; ; page++ {
		var answer struct {
			TotalCommits int             `json:"total_commits"`
			Commits      []compareCommit `json:"commits"`
		}
		path := fmt.Sprintf("/compare/%s...%s?per_page=%d&page=%d", githubrest.RefPath(base), githubrest.RefPath(head), compareCommitsPage, page)
		if err := github.Get(ctx, path, &answer); err != nil {
			var refused *githubrest.Answer
			if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
				return nil, fmt.Errorf("compare %s with %s: GitHub holds no such side: %w", head, base, errCompareUnread)
			}
			return nil, fmt.Errorf("compare %s with %s: %w", head, base, err)
		}
		if answer.TotalCommits > compareCommitsLimit {
			return nil, fmt.Errorf("compare %s with %s: %d commits, more than the %d GitHub's compare lists: %w", head, base, answer.TotalCommits,
				compareCommitsLimit, errCompareUnread)
		}
		all = append(all, answer.Commits...)
		if len(all) >= answer.TotalCommits {
			return all, nil
		}
		if len(answer.Commits) == 0 {
			return nil, fmt.Errorf("compare %s with %s: the pages list %d of its %d commits: %w", head, base, len(all), answer.TotalCommits, errCompareUnread)
		}
	}
}

// sessionOf is the session a commit's message names in its last Omp-Session trailer, the line the
// role's `legion git` and jj overlay add to every commit an agent makes ("" for a commit that
// carries none: a person's).
func sessionOf(message string) string {
	session := ""
	for line := range strings.Lines(message) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "Omp-Session:"); ok {
			session = strings.TrimSpace(value)
		}
	}
	return session
}

// headCommitsOf is what since, the commits the new head holds that the old head lacks, come to for
// the approval of a task's own pull request (intake.HeadCommits; INFRA-3570 spec v117, R13; the
// owner's answer to D7: "of course merging main doesn't reset an approval"), with lacking, the
// commits the new head holds that the base lacks: a commit of since the base holds came with a
// merge of main and is no new work; a commit the base lacks is new work, unless it is a merge one of
// whose parents the base holds (a merge of main, extra edits included: the parents say it, with no
// comparison of trees). A parent the new head holds and lacking does not list is one the base
// holds. Sessions is the session each commit of since that the base lacks names, once each.
func headCommitsOf(from, to string, since, lacking []compareCommit) intake.HeadCommits {
	baseLacks := make(map[string]bool, len(lacking))
	for _, c := range lacking {
		baseLacks[c.SHA] = true
	}
	read := intake.HeadCommits{From: from, To: to}
	for _, c := range since {
		if !baseLacks[c.SHA] {
			continue
		}
		if session := sessionOf(c.Commit.Message); session != "" && !slices.Contains(read.Sessions, session) {
			read.Sessions = append(read.Sessions, session)
		}
		mergeOfBase := len(c.Parents) >= 2 && slices.ContainsFunc(c.Parents, func(p struct {
			SHA string `json:"sha"`
		}) bool {
			return !baseLacks[p.SHA]
		})
		if !mergeOfBase {
			read.NewWork = true
		}
	}
	return read
}

// readHeadCommits answers intake's ConsumerSpec.ReadHeadCommits and the daemon's own reads of a
// moved head (Config.ReadHeadCommits): what the commits the head of repo's pull request brought,
// from to to, come to on base (headCommitsOf), read through GitHub's compare of from with to and of
// base with to, under the repository GitHub serves the recorded one under (servedClient). A head
// that brought no commit (a force-push back) brings no new work. A comparison GitHub cannot list
// whole answers nil, read by nobody, which the workflow counts as new work; any other failed read is
// an error, and the fact is read again.
func (w *workflowRuntime) readHeadCommits(ctx context.Context, repo, from, to, base string) (*intake.HeadCommits, error) {
	ctx = githubrate.WithCaller(ctx, callerHeadCommits)
	recorded, err := ghrepo.Parse("the pull request's repository", repo)
	if err != nil {
		return nil, err
	}
	github, _, err := w.servedClient(ctx, recorded)
	if err != nil {
		return nil, err
	}
	since, err := compareCommits(ctx, github, from, to)
	if errors.Is(err, errCompareUnread) {
		w.log.Info("workflow: the commits of a moved head are not read whole; the move counts as new work", "repo", repo, "from", from, "to", to, "error", err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(since) == 0 {
		return &intake.HeadCommits{From: from, To: to}, nil
	}
	lacking, err := compareCommits(ctx, github, base, to)
	if errors.Is(err, errCompareUnread) {
		w.log.Info("workflow: the commits of a moved head are not read whole; the move counts as new work", "repo", repo, "base", base, "to", to, "error", err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	read := headCommitsOf(from, to, since, lacking)
	return &read, nil
}

// recordedHeadCommits is the commit read of a head to of repo's pull request number, which one of
// the daemon's own reads found (a link read, a branch read, a per-issue read), from the head the
// record holds (record.RecordedHead, under the name the record keeps the pull request), on base or
// else the recorded base (readHeadCommits): nil where the record holds no such pull request, or
// holds it at to, or knows no base.
func (w *workflowRuntime) recordedHeadCommits(ctx context.Context, repo string, number int, to, base string) (*intake.HeadCommits, error) {
	type recordedHead struct{ head, base string }
	var stood recordedHead
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stood, err = ghrepo.Under(w.renames(), repo, func(name string) (recordedHead, error) {
			head, base, _, err := record.RecordedHead(ctx, tx, name, number)
			return recordedHead{head: head, base: base}, err
		})
		return err
	})
	if err != nil || stood.head == "" || to == "" || stood.head == to {
		return nil, err
	}
	if base == "" {
		base = stood.base
	}
	if base == "" {
		return nil, nil
	}
	return w.readHeadCommits(ctx, repo, stood.head, to, base)
}
