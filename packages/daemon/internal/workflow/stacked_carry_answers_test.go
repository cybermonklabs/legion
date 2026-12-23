package workflow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type carryRead struct{ issue, base, commit, head string }

func answerCarryReads(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact), issue string, holds map[string][]string, failed string) []carryRead {
	t.Helper()
	var reads []carryRead
	for _, row := range issueOutboxOf(t, pool, issue, string(record.OutboxKindStackedCarryRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindStackedCarryRead, Issue: issue, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the stacked carry read row %d of %s: %v", row.id, issue, err)
		}
		read := payload.(record.StackedCarryRead)
		if _, err := pool.Exec(t.Context(), `delete from outbox where id = $1`, row.id); err != nil {
			t.Fatalf("finish the stacked carry read row %d of %s: %v", row.id, issue, err)
		}
		fact := intake.StackedCarryReadDone{Issue: issue, Repo: read.Repo, Branch: read.Branch, Base: read.Base, After: read.After,
			Commit: read.Commit, Number: read.Number, Head: read.Head, Status: "diverged"}
		switch {
		case failed != "":
			fact.Status, fact.Unread = "", failed
		case slices.Contains(holds[read.Head], read.Commit):
			fact.Status = "ahead"
		}
		apply(fmt.Sprintf("stacked-carry-read-%d", row.id), fact)
		reads = append(reads, carryRead{issue: issue, base: read.Base, commit: read.Commit, head: read.Head})
	}
	return reads
}
