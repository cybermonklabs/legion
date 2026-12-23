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
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// storedQuestion is one line of --stored-questions: an ask a create took with its question cut to
// the create's cap, and the whole question to store over it.
type storedQuestion struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

// StoreQuestions stores each question r names, one storedQuestion a line, as an ask written before
// Dispatch capped a create's question holds it: in the ask's row, its ask.opened event and revision
// 1 of its parts, the revision the create indexed, with the question's references reconciled, its
// windows written and the queues the row's update owes settled, so a reference pinned to that
// revision reads the whole question and nothing of the ask is owed. Production still serves such
// questions. Each ask is one transaction, and it answers how many it stored.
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
	reader := refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, seedOrigins)
	// Planned against an index that holds nothing, as the create's was, the parts take the create's
	// block ids and revision 1, so the write replaces that revision's rows.
	parts, err := refs.PlanAskParts(refs.ItemIndex{}, reader, ask, ask.CreatedAt)
	if err != nil {
		return err
	}
	held, _ := index.HeldRefs()
	questionRefs := refs.PlanReplaceFrom(held, "ask", ask.ID, text.Refs(reader.Mentions(ask.Question)), &ask.CreatedAt).SettlingForms()
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		parts.SettlingGrammar().Queue(b)
		questionRefs.Queue(b)
		return nil
	}); err != nil {
		return err
	}
	if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemAsk, ask.ID); err != nil {
		return fmt.Errorf("write the windows: %w", err)
	}
	return tx.Commit(ctx)
}
