package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A writer that changes an ask.opened event's question keeps the keyword version of it to the
// changed payload (rewriteAskOpenedVersion): where the fill stored the version before the change,
// and where the fill's first batch, which creates the cursor row, read the cut question and has not
// committed when the change runs.
func TestTheAskOpenedVersionFollowsItsRewrittenQuestion(t *testing.T) {
	t.Parallel()
	const askID = "00000000-0000-4000-8000-0000000000b1"
	issue := textversionstest.Issue
	alice := model.Actor{Kind: "user", ID: "alice"}
	opened := model.Ask{
		ID: askID, IssueKey: &issue, Author: alice, Kind: "question", Question: "Rotate the keys",
		Options: []model.AskOption{{Label: "Continue"}}, Urgency: "med", State: "open",
		CreatedAt: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC),
	}
	whole := opened.Question + " before the freeze, and every key the freeze names?"
	openAsk := func(t *testing.T) *store.Store {
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		textversionstest.CommitEvents(t, database, events.NewBroker(), model.Event{
			IssueKey: &issue, Type: "ask.opened", Actor: alice,
			Payload: model.NewAskEventPayload(opened, model.ReferenceChanges{}, ""),
		})
		return database
	}
	fill := func(t *testing.T, database *store.Store) error {
		return filltest.ToHorizonUnpaced(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm)
	}
	changeQuestion := func(t *testing.T, database *store.Store) pgx.Tx {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(t.Context(), `
			update events set payload = jsonb_set(payload, '{question}', to_jsonb($2::text))
			where type = 'ask.opened' and payload->>'id' = $1`, askID, whole); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	requireWhole := func(t *testing.T, database *store.Store) {
		t.Helper()
		var body string
		if err := database.Pool.QueryRow(t.Context(),
			`select body from search_text_versions where kind = 'ask' and id = $1`, askID).Scan(&body); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(body, whole+" ") {
			t.Errorf("the ask's keyword version reads %q, want it to start with the whole question %q", body, whole)
		}
	}

	t.Run("the fill stored the opening before the change", func(t *testing.T) {
		t.Parallel()
		database := openAsk(t)
		if err := fill(t, database); err != nil {
			t.Fatal(err)
		}
		tx := changeQuestion(t, database)
		if err := rewriteAskOpenedVersion(t.Context(), tx, askID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireWhole(t, database)
	})

	t.Run("the change waits for the fill's first batch, which read the cut question", func(t *testing.T) {
		t.Parallel()
		database := openAsk(t)
		held, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = held.Rollback(context.Background()) })
		if _, err := held.Exec(t.Context(), `
			insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'ask', $1, coalesce(e.project_key, ''), e.id, e.seq, e.created_at, '', 'event', ''::tsvector
			  from events e where e.type = 'ask.opened' and e.payload->>'id' = $1`, askID); err != nil {
			t.Fatal(err)
		}
		filled := make(chan error, 1)
		go func() { filled <- fill(t, database) }()
		testwait.UntilBeforeAnswer(t, "the fill's first batch waits behind the held row", "the fill", filled, func() (int, bool) {
			waiting, err := storetest.LockWaiters(t.Context(), held)
			if err != nil {
				t.Fatal(err)
			}
			return waiting, waiting == 1
		})

		tx := changeQuestion(t, database)
		rewritten := make(chan error, 1)
		go func() { rewritten <- rewriteAskOpenedVersion(t.Context(), tx, askID) }()
		testwait.UntilBeforeAnswer(t, "the rewrite waits for the fill's batch", "rewriteAskOpenedVersion", rewritten, func() (int, bool) {
			waiting, err := storetest.CountLockWaits(t.Context(), database, lockFillTableQuery)
			if err != nil {
				t.Fatal(err)
			}
			return waiting, waiting == 1
		})
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-rewritten; err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-filled; err != nil {
			t.Fatal(err)
		}
		requireWhole(t, database)
	})
}
