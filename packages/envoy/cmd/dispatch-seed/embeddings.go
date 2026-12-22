package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// defaultEmbeddingModel is the `model` every seeded vector carries where the run names no other
// (--embedding-model). The command prints the model the run took, so a meaning measurement binds
// the same value the rows hold ($11 of the meaning statement of the present,
// searchBM25MeaningPage).
const defaultEmbeddingModel = "seed-embed-v1"

// embeddingDimensions is the width of `embeddings.embedding`, vector(1536) since migration 0072.
const embeddingDimensions = 1536

// embeddingCentres is how many clusters the vectors are drawn around, and embeddingJitter how far
// a row is drawn from its centre. Two random vectors of 1,536 dimensions are near orthogonal, so
// vectors drawn uniformly score about zero against a random query and every meaning arm of search
// would return nothing: below api/search.go's searchMeaningFloor of 0.25 a row never reaches the
// legs at all. A row drawn as normalise(centre + jitter * unit) scores about 1/sqrt(1+jitter^2)
// against its centre - 0.89 at this jitter - and about zero against any other centre, so a query
// taken from a centre finds that centre's rows and only those.
const (
	embeddingCentres = 50
	embeddingJitter  = 0.5
)

// embeddingBatch is how many rows one update statement carries. Each vector is about 11 KB of
// text, so a larger batch would make one statement several hundred megabytes.
const embeddingBatch = 200

// embeddingShare is which rows the seed gives a vector to. The zero value is the seed's own rule
// (embeddedRows): every other issue in plan order, and the first window by id of every other
// document, ask, comment and message in plan order. A share, which --embedded-fraction selects,
// gives a vector to that share of the issues in plan order and of the window rows of each window
// kind in id order, spread evenly over each list (takes): a share near 1 embeds nearly every
// window of every owner, as a deployment whose queue has caught up holds them, where the seed's
// own rule embeds one window of half the owners.
type embeddingShare struct {
	// The share is numerator / 2^shift, which is exactly the float64 it was made from, since a
	// float64 is a 53-bit integer times a power of two; a numerator of 0 is the seed's own rule.
	numerator uint64
	shift     uint
}

// newEmbeddingShare is the share fraction names, every float64 above 0 and at most 1 taken as
// it is. It refuses any other; the error reads after the fraction's name and never quotes the
// fraction, which can be a value meant for another flag.
func newEmbeddingShare(fraction float64) (embeddingShare, error) {
	if !(fraction > 0 && fraction <= 1) {
		return embeddingShare{}, errors.New("must be above 0 and at most 1")
	}
	// fraction = mantissa × 2^exponent with mantissa in [0.5, 1), whose 53 bits make it an
	// integer once shifted 53 places.
	mantissa, exponent := math.Frexp(fraction)
	numerator := uint64(math.Ldexp(mantissa, 53))
	zeros := bits.TrailingZeros64(numerator)
	return embeddingShare{numerator: numerator >> zeros, shift: uint(53 - exponent - zeros)}, nil
}

// takes answers whether the row at index of a list gets a vector under the share. The rows it
// takes are spread evenly: the first row is always taken, and of the first n rows it takes
// 1 + floor((n-1) * share), within one row of the share of n. The row at index is taken where
// floor(index * share) passes floor((index-1) * share), which, with the share at most 1, is where
// index * numerator modulo 2^shift is below the numerator; the product is 128 bits wide, so the
// answer is exact for every share and index.
func (s embeddingShare) takes(index int) bool {
	high, low := bits.Mul64(uint64(index), s.numerator)
	switch {
	case s.shift >= 128:
		return high == 0 && low < s.numerator
	case s.shift >= 64:
		return high&(1<<(s.shift-64)-1) == 0 && low < s.numerator
	default:
		return low&(1<<s.shift-1) < s.numerator
	}
}

// String is the rule in the words the report prints. A share is printed as the shortest decimal
// that reads back as the same float64, so the report names the very fraction the run took.
func (s embeddingShare) String() string {
	if s.numerator == 0 {
		return "the seed's own rule: every other issue in plan order, and the first window by id of " +
			"every other document, ask, comment and message in plan order"
	}
	fraction := strconv.FormatFloat(math.Ldexp(float64(s.numerator), -int(s.shift)), 'g', -1, 64)
	return "--embedded-fraction " + fraction + ": " + fraction + " of the issues in plan order and " +
		"of the window rows of each document, ask, comment and message kind in id order, spread evenly"
}

