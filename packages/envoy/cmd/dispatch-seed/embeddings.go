package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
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
	at := baseTime.Add(seedSpan)
	issueKeys := make([]string, min(batchRows, len(r.plan.issues)))
	if err := r.inItemBatches(ctx, "issue embedding inputs", len(r.plan.issues), batchRows,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			keys := issueKeys[:to-from]
			for i := range keys {
				keys[i] = r.plan.issues[from+i].Key
			}
			_, err := tx.Exec(ctx, `
				with input as materialized (
					select key, project_key, issue_embedding_text(title, issue_embedding_spec(key)) as body
					from issues where key = any($1)
				)
				insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, pending_since)
				select 'issue', key, body, encode(sha256(convert_to(body, 'UTF8')), 'hex'), project_key, $2
				from input
			`, keys, at)
			return err
		}); err != nil {
		return err
	}
	centres := newEmbeddingCentres()
	model, rowsToEmbed := embeddingModel, r.embeddedRows
	if r.sizes.embedder != "" {
		model, rowsToEmbed = r.sizes.embedder, r.everyWaitingRow
	}
	kinds, ids, err := rowsToEmbed(ctx)
	if err != nil {
		return err
	}
	random := rand.New(rand.NewPCG(randomSeed+2, randomSeed^0xd1b54a32d192ed03))
	literal := make([]string, 0, embeddingBatch)
	if err := r.inItemBatches(ctx, "embeddings", len(ids), embeddingBatch,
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
			if copies {
				if _, err := tx.Exec(ctx, `alter table public.embeddings disable trigger meaning_vectors_insert, disable trigger meaning_vectors_update`); err != nil {
					return fmt.Errorf("turn off the per-row copy into meaning_vectors for the batch: %w", err)
				}
			}
			if _, err := tx.Exec(ctx, `
				insert into embeddings
				       (kind, id, text_snapshot, content_hash, embedded_hash, covers, project_key, model, embedding, embedded_at, pending_since)
				select q.kind, q.id, q.text_snapshot, q.content_hash, q.content_hash, q.covers,
				       q.project_key, $1, v.embedding::vector, $2, q.pending_since
				  from unnest($3::text[], $4::text[], $5::text[]) as v (kind, id, embedding)
				  join embedding_queue q using (kind, id)
				on conflict (kind, id) do update
				   set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
				       embedded_hash = excluded.embedded_hash, covers = excluded.covers,
				       project_key = excluded.project_key, model = excluded.model, embedding = excluded.embedding,
				       embedded_at = excluded.embedded_at, pending_since = excluded.pending_since
			`, model, at, kinds[from:to], ids[from:to], literal); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				delete from embedding_queue q
				 using unnest($1::text[], $2::text[]) as v (kind, id)
				 where q.kind = v.kind and q.id = v.id
			`, kinds[from:to], ids[from:to]); err != nil {
				return err
			}
			if !copies {
				return nil
			}
			if _, err := tx.Exec(ctx, meaningVectorCopies, kinds[from:to], ids[from:to]); err != nil {
				return fmt.Errorf("copy the batch's vectors into meaning_vectors: %w", err)
			}
			if _, err := tx.Exec(ctx, `alter table public.embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`); err != nil {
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
	if _, err := r.database.Pool.Exec(ctx, `delete from search_upkeep_marks where source = any($1)`, upkeep.OwnSources); err != nil {
		return fmt.Errorf("clear the seed's search upkeep marks: %w", err)
	}
	if err := r.rebuildWindowAges(ctx); err != nil {
		return err
	}
	if r.sizes.embedder != "" {
		if _, err := r.database.Pool.Exec(ctx, `update public.meaning_vectors_fill set paused = true`); err != nil {
			return fmt.Errorf("pause the build of the per-project vector graphs: %w", err)
		}
	}
	r.subject.Model = model
	r.subject.QueryVectorRow = fmt.Sprintf("%s %s", kinds[0], ids[0])
	return nil
}

const windowAgeBatch = 10_000

func (r *seedRun) rebuildWindowAges(ctx context.Context) error {
	if r.upkeepTriggers.off == nil {
		return nil
	}
	lastKind, lastID := "", ""
	for {
		var nextKind, nextID *string
		var kinds, ids []string
		if err := r.database.Pool.QueryRow(ctx, `
			with page as materialized (
				select kind, id from embeddings where (kind, id) > ($1, $2) order by kind, id limit $3
			)
			select (select kind from page order by kind desc, id desc limit 1),
			       (select id from page order by kind desc, id desc limit 1),
			       coalesce(array_agg(kind) filter (where kind in `+refs.WindowKinds+`), '{}'),
			       coalesce(array_agg(id) filter (where kind in `+refs.WindowKinds+`), '{}')
			  from page
		`, lastKind, lastID, windowAgeBatch).Scan(&nextKind, &nextID, &kinds, &ids); err != nil {
			return fmt.Errorf("read the windows whose ages the seed rebuilds: %w", err)
		}
		if nextKind == nil {
			return nil
		}
		if len(ids) > 0 {
			if _, err := r.database.Pool.Exec(ctx, upkeep.RefreshWindowAges, kinds, ids); err != nil {
				return fmt.Errorf("rebuild the window ages: %w", err)
			}
		}
		lastKind, lastID = *nextKind, *nextID
	}
}

func (r *seedRun) everyWaitingRow(ctx context.Context) (kinds, ids []string, err error) {
	rows, err := r.database.Pool.Query(ctx, `select kind, id from embedding_queue order by kind, id`)
	if err != nil {
		return nil, nil, fmt.Errorf("read the rows of embedding_queue: %w", err)
	}
	var kind, id string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, func() error {
		kinds, ids = append(kinds, kind), append(ids, id)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the rows of embedding_queue: %w", err)
	}
	return kinds, ids, nil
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
	if err := r.database.Pool.QueryRow(ctx, `select count(*) = 2 from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgenabled = 'O'
		  and tgname in ('meaning_vectors_insert', 'meaning_vectors_update')`).
		Scan(&stands); err != nil {
		return false, fmt.Errorf("read the triggers meaning_vectors_insert and meaning_vectors_update of embeddings: %w", err)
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
		          from embedding_queue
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
