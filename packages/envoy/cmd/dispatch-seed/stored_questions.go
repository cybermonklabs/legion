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
// version of that event (textversions.RewriteAskOpenedVersion) and revision 1 of its parts, the
// revision the create indexed, with its windows written, so a reference pinned to that revision and
// a search at a cut read the whole question, and nothing of the ask is owed. Production still
// serves such questions. Each ask is one transaction under the ask's owner lock, as every writer of
// an ask takes it, and it answers how many it stored.
//
// It refuses a question whose cut or whole text writes a mention (refs.WritesMention): revision 1 is
// written as a first index, which deletes no block mention the cut text left and gives a new one no
// source event, so only a question that writes none keeps the ask's edges what they would be. It
// refuses an edited ask, whose ask.edited events hold the wording each edit replaced.
func StoreQuestions(ctx context.Context, databaseURL string, r io.Reader) (stored int, err error) {
	database, err := openSeedStore(ctx, databaseURL)
	if err != nil {
		return 0, fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	err = func(fill func() error) error { return fill() }(func() error {
		stored, err = storeQuestions(ctx, database, json.NewDecoder(r))
		return err
	})
	return stored, err
}

func storeQuestions(ctx context.Context, database *store.Store, lines *json.Decoder) (int, error) {
	for stored := 0; ; stored++ {
		var line storedQuestion
		if err := lines.Decode(&line); errors.Is(err, io.EOF) {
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
	if found, err := refs.LockItemOwner(ctx, tx, refs.ItemAsk, line.ID); err != nil {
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
	if refs.WritesMention(cut, seedOrigins) || refs.WritesMention(line.Question, seedOrigins) {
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
	windowed, err := writeAskParts(ctx, tx, ask, refs.NeverIndexed(), held, ask.CreatedAt)
	if err != nil {
		return err
	}
	if !windowed {
		return errors.New("its parts do not split into the blocks its index holds, so no window was written")
	}
	if err := textversions.RewriteAskOpenedVersion(ctx, tx, ask.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
