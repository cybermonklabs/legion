package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

type storedQuestion struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

// StoreQuestions stores each question r names, one storedQuestion a line, as an ask written before
// Dispatch capped a create's question holds it: in the ask's row, its ask.opened event, the keyword
// version of that event (rewriteAskOpenedVersion) and revision 1 of its parts, the
// revision the create indexed, so a reference pinned to that revision and a search at a cut read
// the whole question. Production still serves such questions. Each ask is one transaction under the
// ask's owner lock, as every writer of an ask takes it, and it answers how many it stored.
//
// It leaves each ask owed its windows (windows_owed_at), as a create does, and the Dispatch that
// serves the database writes them. That Dispatch can be older than this command, and its database
// then lacks a column that this command needs, which it adds and drops again (withRuleColumn).
//
// It refuses a question whose cut or whole text writes a mention (writesMention): revision 1 is
// written as a first index, which deletes no block mention the cut text left and gives a new one no
// source event, so only a question that writes none keeps the ask's edges what they would be. It
// refuses an edited ask, whose ask.edited events hold the wording each edit replaced.
func StoreQuestions(ctx context.Context, databaseURL string, r io.Reader) (int, error) {
	database, err := openSeedStore(ctx, databaseURL, nil)
	if err != nil {
		return 0, fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	stored := 0
	err = withRuleColumn(ctx, database, func() (err error) {
		stored, err = storeQuestions(ctx, database, r)
		return err
	})
	return stored, err
}

func storeQuestions(ctx context.Context, database *store.Store, r io.Reader) (int, error) {
	decoder := json.NewDecoder(r)
	for stored := 0; ; stored++ {
		var line storedQuestion
		if err := decoder.Decode(&line); errors.Is(err, io.EOF) {
			return stored, nil
		} else if err != nil {
			return stored, fmt.Errorf("read stored question %d: %w", stored+1, err)
		}
		if err := storeQuestion(ctx, database, line); err != nil {
			return stored, fmt.Errorf("store the %d-byte question of ask %s: %w", len(line.Question), line.ID, err)
		}
	}
}

func storeQuestion(ctx context.Context, database *store.Store, line storedQuestion) error {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, found, err := refs.LockItemOwner(ctx, tx, refs.ItemAsk, line.ID); err != nil {
		return err
	} else if !found {
		return errors.New("no such ask")
	}
	var cut string
	var edited bool
	if err := tx.QueryRow(ctx, `
		select question, exists (select 1 from events e where e.type = 'ask.edited' and e.payload->>'id' = asks.id::text)
		from asks where id = $1::uuid`, line.ID).Scan(&cut, &edited); err != nil {
		return err
	}
	if edited {
		return errors.New("the ask has been edited, and its history names the question it was opened with")
	}
	if writesMention(cut, seedOrigins) || writesMention(line.Question, seedOrigins) {
		return errors.New("its cut or whole text writes a reference, a bare issue key or a #id")
	}
	ask := model.Ask{ID: line.ID, Question: line.Question}
	var author, options []byte
	if err := tx.QueryRow(ctx, `
		update asks set question = $2 where id = $1::uuid
		returning author, coalesce(options, '[]'::jsonb), created_at`, ask.ID, ask.Question).Scan(&author, &options, &ask.CreatedAt); err != nil {
		return err
	}
	if err := json.Unmarshal(author, &ask.Author); err != nil {
		return err
	}
	if err := json.Unmarshal(options, &ask.Options); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		update events set payload = jsonb_set(payload, '{question}', to_jsonb($2::text))
		where type = 'ask.opened' and payload->>'id' = $1::text`, ask.ID, ask.Question)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%d ask.opened events took it, want 1", tag.RowsAffected())
	}
	index, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID)
	if err != nil {
		return err
	}
	held, read := index.HeldRefs()
	if !read {
		return errors.New("its index did not read the question's references, so their reconciliation has nothing to plan against")
	}
	if err := writeAskParts(ctx, tx, ask, refs.NeverIndexed(), held, ask.CreatedAt); err != nil {
		return err
	}
	if err := rewriteAskOpenedVersion(ctx, tx, ask.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const lockFillTableQuery = `lock table public.search_text_versions_fill in exclusive mode`

const rewriteAskOpenedVersionQuery = `
	update public.search_text_versions v
	   set body = r.body, search = ` + textversions.ItemVectorSQL + `
	  from (select e.id, ` + textversions.AskBodySQL + ` as body
	          from public.events e
	         where e.type = 'ask.opened' and e.payload->>'id' = $1::text) r
	 where v.kind = 'ask' and v.id = $1::text and v.event_id = r.id`

// rewriteAskOpenedVersion keeps the keyword version of ask askID's ask.opened event to the event's
// payload as tx has just changed it. It takes the fill's cursor table first (lockFillTableQuery),
// whether or not the fill has made its cursor row: a batch that read the event before the change
// has then committed its version, which the rewrite finds, and a batch that has not read it waits
// for tx and reads the changed payload. The lock goes through store.ExecLockWait, so a wait behind
// a fill batch outlasts the role's default statement_timeout. tx must be read committed, as the
// fill's batches are: under repeatable read the rewrite would read the snapshot taken before the
// lock, without the version a batch committed while tx waited. It writes no cursor row, so the
// fill's holder and rules are the fill's alone.
func rewriteAskOpenedVersion(ctx context.Context, tx pgx.Tx, askID string) error {
	if err := store.ExecLockWait(ctx, tx, lockFillTableQuery); err != nil {
		return fmt.Errorf("lock the keyword fill's cursor: %w", err)
	}
	if _, err := tx.Exec(ctx, rewriteAskOpenedVersionQuery, askID); err != nil {
		return fmt.Errorf("rewrite the keyword version of ask %s's opening: %w", askID, err)
	}
	return nil
}
