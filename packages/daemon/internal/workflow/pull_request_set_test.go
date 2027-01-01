package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var linkedAt = time.Date(2026, 11, 25, 3, 46, 0, 0, time.UTC)

func linksOf(key string, seq int64, status string, links ...intake.PullRequestLink) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated", Status: status, Title: "root", Rank: "U",
		Links: append([]intake.PullRequestLink{}, links...), LinksKnown: true}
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