// hnswBuildSettings keep the index build out of the host's shared memory. A parallel maintenance
// operation asks for a dynamic shared memory segment sized by maintenance_work_mem, which lives
// in /dev/shm, and a container holds that to 64 MB: CI's Postgres service refused one at
// 63,999,456 bytes ("could not resize shared memory segment … No space left on device") on two
// runs of this seed, whose embeddings heap of 13 MB at scale 0.01 is past
// min_parallel_table_scan_size and so earns the build its workers. A build with no maintenance
// workers holds its graph in the backend's own memory and asks the host for nothing, which is
// the whole of what is needed here. How much memory that graph may take is the cluster's to say
// (maintenance_work_mem), and the measurement protocol sets it: a bound written here would
// override it, and at this tool's default scale — about 285,000 vectors — too small a one puts
// pgvector back on the per-row on-disk insertions that dropping the index exists to avoid.
var hnswBuildSettings = []string{
	`set local max_parallel_maintenance_workers = 0`,
}

// writeEmbeddings gives a vector to every row embeddedRows names: by the seed's own rule half the
// issues, and one window of each of half the documents, asks, comments and messages, or the
// share --embedded-fraction names (embeddingShare). Each vector carries the run's model
// (seedRun.model), so a database a server will serve holds its vectors under that server's
// embedder identity from the first write and never needs them rewritten, which would build each
// HNSW index again. It drops every HNSW index of embeddings first (hnswIndexes) and builds each
// again after: about 285,000 per-row insertions into an HNSW index at scale 1 would dominate the
// run, where one build at the cluster's maintenance memory is a fraction of it (the plan's
// Decision "The seed drops and rebuilds the HNSW index around its vector writes"). Each build is
// serial and bounded, for the reason hnswBuildSettings gives. Each vector is written at its row's
// content_hash, and by this step every issue's row holds its title and spec, which the settle step
// wrote where a spec's version owed it (settleOwedIssueTexts), so an issue's vector stands for the
// text the server's queue would embed.
//
// Where embeddings carries the per-row copy into meaning_vectors (perRowCopyStands), each batch
// copies its vectors there in one statement (meaningVectorCopies) with that trigger off for the
// batch, rather than through it: the trigger runs meaning_vectors_sync once for each vector, and
// that function plans each of its statements again on each call (plan_cache_mode =
// force_custom_plan). At scale 0.05 on the test server this step took 1m43.8s through the
// trigger and 13.1s with this copy's first form, with the same rows in meaning_vectors; a vector
// through the trigger read 213 to 300 buffers, where the update and the batch's copy read 83 to
// 169. The trigger goes off and on again inside the batch's transaction (ALTER TABLE ... DISABLE
// TRIGGER, which takes SHARE ROW EXCLUSIVE on embeddings until the batch ends, and nothing else
// writes the seed's database), so a batch that fails rolls the turn-off back with its rows, and
// the trigger is enabled after every batch, committed or not. That lock conflicts with the SHARE
// UPDATE EXCLUSIVE lock autovacuum takes, so during this step an autovacuum or autoanalyze of
// embeddings is cancelled when a batch waits on it, or skipped while a batch holds the lock; the
// seed's last step, vacuum (analyze) of the whole database (seedRun.vacuum, settle.go), does that
// work.
// session_replication_role = replica would turn off every ordinary trigger of every table
// instead, among them the statement trigger of embeddings that the seed's writes need,
// search_coverage_embeddings_update, which counts the coverage.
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
			for index := from; index < to; index++ {
				centre := centres[index%embeddingCentres]
				// The first row of each cluster is the centre itself, so the command can name a
				// row whose vector is exactly the query a measurement binds.
				if index < embeddingCentres {
					literal = append(literal, vectorLiteral(centre))
					continue
				}
				literal = append(literal, vectorLiteral(aroundCentre(centre, random)))
			}
			if copies {
				if _, err := tx.Exec(ctx, `alter table public.embeddings disable trigger meaning_vectors_update`); err != nil {
					return fmt.Errorf("turn off the per-row copy into meaning_vectors for the batch: %w", err)
				}
			}
			if _, err := tx.Exec(ctx, `
				update embeddings e
				   set embedding = v.embedding::vector, model = $1, embedded_hash = e.content_hash,
				       embedded_at = $2, pending_since = $2, next_attempt_at = $2, attempt_count = 0
				  from unnest($3::text[], $4::text[], $5::text[]) as v (kind, id, embedding)
				 where e.kind = v.kind and e.id = v.id
			`, r.model, at, kinds[from:to], ids[from:to], literal); err != nil {
				return err
			}
			if !copies {
				return nil
			}
			if _, err := tx.Exec(ctx, meaningVectorCopies, kinds[from:to], ids[from:to]); err != nil {
				return fmt.Errorf("copy the batch's vectors into meaning_vectors: %w", err)
			}
			if _, err := tx.Exec(ctx, `alter table public.embeddings enable trigger meaning_vectors_update`); err != nil {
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
	r.subject.Model = r.model
	r.subject.QueryVectorRow = fmt.Sprintf("%s %s", kinds[0], ids[0])
	return nil
}

