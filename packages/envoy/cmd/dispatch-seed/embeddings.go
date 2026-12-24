package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const embeddingModel = "seed-embed-v1"

const embeddingDimensions = 1536

const (
	embeddingCentres = 50
	embeddingJitter  = 0.5
)

const embeddingBatch = 200

var hnswBuildSettings = []string{
	`set local max_parallel_maintenance_workers = 0`,
}

func (r *seedRun) writeEmbeddings(ctx context.Context) error {
	copies, err := r.perRowCopyStands(ctx)
	if err != nil {
		return err
	}
	indexes, err := r.hnswIndexes(ctx)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		if _, err := r.database.Pool.Exec(ctx, `drop index `+pgx.Identifier{index.name}.Sanitize()); err != nil {
			return fmt.Errorf("drop the HNSW index %s: %w", index.name, err)
		}
	}
	centres := newEmbeddingCentres()
	kinds, ids, err := r.embeddedRows(ctx)
	if err != nil {
		return err
	}
	random := rand.New(rand.NewPCG(randomSeed+2, randomSeed^0xd1b54a32d192ed03))
	literal := make([]string, 0, embeddingBatch)
	at := baseTime.Add(seedSpan)
	if err := r.inBatches(ctx, "embeddings", len(ids), embeddingBatch,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			literal = literal[:0]
			end := traceGo(ctx, "B0")
			for index := from; index < to; index++ {
				centre := centres[index%embeddingCentres]
				if index < embeddingCentres {
					literal = append(literal, vectorLiteral(centre))
					continue
				}
				literal = append(literal, vectorLiteral(aroundCentre(centre, random)))
			}
			end()
			if copies {
				traced, end := traceStatement(ctx, "B1", "W")
				_, err := tx.Exec(traced, `alter table public.embeddings disable trigger meaning_vectors_update`)
				end()
				if err != nil {
					return fmt.Errorf("turn off the per-row copy into meaning_vectors for the batch: %w", err)
				}
			}
			traced, end := traceStatement(ctx, "B2", "S")
			_, err := tx.Exec(traced, `
				update embeddings e
				   set embedding = v.embedding::vector, model = $1, embedded_hash = e.content_hash,
				       embedded_at = $2, pending_since = $2, next_attempt_at = $2, attempt_count = 0
				  from unnest($3::text[], $4::text[], $5::text[]) as v (kind, id, embedding)
				 where e.kind = v.kind and e.id = v.id
			`, embeddingModel, at, kinds[from:to], ids[from:to], literal)
			end()
			if err != nil {
				return err
			}
			if !copies {
				return nil
			}
			traced, end = traceStatement(ctx, "B3", "S")
			_, err = tx.Exec(traced, meaningVectorCopies, kinds[from:to], ids[from:to])
			end()
			if err != nil {
				return fmt.Errorf("copy the batch's vectors into meaning_vectors: %w", err)
			}
			traced, end = traceStatement(ctx, "B4", "W")
			_, err = tx.Exec(traced, `alter table public.embeddings enable trigger meaning_vectors_update`)
			end()
			if err != nil {
				return fmt.Errorf("turn the per-row copy into meaning_vectors on again: %w", err)
			}
			return nil
		}); err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, r.database.Pool, func(tx pgx.Tx) error {
		for _, setting := range hnswBuildSettings {
			if _, err := tx.Exec(ctx, setting); err != nil {
				return err
			}
		}
		for _, index := range indexes {
			if _, err := tx.Exec(ctx, index.create); err != nil {
				return fmt.Errorf("%s: %w", index.name, err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("build the HNSW indexes: %w", err)
	}
	r.subject.Model = embeddingModel
	r.subject.QueryVectorRow = fmt.Sprintf("%s %s", kinds[0], ids[0])
	return nil
}

type hnswIndex struct{ name, create string }

func (r *seedRun) hnswIndexes(ctx context.Context) ([]hnswIndex, error) {
	rows, err := r.database.Pool.Query(ctx, `
		select c.relname::text, pg_get_indexdef(i.indexrelid)
		  from pg_index i
		  join pg_class c on c.oid = i.indexrelid
		  join pg_am am on am.oid = c.relam
		 where i.indrelid = 'public.embeddings'::regclass and am.amname = 'hnsw'
		 order by c.relname`)
	if err != nil {
		return nil, fmt.Errorf("read the HNSW indexes of embeddings: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hnswIndex, error) {
		var index hnswIndex
		return index, row.Scan(&index.name, &index.create)
	})
	if err != nil {
		return nil, fmt.Errorf("read the HNSW indexes of embeddings: %w", err)
	}
	return indexes, nil
}

func (r *seedRun) perRowCopyStands(ctx context.Context) (bool, error) {
	var stands bool
	if err := r.database.Pool.QueryRow(ctx, `select exists (select 1 from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname = 'meaning_vectors_update' and tgenabled = 'O')`).
		Scan(&stands); err != nil {
		return false, fmt.Errorf("read the trigger meaning_vectors_update of embeddings: %w", err)
	}
	return stands, nil
}

const meaningVectorCopies = `
	with batch as materialized (
	  select e.kind, e.id, e.model, e.embedding, o.project_key, o.owner_id, o.author_kind
	    from unnest($1::text[], $2::text[]) as k (kind, id)
	    join public.embeddings e on e.kind = k.kind and e.id = k.id
	    left join lateral public.meaning_vectors_owner(e.kind, e.id) o on true
	   where e.embedding is not null and e.model is not null
	), repairs as (
	  insert into public.meaning_vectors_owner_repairs (kind, owner_id)
	  select b.kind, case when b.kind = 'issue' then b.id else split_part(b.id, '#', 1) end
	    from batch b
	   where b.project_key is null
	     and b.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
	)
	insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
	select b.project_key, b.kind, b.id, b.owner_id, b.author_kind, b.model, b.embedding::public.halfvec(1536)
	  from batch b
	 where b.project_key is not null
	on conflict (project_key, kind, id) do update
	   set model = excluded.model, embedding = excluded.embedding,
	       owner_id = excluded.owner_id, author_kind = excluded.author_kind
	 where (v.model, v.embedding) is distinct from (excluded.model, excluded.embedding)`

var windowedKinds = []struct {
	kind  string
	count func(plan *seedPlan) int
	owner func(plan *seedPlan, index int) string
}{
	{
		refs.DocumentWindowKind,
		func(plan *seedPlan) int { return len(plan.documents) },
		func(plan *seedPlan, index int) string { return plan.documents[index].ID },
	},
	{
		refs.ItemAsk.WindowKind(),
		func(plan *seedPlan) int { return len(plan.asks) },
		func(plan *seedPlan, index int) string {
			return refs.ItemAsk.WindowOwnerKey(plan.asks[index].ID)
		},
	},
	{
		refs.ItemComment.WindowKind(),
		func(plan *seedPlan) int { return len(plan.comments) },
		func(plan *seedPlan, index int) string {
			return refs.ItemComment.WindowOwnerKey(plan.comments[index].ID)
		},
	},
	{
		refs.ItemMessage.WindowKind(),
		func(plan *seedPlan) int { return len(plan.messages) },
		func(plan *seedPlan, index int) string {
			return refs.ItemMessage.WindowOwnerKey(plan.messages[index].ID)
		},
	},
}

func (r *seedRun) embeddedRows(ctx context.Context) (kinds, ids []string, err error) {
	for index := 0; index < len(r.plan.issues); index += 2 {
		kinds = append(kinds, "issue")
		ids = append(ids, r.plan.issues[index].Key)
	}
	var ownerKinds, owners []string
	for _, windowed := range windowedKinds {
		for index := 0; index < windowed.count(r.plan); index += 2 {
			ownerKinds = append(ownerKinds, windowed.kind)
			owners = append(owners, windowed.owner(r.plan, index))
		}
	}
	rows, err := r.database.Pool.Query(ctx, `
		select w.kind, w.id
		  from unnest($1::text[], $2::text[]) with ordinality as o (kind, owner_key, n)
		  join (select distinct on (kind, split_part(id, '#', 1)) kind, split_part(id, '#', 1) as owner_key, id
		          from embeddings
		         where kind in `+refs.WindowKinds+`
		         order by kind, split_part(id, '#', 1), id) w
		    on w.kind = o.kind and w.owner_key = o.owner_key
		 order by o.n
	`, ownerKinds, owners)
	if err != nil {
		return nil, nil, fmt.Errorf("read the first window of each owner: %w", err)
	}
	var kind, id string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, func() error {
		kinds = append(kinds, kind)
		ids = append(ids, id)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the first window of each owner: %w", err)
	}
	return kinds, ids, nil
}

func newEmbeddingCentres() [][]float64 {
	random := rand.New(rand.NewPCG(randomSeed+3, randomSeed^0x2545f4914f6cdd1d))
	centres := make([][]float64, embeddingCentres)
	for index := range centres {
		centres[index] = unitVector(random)
	}
	return centres
}

func unitVector(random *rand.Rand) []float64 {
	vector := make([]float64, embeddingDimensions)
	for index := range vector {
		vector[index] = random.NormFloat64()
	}
	return normalise(vector)
}

func aroundCentre(centre []float64, random *rand.Rand) []float64 {
	offset := unitVector(random)
	vector := make([]float64, embeddingDimensions)
	for index := range vector {
		vector[index] = centre[index] + embeddingJitter*offset[index]
	}
	return normalise(vector)
}

func normalise(vector []float64) []float64 {
	length := 0.0
	for _, value := range vector {
		length += value * value
	}
	length = math.Sqrt(length)
	if length == 0 {
		return vector
	}
	for index := range vector {
		vector[index] /= length
	}
	return vector
}

func vectorLiteral(vector []float64) string {
	out := make([]byte, 0, embeddingDimensions*10)
	out = append(out, '[')
	for index, value := range vector {
		if index > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendFloat(out, value, 'f', 6, 64)
	}
	return string(append(out, ']'))
}
