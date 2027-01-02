package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestALinkMovedToAnotherIssueHoldsItsCloseUntilItsRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	holder, taker := clearedIssue("LEGION-286"), clearedIssue("LEGION-287")
	seedIssue(t, pool, holder)
	seedIssue(t, pool, taker)
	link := record.PullRequestLink{Repo: "acme/gadgets", Number: 7}
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := recordtest.SeedPullRequestLinks(ctx, tx, holder.Key, link); err != nil {
			return err
		}
		return records.MarkPullRequestLinkClearedRead(ctx, tx, link.Repo, link.Number)
	})
	if links := storedLinks(t, pool, holder.Key); len(links) != 1 || !links[0].ClearedRead {
		t.Fatalf("premise: the links of %s are %+v, want acme/gadgets#7 marked read by its clear's read", holder.Key, links)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return recordtest.ReleasePullRequestLinks(ctx, tx, holder.Key)
	})
	engine := New(records, Config{Project: taker.Project, Repositories: testRepositories}, nil, testCore)
	engine.UseNativeLinks(NativeLinks{Owns: func(key string) bool { return key == taker.Key }})
	var ticket int64
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		ticket, err = records.LinkReadTicket(ctx, tx)
		return err
	})

	seedRecord(t, pool, func(tx pgx.Tx) error {
		read := intake.DispatchIssue{Key: taker.Key, Seq: 5, Observed: true, LinksKnown: true,
			Links: []intake.PullRequestLink{{Repo: link.Repo, Number: link.Number}}}
		result, err := engine.TakeReadLinks(ctx, tx, read, ticket)
		if err == nil && (result.Stale || len(result.Held)+len(result.Freed) != 0) {
			t.Fatalf("the new owner's read was rejected: %+v", result)
		}
		return err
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
		holds, err = setHolds(ctx, records, ghrepo.Renames{}, tx, taker.Key)
		return err
	})
	if len(holds) != 1 || holds[0].link.Number != link.Number || holds[0].row != nil {
		t.Fatalf("after the move of acme/gadgets#7 to %s the links that hold its close are %+v, want #7, whose read is owed", taker.Key, holds)
	}
}
