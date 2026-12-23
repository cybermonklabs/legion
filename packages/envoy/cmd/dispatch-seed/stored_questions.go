package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storedQuestion is one line of --stored-questions: an ask a create took with its question cut to
// the create's cap, and the whole question to store over it.
type storedQuestion struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

// StoreQuestions stores each question r names, one storedQuestion a line, as an ask written before
// Dispatch capped a create's question holds it: in the ask's row, its ask.opened event, the keyword
// version the fill made of that event, and revision 1 of its parts, the revision the create
// indexed, with the question's references reconciled and its windows written, so a reference
// pinned to that revision and a search at a cut read the whole question, and nothing of the ask is
// owed. Production still serves such questions. Each ask is one transaction under the ask's owner
// lock, as every writer of an ask takes it, and it answers how many it stored.
func StoreQuestions(ctx context.Context, databaseURL string, r io.Reader) (int, error) {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return 0, fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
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
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if found, err := refs.LockItemOwner(ctx, tx, refs.ItemAsk, line.ID); err != nil {
		return err
	} else if !found {
		return errors.New("no such ask")
	}
	// The keyword fill holds its cursor row through each batch's read and write, so with it held
	// here the fill either has stored the ask.opened event's version, which the update below
	// rewrites, or reads the event after this commit, with the whole question.
	if _, err := tx.Exec(ctx, `select from search_text_versions_fill where id = 1 for update`); err != nil {
		return err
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
	// The body and its vector as the keyword fill makes them of an ask's event (textversions'
	// askBodySQL and insertVersionsQuery).
	if _, err := tx.Exec(ctx, `
		with opened as (
			select e.id, (e.payload->>'question') || ' ' || ask_search_suffix(e.payload->'options', e.payload->'answer') as body
			from events e where e.type = 'ask.opened' and e.payload->>'id' = $1::text)
		update search_text_versions v set body = opened.body, search = search_vector('', search_text(opened.body))
		from opened where v.kind = 'ask' and v.id = $1::text and v.event_id = opened.id`, ask.ID); err != nil {
		return err
	}
	held, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID)
	if err != nil {
		return err
	}
	windowed, err := writeAskParts(ctx, tx, ask, refs.NeverIndexed(), held, ask.CreatedAt)
	if err != nil {
		return err
	}
	if !windowed {
		return errors.New("its parts do not split into the blocks its index holds, so no window was written")
	}
	return tx.Commit(ctx)
}
