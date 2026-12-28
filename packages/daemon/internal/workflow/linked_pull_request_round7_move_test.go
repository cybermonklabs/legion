package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestALinkMovedToAnotherIssueHoldsItsCloseUntilItsRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	holder, taker := clearedIssue("LEGION-286"), clearedIssue("LEGION-287")
	seedIssue(t, pool, holder)
	seedIssue(t, pool, taker)
	link := record.PullRequestLink{Repo: "acme/gadgets", Number: 7}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.ReplacePullRequestLinks(t.Context(), tx, holder.Key, []record.PullRequestLink{link}); err != nil {
			return err
		}
		return records.MarkPullRequestLinkClearedRead(t.Context(), tx, link.Repo, link.Number)
	})
	if links := storedLinks(t, pool, holder.Key); len(links) != 1 || !links[0].ClearedRead {
		t.Fatalf("premise: the links of %s are %+v, want acme/gadgets#7 marked read by its clear's read", holder.Key, links)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, taker.Key, []record.PullRequestLink{link})
	})
	if links := storedLinks(t, pool, holder.Key); len(links) != 0 {
		t.Fatalf("premise: after the move the links of %s are %+v, want none", holder.Key, links)
	}
	links := storedLinks(t, pool, taker.Key)
	if len(links) != 1 || links[0].Number != link.Number || links[0].ClearedRead {
		t.Fatalf("after the move of acme/gadgets#7 to %s its links are %+v, want #7 with no mark of %s's clear's read", taker.Key, links, holder.Key)
	}
	var holds []heldLink
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		holds, err = setHolds(t.Context(), record.NewStore(), ghrepo.Renames{}, tx, taker.Key)
		return err
	})
	if len(holds) != 1 || holds[0].link.Number != link.Number || holds[0].row != nil {
		t.Fatalf("after the move of acme/gadgets#7 to %s the links that hold its close are %+v, want #7, whose read is owed", taker.Key, holds)
	}
}
