package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// compareCommitsPage is the most commits one page of GitHub's compare lists (per_page's maximum).
const compareCommitsPage = 100

// compareCommitsLimit is the most commits GitHub's compare lists across its pages: a comparison of
// more is refused rather than read as fewer authors than it holds.
const compareCommitsLimit = 250

// compareCommit is one commit of GitHub's compare (GET /compare/{base}...{head}): its id, its
// message, and the GitHub account its author links, empty where GitHub links none.
type compareCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"commit"`
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
}

// compareCommits is every commit head holds that base lacks, as GitHub's compare lists them over
// its pages. A comparison of more than compareCommitsLimit commits, or one whose pages answer fewer
// commits than its total, is an error: its authors would be read short.
func compareCommits(ctx context.Context, github githubrest.Client, base, head string) ([]compareCommit, error) {
	var all []compareCommit
	for page := 1; ; page++ {
		var answer struct {
			TotalCommits int             `json:"total_commits"`
			Commits      []compareCommit `json:"commits"`
		}
		path := fmt.Sprintf("/compare/%s...%s?per_page=%d&page=%d", githubrest.RefPath(base), githubrest.RefPath(head), compareCommitsPage, page)
		if err := github.Get(ctx, path, &answer); err != nil {
			return nil, fmt.Errorf("compare %s with %s: %w", head, base, err)
		}
		if answer.TotalCommits > compareCommitsLimit {
			return nil, fmt.Errorf("compare %s with %s: %d commits, more than the %d GitHub's compare lists", head, base, answer.TotalCommits, compareCommitsLimit)
		}
		all = append(all, answer.Commits...)
		if len(all) >= answer.TotalCommits {
			return all, nil
		}
		if len(answer.Commits) == 0 {
			return nil, fmt.Errorf("compare %s with %s: the pages list %d of its %d commits", head, base, len(all), answer.TotalCommits)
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

// readCommitAuthors is who wrote each commit of the forward merge read compares that its base
// lacks (INFRA-3570 S3; LEGION's Q1 and N7): the commits head holds that the approved head (From)
// lacks, of them the ones the base branch lacks too, and for each the claim of the agent its
// Omp-Session trailer names (record.Store.SessionClaim: the agent, so a later session of the same
// claim reads as the same author), else the GitHub account its author links, else its author's
// name. The workflow core ends the approval where one of them is its approver. It reads under the
// repository GitHub serves the recorded one under (servedClient), as every GitHub call does.
func (w *workflowRuntime) readCommitAuthors(ctx context.Context, read record.ForwardMergeRead) ([]string, error) {
	recorded, err := ghrepo.Parse("the pull request's repository", read.Repo)
	if err != nil {
		return nil, err
	}
	github, _, err := w.servedClient(ctx, recorded)
	if err != nil {
		return nil, err
	}
	since, err := compareCommits(ctx, github, read.From, read.Head)
	if err != nil {
		return nil, err
	}
	lacking, err := compareCommits(ctx, github, read.BaseBranch, read.Head)
	if err != nil {
		return nil, err
	}
	var authors []string
	err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		authors, err = authorsOf(since, lacking, func(session string) (string, bool, error) {
			found, ok, err := w.records.SessionClaim(ctx, tx, w.projectID, session)
			return string(found.Token), ok, err
		})
		return err
	})
	return authors, err
}

// authorsOf is who wrote each commit of since that lacking holds too, once each, in the order of
// since: the claim claimOf finds for the session its last Omp-Session trailer names, else the
// GitHub account its author links, else its author's name (LEGION's Q1 and N7).
func authorsOf(since, lacking []compareCommit, claimOf func(session string) (string, bool, error)) ([]string, error) {
	baseLacks := map[string]bool{}
	for _, c := range lacking {
		baseLacks[c.SHA] = true
	}
	var authors []string
	for _, c := range since {
		if !baseLacks[c.SHA] {
			continue
		}
		author := c.Commit.Author.Name
		if c.Author != nil && c.Author.Login != "" {
			author = c.Author.Login
		}
		if session := sessionOf(c.Commit.Message); session != "" {
			claimed, ok, err := claimOf(session)
			if err != nil {
				return nil, err
			}
			if ok {
				author = claimed
			}
		}
		if author != "" && !slices.Contains(authors, author) {
			authors = append(authors, author)
		}
	}
	return authors, nil
}
