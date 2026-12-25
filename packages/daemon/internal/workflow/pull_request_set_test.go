package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var linkedAt = time.Date(2026, 11, 25, 3, 46, 0, 0, time.UTC)

func linksOf(key string, seq int64, status string, links ...intake.PullRequestLink) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated", Status: status, Title: "root", Rank: "U",
		Links: append([]intake.PullRequestLink{}, links...), LinksKnown: true}
}

func linkRead(key, repo string, number int, state record.PullRequestState, branch string) intake.PullRequestLinkReadDone {
	read := intake.PullRequestLinkReadDone{Issue: key, Repo: repo, Number: number, State: state, HeadSHA: fmt.Sprintf("head-%d", number), HeadRepo: repo,
		BaseRepo: repo, Branch: branch, Base: "main", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), UpdatedAt: linkedAt}
	if state == record.PullRequestMerged {
		read.MergeSHA = fmt.Sprintf("merge-%d", number)
	}
	return read
}

func storedLinks(t *testing.T, pool *pgxpool.Pool, key string) []record.PullRequestLink {
	t.Helper()
	var links []record.PullRequestLink
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		links, err = record.NewStore().PullRequestLinksOf(t.Context(), tx, key)
		return err
	})
	return links
}
