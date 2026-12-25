package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func clearsRead(t *testing.T, pool *pgxpool.Pool, read intake.PullRequestLinkReadDone) intake.PullRequestLinkReadDone {
	t.Helper()
	rows := issueOutboxOf(t, pool, read.Issue, string(record.OutboxKindPullRequestLinkRead))
	for at := len(rows) - 1; at >= 0; at-- {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[at].id, Kind: record.OutboxKindPullRequestLinkRead, Issue: read.Issue,
			Payload: rows[at].payload})
		if err != nil {
			t.Fatalf("decode the link read row %d of %s: %v", rows[at].id, read.Issue, err)
		}
		if queued := payload.(record.PullRequestLinkRead); strings.EqualFold(queued.Repo, read.Repo) && queued.Number == read.Number {
			read.Cleared = queued.Cleared
			return read
		}
	}
	t.Fatalf("no read of %s#%d is queued for %s, want the one its clear queued", read.Repo, read.Number, read.Issue)
	return read
}
