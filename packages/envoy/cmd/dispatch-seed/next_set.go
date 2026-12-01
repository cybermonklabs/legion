package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// nextSetIdentity is the identity of the seed's next vector set: a model of the seed's own, as
// embeddingModel is, so that no deployment's embedder takes the set.
const nextSetIdentity = "seed-embed-next-v1"

// NextSet is the step next-set of a run (--next-set-size, --next-set-filled, --next-set-moved): a
// next vector set of the new store (dispatch://INFRA-5538, RC4) beside the embeddings store's,
// which the check cc-reads measures search's buffer reads with. Size is the set's size, 0 for no
// such step; Filled the share of the vectors the embeddings store's set holds that the set holds
// too; Moved that a move of search to the set is recorded.
type NextSet struct {
	Size   int
	Filled float64
	Moved  bool
}

// writeNextSet registers the seed's embedder (embeddingModel, at text version 1 and 1,536
// dimensions, the embeddings store's set) as the current one and a next embedder
// (nextSetIdentity, at text version 1 and the step's size) beside it, as a process configured with
// both registers them (vectorsets.Register). The next set takes a row for every row of the
// embeddings store's set, its text, hash, blocks and project, which is the text of version 1 the
// window writers and the issue triggers wrote, so a server of that setup finds nothing to write
// again. Its vectors are drawn as writeEmbeddings draws the seed's (embeddedRows, at the set's
// size, around centres of that size), for the first share Filled of the rows that hold one in
// the embeddings store, issues first, so the query vector's issue holds one in both sets once
// Filled is 1. It records every owner marked and every issue held, builds the set's indexes
// (vectorsets.BuildIndexes), folds its counts (vectorsets.Fold, which records it filled), and,
// where Moved, records a move of search to it with the counts of both sets, as the move records
// them (vectorsets.Move): the set's rows that lack a vector, its failed rows and the embeddings
// store's. A move is recorded only once a set is whole in production; the step records one at
// any share, so a measurement after the move gives --next-set-filled 1.
func (r *seedRun) writeNextSet(ctx context.Context) error {
	sets, err := vectorsets.Register(ctx, r.database, vectorsets.Setup{
		Current: &vectorsets.Key{Identity: embeddingModel, TextVersion: itemblocks.TextOne, Dimension: embeddingDimensions},
		Next:    &vectorsets.Key{Identity: nextSetIdentity, TextVersion: itemblocks.TextOne, Dimension: r.nextSet.Size},
	})
	if err != nil {
		return fmt.Errorf("register the next vector set: %w", err)
	}
	state := sets.State()
	current, next := *state.Current, *state.Next
	at := baseTime.Add(seedSpan)
	if _, err := r.database.Pool.Exec(ctx, `
		insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, covers, project_key,
		                                created_at, pending_since, next_attempt_at)
		select $1, e.kind, e.id, e.text_snapshot, e.content_hash, e.covers, e.project_key, $2, $2, $2
		  from embeddings e
		 where e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
		 order by e.kind, e.id
	`, next.ID, at); err != nil {
		return fmt.Errorf("copy the embeddings store's rows into %s: %w", next, err)
	}

	kinds, ids, err := r.embeddedRows(ctx)
	if err != nil {
		return err
	}
	filled := int(math.Round(r.nextSet.Filled * float64(len(ids))))
	centres := newEmbeddingCentres(r.nextSet.Size)
	random := rand.New(rand.NewPCG(randomSeed+4, randomSeed^0x94d049bb133111eb))
	literal := make([]string, 0, embeddingBatch)
	if err := r.inBatches(ctx, "next set vectors", filled, embeddingBatch,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			literal = literal[:0]
			for index := from; index < to; index++ {
				centre := centres[index%embeddingCentres]
				if index < embeddingCentres {
					literal = append(literal, vectorLiteral(centre))
					continue
				}
				literal = append(literal, vectorLiteral(aroundCentre(centre, random)))
			}
			_, err := tx.Exec(ctx, `
				update embedding_set_rows e
				   set embedding = v.embedding::vector, embedded_hash = e.content_hash, embedded_at = $2, attempt_count = 0
				  from unnest($3::text[], $4::text[], $5::text[]) as v (kind, id, embedding)
				 where e.set_id = $1 and e.kind = v.kind and e.id = v.id
			`, next.ID, at, kinds[from:to], ids[from:to], literal)
			return err
		}); err != nil {
		return err
	}
	if _, err := r.database.Pool.Exec(ctx,
		`update embedding_sets set marked_at = $2, issues_filled_at = $2 where id = $1`, next.ID, at); err != nil {
		return fmt.Errorf("record %s marked and holding every issue: %w", next, err)
	}
	if err := vectorsets.BuildIndexes(ctx, r.database); err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, r.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, vectorsets.CountsLock); err != nil {
			return err
		}
		return vectorsets.Fold(ctx, tx)
	}); err != nil {
		return fmt.Errorf("fold the counts of %s: %w", next, err)
	}

	var rows, embedded, lacking, failed, currentFailed int64
	if err := r.database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where embedding is not null),
		       count(*) filter (where text_snapshot ~ '[^[:space:]]' and not dead and embedding is null),
		       count(*) filter (where dead),
		       (select count(*) from embeddings where dead)
		  from embedding_set_rows where set_id = $1
	`, next.ID).Scan(&rows, &embedded, &lacking, &failed, &currentFailed); err != nil {
		return fmt.Errorf("count the rows of %s: %w", next, err)
	}
	moved := "no move recorded"
	if r.nextSet.Moved {
		if _, err := r.database.Pool.Exec(ctx, `
			insert into embedding_set_moves (from_set_id, to_set_id, moved_at, to_lacking, to_failed, from_failed)
			values ($1, $2, $3, $4, $5, $6)
		`, current.ID, next.ID, at, lacking, failed, currentFailed); err != nil {
			return fmt.Errorf("record the move to %s: %w", next, err)
		}
		moved = fmt.Sprintf("a move from set %d recorded", current.ID)
	}
	fmt.Fprintf(r.out, "next vector set %d (%s, text version 1, %d dimensions): %d rows, %d of them with a vector (%d of the embeddings store's %d), %d lacking; %s\n",
		next.ID, nextSetIdentity, r.nextSet.Size, rows, embedded, filled, len(ids), lacking, moved)
	return nil
}
