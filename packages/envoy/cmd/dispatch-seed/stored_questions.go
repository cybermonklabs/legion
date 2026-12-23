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
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// storedQuestion is one line of --stored-questions: an ask a create took with its question cut to
// the create's cap, and the whole question to store over it.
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
// It refuses a question whose cut or whole text writes a mention (writesMention): revision 1 is
// written as a first index, which deletes no block mention the cut text left and gives a new one no
// source event, so only a question that writes none keeps the ask's edges what they would be.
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
	var cut string
	if err := tx.QueryRow(ctx, `select question from asks where id = $1::uuid`, line.ID).Scan(&cut); err != nil {
		return err
	}
	if writesMention(cut) || writesMention(line.Question) {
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
	if err := textversions.RewriteAskOpenedVersion(ctx, tx, ask.ID); err != nil {
		return err
	}
	index, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID)
	if err != nil {
		return err
	}
	held, _ := index.HeldRefs()
	windowed, err := writeAskParts(ctx, tx, ask, refs.NeverIndexed(), held, ask.CreatedAt)
	if err != nil {
		return err
	}
	if !windowed {
		return errors.New("its parts do not split into the blocks its index holds, so no window was written")
	}
	return tx.Commit(ctx)
}

// writesMention says whether question writes anything the reference grammar reads as a mention
// once resolved: a reference, an issue key written bare or a `#id`, whatever it would resolve to.
func writesMention(question string) bool {
	var asked candidateRecorder
	located, err := mentions.Mentions(question, seedOrigins, &asked)
	return err != nil || len(located) > 0 || asked.any
}

// candidateRecorder is a mentions.Resolver that resolves nothing and records whether the grammar
// asked it anything, which it does only for a candidate the text writes (mentions.Mentions).
type candidateRecorder struct{ any bool }

func (c *candidateRecorder) Issues([]string) (map[string]bool, error) {
	c.any = true
	return nil, nil
}

func (c *candidateRecorder) Questions() (map[string]text.Ref, error) {
	c.any = true
	return nil, nil
}

func (c *candidateRecorder) Items([]mentions.Prefix) (map[int]string, error) {
	c.any = true
	return nil, nil
}