// hnswIndex is one HNSW index of embeddings: its name, and the statement that builds it as the
// database holds it (pg_get_indexdef), without CONCURRENTLY, which the seed's own transaction
// cannot run.
type hnswIndex struct{ name, create string }

// hnswIndexes reads from the catalog every HNSW index of embeddings that the database holds, by
// its access method, before the seed drops it. A vector written while an index stands is one
// per-row insertion into it, so each is dropped before the writes and built again after, as the
// database held it: a database migrated to an earlier release (--no-migrate) gets back the
// indexes it had and no other, such as the per-kind ones of migrations 20261206023335 to
// 20261206023337 that a release before them never built.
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

// perRowCopyStands reports whether embeddings carries the trigger meaning_vectors_update
// (migration 20261212052521) enabled as that migration made it, for every ordinary session: the
// trigger that copies each vector written into meaning_vectors, which writeEmbeddings turns off
// for each batch and stands in for. A database migrated to a release before meaning_vectors
// (--no-migrate) has no such trigger, and the seed writes no copy there, as that release's
// triggers would write none.
func (r *seedRun) perRowCopyStands(ctx context.Context) (bool, error) {
	var stands bool
	if err := r.database.Pool.QueryRow(ctx, `select exists (select 1 from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname = 'meaning_vectors_update' and tgenabled = 'O')`).
		Scan(&stands); err != nil {
		return false, fmt.Errorf("read the trigger meaning_vectors_update of embeddings: %w", err)
	}
	return stands, nil
}

// meaningVectorCopies writes for the vectors of one batch, the rows of embeddings ($1, $2 are their
// kinds and ids), what meaning_vectors_sync (latest body 20261217104501) writes for each, in one
// statement for the batch. It reads each row once, with its owner (meaning_vectors_owner), into
// the materialized batch that both of its writes read. A row whose owner it finds in a project gets
// the copy the function inserts, by the same insert: every seeded project's partition stands
// before this step (ensureMeaningVectorPartitions), so the function would insert that copy rather
// than queue the owner to wait for its partition. A row of the five kinds the function copies
// whose owner it does not find, such as a window of a deleted comment, gets no copy, and its
// owner's repair is queued, one for each such row, as the function queues it
// (meaning_vectors_sync_owner, by the issue's key or by the owner key a window's id begins with). A
// row of any other kind gets neither, as the function returns at once for it. On either path the
// function first deletes a copy the row held before the write, from the partition the row's
// project_key before the write or its owner names, or from every partition where neither names
// one; those deletes find nothing on the seed's rows, which held no vector and so no copy before
// the batch. The owner advisory lock the function takes keeps it from the server's fill, and no
// server runs on the seed's database.
//
// The five kinds are tested on the batch's rows, in the repairs, and never on embeddings. There,
// beside embedding is not null, they imply the predicate of the partial index
// embeddings_vector_model (migration 20261204071104), and the planner reads the batch through that
// index rather than by the primary key. The step plans with statistics from before its first
// vector, which price the index at one row while it holds every vector the step has written so
// far. PostgreSQL may move a prepared statement to its generic plan after five executions; in a
// measured run of the scale 0.05 seed's 72 batches it had (pg_prepared_statements: 74 generic
// plans, 5 custom), and that plan read the batch's 200 ids again for each row the index gave. At
// scale 0.05 the 61st of the 72 batches read 12,200 rows of the index and discarded 2,439,800
// pairs of rows; the step took 15.4 s with the kinds tested on embeddings and 8.0 s with the
// statement before the repairs, which tested no kind, on a quiet machine. With the kinds tested in
// the repairs, as here, the step took 5.83 s and 5.77 s against 5.63 s and 5.96 s for that
// statement, alternated in one Job on another quiet machine
// (TestTheBatchCopyReadsEmbeddingsByItsKeyOnTheGenericPlan holds the plan). Reading the vector
// into the materialized batch costs nothing measurable: the batch holds each vector as a pointer
// to its TOAST value, under 50 kB for 200 rows.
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

// windowedKinds is each kind of row meaning search embeds in windows of its blocks rather than
// whole, in the order embeddedRows takes them: a document's, an ask's, a comment's and a
// message's. Each holds the embeddings kind of its windows, how many rows of the kind the plan
// holds, and the owner key of the plan's row at an index, which each of that row's windows' ids
// begins with (refs.writeWindows). refs.WindowKinds is the same kinds as a literal SQL list, the
// list embeddings_window_owner's partial predicate names (migration 20261102233630).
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

// embeddedRows is every (kind, id) that gets a vector, in the order the vectors are drawn. Under
// a share it is sharedRows. By the seed's own rule it is every other issue in plan order, then
// the first window by id of every other document, ask, comment and message in plan order. An
// issue is embedded whole, through its own row; the other four are embedded in windows of their
// blocks, and since migrations 20261102233626 to 20261102233629 hold no row of their own kind,
// so a vector on a row of the kind itself would be a vector on nothing and every window arm of
// meaning search would read no row. One window for each owner keeps the count of the rule before
// windows, one vector for half the rows of each kind (about 285,000 at scale 1); an owner with no
// window gets none.
//
// The issues' rows are the triggers', queued when the seed wrote each issue, and the windows are
// the ones refs.WriteDocumentWindows and refs.WriteItemWindows wrote in the steps before this
// one, read back here, so every row named is an update, not an insert. The issues come first so
// the rows the clusters' centres go to (writeEmbeddings) and the query vector's row are issues,
// as they were before windows.
func (r *seedRun) embeddedRows(ctx context.Context) (kinds, ids []string, err error) {
	if r.embedded.numerator > 0 {
		return r.sharedRows(ctx)
	}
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
	// A window's id is "<owner key>#<its first block>" (refs.writeWindows). The first window of
	// every owner is read in one pass over the window rows and joined to the owners the rule takes.
	// A probe for each owner's first window by id (order by id limit 1) is one the planner answers
	// by walking the primary key of (kind, id) in order until a row of the owner turns up: at scale
	// 0.01 it read 1,850 comment windows for each comment, half of them, which at scale 1 is about
	// 185,000 rows for each of the 185,000 comments the rule takes.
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

// sharedRows is embeddedRows under a share: the share of the issues in plan order, then the share
// of each window kind's rows, in windowedKinds' order and by id within a kind, the ids compared
// byte by byte so the order is no collation's. Every window an owner has is a row of the list, so
// a share near 1 reaches its windows after the first too. The share's first row is always taken,
// so the first row is the plan's first issue, the query vector's row. The window rows are judged
// as they are scanned, so no list of a kind's every window is held.
func (r *seedRun) sharedRows(ctx context.Context) (kinds, ids []string, err error) {
	for index, issue := range r.plan.issues {
		if r.embedded.takes(index) {
			kinds = append(kinds, "issue")
			ids = append(ids, issue.Key)
		}
	}
	var id string
	for _, windowed := range windowedKinds {
		rows, err := r.database.Pool.Query(ctx,
			`select id from embeddings where kind = $1 order by id collate "C"`, windowed.kind)
		if err != nil {
			return nil, nil, fmt.Errorf("read the %s windows: %w", windowed.kind, err)
		}
		index := 0
		if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
			if r.embedded.takes(index) {
				kinds = append(kinds, windowed.kind)
				ids = append(ids, id)
			}
			index++
			return nil
		}); err != nil {
			return nil, nil, fmt.Errorf("read the %s windows: %w", windowed.kind, err)
		}
	}
	return kinds, ids, nil
}

// newEmbeddingCentres is the cluster centres, each a unit vector from the run's fixed seed.
func newEmbeddingCentres() [][]float64 {
	random := rand.New(rand.NewPCG(randomSeed+3, randomSeed^0x2545f4914f6cdd1d))
	centres := make([][]float64, embeddingCentres)
	for index := range centres {
		centres[index] = unitVector(random)
	}
	return centres
}

// unitVector is a vector of embeddingDimensions normal components, normalised.
func unitVector(random *rand.Rand) []float64 {
	vector := make([]float64, embeddingDimensions)
	for index := range vector {
		vector[index] = random.NormFloat64()
	}
	return normalise(vector)
}

// aroundCentre is one row's vector: its centre pushed in a random direction by embeddingJitter
// and normalised again.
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

// vectorLiteral is a vector as pgvector reads one. Six decimals is far finer than the differences
// cosine distance turns on here and keeps a row's text to about 11 KB.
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
