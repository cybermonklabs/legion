package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var projectedTables = slices.Sorted(maps.Keys(censustest.ProjectedColumns()))

// TestAProjectionRowCommitsOnlyWithItsNode holds the rule the projections rest on, that a row of
// one is written only by a transaction that writes the row's node in the store first and the two
// commit together or not at all: a failure injected between the two writes leaves neither side,
// a row whose node was never written is refused inside the statement that writes it, the real
// write paths leave every row they insert with its node and its tuples from the transaction that
// inserted the row, and an update of a column a tuple projects carries the transaction of the
// tuple it appended. The check of the migrations reads files alone, so it runs before
// newProjectionRun, which skips the test where there is no database.
func TestAProjectionRowCommitsOnlyWithItsNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("no migration writes a projected table", func(t *testing.T) {
		requireNoMigrationWritesAProjection(t)
	})
	run := newProjectionRun(t)
	t.Run("a row naming a node the store does not hold is refused inside the statement", func(t *testing.T) {
		requireTheForeignKeyRefusesInsideTheStatement(t, ctx, run)
	})
	t.Run("a write rolled back leaves no row committed", func(t *testing.T) {
		requireOneTransactionPerWrite(t, ctx, run)
	})
	t.Run("no deferred check on a projected table beyond the allowed marks and copies", func(t *testing.T) {
		requireNoUnexpectedDeferredCheckOnAProjection(t, ctx, run)
	})
	t.Run("a failure between the two writes leaves neither side", func(t *testing.T) {
		requireNeitherSideSurvivesAFailure(t, ctx, run)
	})
	t.Run("the real write paths leave every row they insert with its node and its tuples", func(t *testing.T) {
		requireEveryRowHasItsNodeAndTuples(t, ctx, run)
	})
	t.Run("a reparent's row carries the transaction of the part_of tuple it appended", func(t *testing.T) {
		requireAReparentCarriesItsTuplesTransaction(t, ctx, run)
	})
	t.Run("two writers over one node commit one after the other", func(t *testing.T) {
		requireTwoWritersOverOneNodeCommitInTurn(t, ctx, run)
	})
	t.Run("no kind outside the list this change moves reached the store", func(t *testing.T) {
		requireOnlyTheMovedKindsReachedTheStore(t, ctx, run)
	})
	t.Run("the kind guard refuses additional catalogue rows and tuple sources", func(t *testing.T) {
		requireProjectionKindControls(t, ctx, run)
	})
	t.Run("no stored function or trigger writes a projected table", func(t *testing.T) {
		requireNoStoredFunctionWritesAProjection(t, ctx, run)
	})
	t.Run("the deferred counters mark the comment and its replies only at commit", func(t *testing.T) {
		requireProjectionCountersMarkAtCommit(t, ctx, run)
	})
	t.Run("neither deferred counter checks the projection's node", func(t *testing.T) {
		requireProjectionCountersIgnoreNodeIntegrity(t, ctx, run)
	})
}

type projectionRun struct {
	handler       http.Handler
	database      *store.Store
	issue         string
	specID        string
	specRef       string
	project       string
	comments      []string
	projectID     string
	moverID       string
	documentClock *clocktest.Fake
	catalogue     projectionCatalogue
}

func newProjectionRun(t *testing.T) *projectionRun {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	clock := clocktest.Held()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecordAt(t, w, sessions, "s1", clock.Now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	documentClock := clocktest.New(time.Now())
	database := storetest.TracedStore(t, storetest.Open(t), connectionWatch{})
	catalogue := expectedProjectionCatalogue(t, database)
	if faults, err := projectionKindFaults(context.Background(), database.Pool, catalogue); err != nil || len(faults) != 0 {
		t.Fatalf("the catalogue before the workload: %v; %v", faults, err)
	}
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock, store: database, documentClock: documentClock,
	})
	issue := createInteractionIssue(t, handler, "PROJ", "A projection of its node",
		"# Spec\n\nA passage the anchor names.\n")
	run := &projectionRun{handler: handler, database: database, issue: issue.Key, specID: issue.PrimaryArtifactID, project: "PROJ", documentClock: documentClock, catalogue: catalogue}
	if err := database.Pool.QueryRow(context.Background(),
		`select ref_key from artifacts where id = $1::uuid`, run.specID).Scan(&run.specRef); err != nil {
		t.Fatalf("read the spec's address: %v", err)
	}

	plain := createThreadComment(t, handler, run.issue, map[string]any{"body": "A plain remark."}, "alice")
	anchored := createThreadComment(t, handler, run.issue, map[string]any{
		"body": "A remark on the passage.", "anchor": map[string]any{"artifact": "spec", "quote": "passage"},
	}, "alice")
	document := createProjectDocument(t, handler, run.project, "Design notes",
		"# Design notes\n\nA project passage citing dispatch://"+run.issue+".\n")
	run.projectID = document.ID
	owned := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "A remark the document owns.",
	}, "alice")
	if owned.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", owned.Code, owned.Body.String())
	}
	ownedComment := decodeBody[model.Comment](t, owned)
	run.moverID = createProjectDocument(t, handler, run.project, "Moves", moverMarkdown).ID

	mentioned := decodeMentionedComment(t, postMentionedComment(t, handler, run.issue, map[string]any{
		"body": "Can this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mentioned.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it can ship.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer the mention: status=%d body=%s", answered.Code, answered.Body.String())
	}
	reply := decodeBody[model.Comment](t, answered)
	run.comments = []string{plain.ID, anchored.ID, ownedComment.ID, mentioned.ID, reply.ID}
	// Each document the run wrote owes a settlement, and the rows the subtests read are what the
	// real write paths left, the settlements' among them: the run settles every document before it
	// is answered, so the subtests read those rows and no settlement runs beside one. The wait reads
	// the rows the settlements leave the store with: no settlement owed, the block index of each of
	// the three documents (document_blocks) and the link the project document's citation holds
	// (block_refs).
	awaitSettledOn(t, "the run's documents to settle (owed, then the document_blocks rows of the spec, the project document and the mover, then the block_refs rows)", func() (string, bool) {
		var owed, spec, project, mover, links int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from doc_settlements_pending),
			       (select count(*) from document_blocks where artifact_id = $1::uuid),
			       (select count(*) from document_blocks where artifact_id = $2::uuid),
			       (select count(*) from document_blocks where artifact_id = $3::uuid),
			       (select count(*) from block_refs)
		`, run.specID, run.projectID, run.moverID).Scan(&owed, &spec, &project, &mover, &links); err != nil {
			t.Fatalf("read the run's settlements owed and its block index rows: %v", err)
		}
		return fmt.Sprintf("%d owed; document_blocks: spec %d, project document %d, mover %d; block_refs %d", owed, spec, project, mover, links),
			owed == 0 && spec > 0 && project > 0 && mover > 0 && links > 0
	}, documentClock)
	return run
}

func requireTheForeignKeyRefusesInsideTheStatement(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, check := range []struct {
		table string
		sql   string
		args  []any
	}{
		{
			table: "comments",
			sql: `insert into comments (issue_key, author, body, node_kind, node_address)
				values ($1, '{"kind":"user","id":"alice"}', 'A row whose node was never written.', $2, gen_random_uuid()::text)`,
			args: []any{run.issue, graphstore.KindComment},
		},
		{
			table: "document_blocks",
			sql: `update document_blocks set node_kind = $1, node_address = gen_random_uuid()::text
				where (artifact_id, block_id) = (select artifact_id, block_id from document_blocks order by artifact_id, block_id limit 1)`,
			args: []any{refs.BlockNodeKind},
		},
		{
			table: "block_refs",
			sql: `update block_refs set node_kind = $1, node_address = gen_random_uuid()::text
				where (artifact_id, block_id, from_node, kind, to_kind, to_id) = (
					select artifact_id, block_id, from_node, kind, to_kind, to_id
					from block_refs order by artifact_id, block_id, from_node, kind, to_kind, to_id limit 1
				)`,
			args: []any{refs.BlockNodeKind},
		},
	} {
		tx, err := run.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the write with no node: %v", check.table, err)
		}
		if _, err := tx.Exec(ctx, `set constraints all deferred`); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: defer constraints: %v", check.table, err)
		}
		_, err = tx.Exec(ctx, check.sql, check.args...)
		if !store.ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: write naming no node answered %v, want %s", check.table, err, pgerrcode.ForeignKeyViolation)
		}
		if _, err := tx.Exec(ctx, `select 1`); err == nil {
			_ = tx.Rollback(ctx)
			t.Errorf("%s: transaction read on after refusal, so the foreign key was not checked immediately", check.table)
			continue
		}
		_ = tx.Rollback(ctx)
	}
}

func requireNoUnexpectedDeferredCheckOnAProjection(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	deferred, err := projectionDeferredObjects(ctx, run.database.Pool)
	if err != nil {
		t.Fatalf("read the deferred checks of the projected tables: %v", err)
	}
	expected := []string{
		"comments constraint comments_scope_marks deferred=true type=t",
		"comments constraint comments_watermark deferred=true type=t",
		"comments constraint meaning_vectors_comment_hidden deferred=true type=t",
		"comments constraint meaning_vectors_comment_hidden_delete deferred=true type=t",
		"comments trigger comments_scope_marks function=public.comments_scope_marks enabled=A deferred=true events=29",
		"comments trigger comments_watermark function=public.comments_watermark enabled=A deferred=true events=29",
		"comments trigger meaning_vectors_comment_hidden function=public.meaning_vectors_owner_hidden enabled=O deferred=true events=17",
		"comments trigger meaning_vectors_comment_hidden_delete function=public.meaning_vectors_owner_hidden enabled=O deferred=true events=9",
	}
	if !slices.Equal(deferred, expected) {
		t.Errorf("the projected tables carry deferred objects %v, want only the two cache counters and the two that take a hidden comment out of meaning_vectors %v", deferred, expected)
	}
	keys, err := readStrings(ctx, run.database.Pool, `
		select c.relname || ' deferred=' || n.condeferrable::text
		from pg_constraint n join pg_class c on c.oid = n.conrelid
		join pg_namespace s on s.oid = c.relnamespace
		where s.nspname = current_schema() and c.relname = any($1)
		  and n.contype = 'f' and n.confrelid = 'graph_nodes'::regclass
		order by 1
	`, projectedTables)
	if err != nil {
		t.Fatalf("read the node foreign keys: %v", err)
	}
	if want := []string{"block_refs deferred=false", "comments deferred=false", "document_blocks deferred=false"}; !slices.Equal(keys, want) {
		t.Errorf("the node foreign keys are %v, want one immediate key on each table: %v", keys, want)
	}
	tx, err := run.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		create constraint trigger projection_extra_deferred after update on comments
		deferrable initially deferred for each row execute function public.comments_watermark()
	`); err != nil {
		t.Fatalf("plant an additional deferred counter: %v", err)
	}
	planted, err := projectionDeferredObjects(ctx, tx)
	if err != nil || slices.Equal(planted, expected) || !slices.Contains(planted,
		"comments trigger projection_extra_deferred function=public.comments_watermark enabled=O deferred=true events=17") {
		t.Fatalf("the additional deferred counter was not detected: %v; %v", planted, err)
	}
}

func projectionDeferredObjects(ctx context.Context, query store.Queryer) ([]string, error) {
	return readStrings(ctx, query, `
		select c.relname || ' constraint ' || n.conname || ' deferred=' || n.condeferred::text || ' type=' || n.contype::text
		from pg_constraint n join pg_class c on c.oid = n.conrelid
		join pg_namespace s on s.oid = c.relnamespace
		where s.nspname = current_schema() and c.relname = any($1) and n.condeferrable
		union all
		select c.relname || ' trigger ' || t.tgname || ' function=' || f.nspname || '.' || p.proname
			|| ' enabled=' || t.tgenabled::text || ' deferred=' || t.tginitdeferred::text || ' events=' || t.tgtype::text
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		join pg_namespace s on s.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid join pg_namespace f on f.oid = p.pronamespace
		where s.nspname = current_schema() and c.relname = any($1) and t.tgdeferrable
		order by 1
	`, projectedTables)
}

type projectionCatalogue struct {
	nodes  []string
	tuples []string
}

func readProjectionCatalogue(ctx context.Context, query store.Queryer) (projectionCatalogue, error) {
	var catalogue projectionCatalogue
	var err error
	catalogue.nodes, err = readStrings(ctx, query, `
		select to_jsonb(n)::text from graph_nodes n where kind in ('constraint', 'lens_kind') order by 1
	`)
	if err != nil {
		return catalogue, err
	}
	catalogue.tuples, err = readStrings(ctx, query, `
		select (to_jsonb(t) - 'seq')::text from graph_tuples t
		where from_kind in ('constraint', 'lens_kind') order by 1
	`)
	return catalogue, err
}

func expectedProjectionCatalogue(t *testing.T, database *store.Store) projectionCatalogue {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		create temporary table graph_nodes on commit drop as select * from public.graph_nodes with no data;
		create temporary table graph_tuples on commit drop as select * from public.graph_tuples with no data;
		set local search_path = pg_temp, public
	`); err != nil {
		t.Fatalf("make isolated catalogue tables: %v", err)
	}
	for _, seed := range []struct {
		version int
		digest  string
	}{
		{20261123174710, "14942c7694e550ce66b95e935b4ce5c05a58a0ebaf0c9c58931960182e28005f"},
		{20261123174720, "f35e1a963602cdd3824818464af6efe2773d6af0d94d1fabe774720c7ca8509c"},
	} {
		text, err := store.MigrationText(seed.version)
		if err != nil {
			t.Fatal(err)
		}
		if digest := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); digest != seed.digest {
			t.Fatalf("catalogue migration %d has digest %s, want the fixed seed %s", seed.version, digest, seed.digest)
		}
		if _, err := tx.Exec(ctx, text); err != nil {
			t.Fatalf("read catalogue migration %d into isolated tables: %v", seed.version, err)
		}
	}
	catalogue, err := readProjectionCatalogue(ctx, tx)
	if err != nil {
		t.Fatalf("read the fixed catalogue: %v", err)
	}
	if len(catalogue.nodes) != 44 || len(catalogue.tuples) != 176 {
		t.Fatalf("the two fixed migrations wrote %d catalogue nodes and %d tuples, want 44 and 176", len(catalogue.nodes), len(catalogue.tuples))
	}
	return catalogue
}

func projectionKindFaults(ctx context.Context, query store.Queryer, expected projectionCatalogue) ([]string, error) {
	allowed := []string{"block", "block_ref", "comment", "person", "session", "role", "page",
		"supertag", "attribute", "issue", "artifact", "ask", "message", "constraint", "lens_kind"}
	var faults []string
	for _, sql := range []string{"select distinct kind from graph_nodes", "select distinct from_kind from graph_tuples"} {
		kinds, err := readStrings(ctx, query, sql+" order by 1")
		if err != nil {
			return nil, err
		}
		for _, kind := range kinds {
			if !slices.Contains(allowed, kind) {
				faults = append(faults, sql+": unexpected "+kind)
			}
		}
	}
	actual, err := readProjectionCatalogue(ctx, query)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(actual.nodes, expected.nodes) {
		faults = append(faults, fmt.Sprintf("catalogue nodes differ: got %v, want %v", actual.nodes, expected.nodes))
	}
	if !slices.Equal(actual.tuples, expected.tuples) {
		faults = append(faults, fmt.Sprintf("catalogue tuple sources or multiplicities differ: got %v, want %v", actual.tuples, expected.tuples))
	}
	return faults, nil
}

func requireOnlyTheMovedKindsReachedTheStore(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	faults, err := projectionKindFaults(ctx, run.database.Pool, run.catalogue)
	if err != nil || len(faults) != 0 {
		t.Fatalf("the store after the workload: %v; %v", faults, err)
	}
}

func requireProjectionKindControls(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, plant := range []struct{ name, fault, sql string }{
		{"additional constraint node", "catalogue nodes differ", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select kind, id || '-extra', supertag, visibility, state, attributes, made_at, made_by, source_event
			from graph_nodes where kind = 'constraint' order by id limit 1
		`},
		{"additional lens kind node", "catalogue nodes differ", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select kind, id || '-extra', supertag, visibility, state, attributes, made_at, made_by, source_event
			from graph_nodes where kind = 'lens_kind' order by id limit 1
		`},
		{"unexpected node kind", "select distinct kind from graph_nodes: unexpected risk", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'risk', id || '-extra', supertag, visibility, state, attributes, made_at, made_by, source_event
			from graph_nodes where kind = 'constraint' order by id limit 1
		`},
		{"repeated seed tuple", "catalogue tuple sources or multiplicities differ", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted
			from graph_tuples where from_kind = 'lens_kind' order by seq limit 1
		`},
		{"unexpected tuple source kind", "select distinct from_kind from graph_tuples: unexpected risk", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			select 'risk', from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted
			from graph_tuples where from_kind = 'lens_kind' order by seq limit 1
		`},
	} {
		t.Run(plant.name, func(t *testing.T) {
			tx, err := run.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if faults, err := projectionKindFaults(ctx, tx, run.catalogue); err != nil || len(faults) != 0 {
				t.Fatalf("the unmodified control fixture already fails: %v; %v", faults, err)
			}
			tag, err := tx.Exec(ctx, plant.sql)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("plant %s: %d rows, %v", plant.name, tag.RowsAffected(), err)
			}
			faults, err := projectionKindFaults(ctx, tx, run.catalogue)
			if err != nil || !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, plant.fault) }) {
				t.Fatalf("%s did not report %q: %v; %v", plant.name, plant.fault, faults, err)
			}
		})
	}
}

func requireProjectionCountersMarkAtCommit(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	parent := run.comments[len(run.comments)-2]
	reply := run.comments[len(run.comments)-1]
	marks := func(query store.Queryer) []string {
		t.Helper()
		rows, err := readStrings(ctx, query, `
			select comment_id::text || ':' || seq::text from comment_list_marks
			where comment_id = any($1::uuid[]) order by comment_id
		`, []string{parent, reply})
		if err != nil || len(rows) != 2 {
			t.Fatalf("read both the parent's and reply's marks: %v; %v", rows, err)
		}
		return rows
	}
	before := marks(run.database.Pool)
	tx, err := run.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if tag, err := tx.Exec(ctx, `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1::uuid`, parent, run.projectID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change the parent's document scope: %d rows, %v", tag.RowsAffected(), err)
	}
	if during := marks(tx); !slices.Equal(during, before) {
		t.Fatalf("the cache marks changed before commit: got %v, want %v", during, before)
	}
	projected := func(query store.Queryer) []string {
		t.Helper()
		var rows []string
		for _, table := range projectedTables {
			found, err := readStrings(ctx, query, `select to_jsonb(p)::text || ' xmin=' || p.xmin::text || ' ctid=' || p.ctid::text from `+table+` p order by 1`)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, found...)
		}
		return rows
	}
	beforeCommit := projected(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the scope change and its cache marks: %v", err)
	}
	after := marks(run.database.Pool)
	for index := range before {
		if after[index] == before[index] {
			t.Errorf("the committed scope change left %s unchanged", before[index])
		}
	}
	if afterCommit := projected(run.database.Pool); !slices.Equal(afterCommit, beforeCommit) {
		t.Errorf("the deferred counters rewrote a protected projection: before %v; after %v", beforeCommit, afterCommit)
	}
}

func requireProjectionCountersIgnoreNodeIntegrity(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, operation := range []string{"insert", "update", "delete"} {
		t.Run(operation, func(t *testing.T) {
			tx, err := run.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `alter table comments drop constraint comments_node`); err != nil {
				t.Fatalf("isolate the counters from the immediate node foreign key: %v", err)
			}
			var id string
			if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `
				insert into comments (id, issue_key, author, body, node_kind, node_address)
				values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'A counter-only probe.', 'comment', $1)
			`, id, run.issue); err != nil {
				t.Fatalf("the counter-only insert with an absent node failed: %v", err)
			}
			if operation == "update" {
				if _, err := tx.Exec(ctx, `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1::uuid`, id, run.projectID); err != nil {
					t.Fatalf("the counter-only update with an absent node failed: %v", err)
				}
			}
			if operation == "delete" {
				if _, err := tx.Exec(ctx, `delete from comments where id = $1::uuid`, id); err != nil {
					t.Fatalf("the counter-only delete with an absent node failed: %v", err)
				}
			}
			if _, err := tx.Exec(ctx, `set constraints comments_watermark, comments_scope_marks immediate`); err != nil {
				t.Fatalf("a deferred cache counter enforced projection integrity on %s: %v", operation, err)
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists(select from graph_nodes where kind = 'comment' and id = $1)`, id).Scan(&held); err != nil || held {
				t.Fatalf("a counter created the missing node on %s: held=%t, %v", operation, held, err)
			}
		})
	}
}

type issuedStatement struct {
	sql  string
	pid  int32
	txid int64
}

type watchedTx struct {
	pgx.Tx
	statements []issuedStatement
	failBefore int
	abort      bool
	injected   bool
	traced     *watchedWrite
	backend    uint32
}

type connectionWatch struct{}

type watchedWriteKey struct{}

type tracedStatement struct {
	sql string
	pid uint32
}

type watchedWrite struct {
	mu         sync.Mutex
	statements []tracedStatement
}

func (w *watchedWrite) add(sql string, pid uint32) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.statements = append(w.statements, tracedStatement{sql: strings.Join(strings.Fields(sql), " "), pid: pid})
}

func (w *watchedWrite) all() []tracedStatement {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.statements)
}

func (w *watchedWrite) index(clause string) int {
	for position, statement := range w.all() {
		if strings.Contains(statement.sql, clause) {
			return position
		}
	}
	return -1
}

func (w *watchedTx) elsewhere() []string {
	var off []string
	for _, statement := range w.traced.all() {
		if statement.pid != w.backend {
			off = append(off, fmt.Sprintf("backend %d: %s", statement.pid, statement.sql))
		}
	}
	return off
}

func (connectionWatch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if write, watched := ctx.Value(watchedWriteKey{}).(*watchedWrite); watched {
		write.add(data.SQL, conn.PgConn().PID())
	}
	return ctx
}

func (connectionWatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The batch half: a statement sent in a batch is reported here rather than as a query start, and
// a write that batches its statements is watched as one that sends them one by one.
func (connectionWatch) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (connectionWatch) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if write, watched := ctx.Value(watchedWriteKey{}).(*watchedWrite); watched {
		write.add(data.SQL, conn.PgConn().PID())
	}
}

func (connectionWatch) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

var errInjected = errors.New("injected failure between the node write and the projection write")

func (w *watchedTx) before(ctx context.Context, sql string) error {
	if w.failBefore >= 0 && len(w.statements) == w.failBefore && !w.injected {
		w.injected = true
		if !w.abort {
			return errInjected
		}
		_, _ = w.Tx.Exec(ctx, `select 1 / 0`)
	}
	statement := issuedStatement{sql: strings.Join(strings.Fields(sql), " ")}
	if err := w.Tx.QueryRow(ctx, `
		select activity.pid, txid_current() from pg_stat_activity activity where activity.pid = pg_backend_pid()
	`).Scan(&statement.pid, &statement.txid); err != nil {
		statement.pid, statement.txid = 0, 0
	}
	w.statements = append(w.statements, statement)
	return nil
}

func (w *watchedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := w.before(ctx, sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return w.Tx.Exec(ctx, sql, args...)
}

func (w *watchedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := w.before(ctx, sql); err != nil {
		return nil, err
	}
	return w.Tx.Query(ctx, sql, args...)
}

func (w *watchedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := w.before(ctx, sql); err != nil {
		return errorRow{err}
	}
	return w.Tx.QueryRow(ctx, sql, args...)
}

// SendBatch records each statement of a write phase's batch (store.WriteBatch) as Exec records
// one, in the order the batch holds them, and then sends the batch. A failure injected at one of
// them fails the whole batch, as the batch is sent at once: none of its statements runs.
func (w *watchedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, queued := range b.QueuedQueries {
		if err := w.before(ctx, queued.SQL); err != nil {
			return errorBatch{err}
		}
	}
	return w.Tx.SendBatch(ctx, b)
}

type errorBatch struct{ err error }

func (r errorBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.err }
func (r errorBatch) Query() (pgx.Rows, error)         { return nil, r.err }
func (r errorBatch) QueryRow() pgx.Row                { return errorRow{r.err} }
func (r errorBatch) Close() error                     { return r.err }
func (r errorBatch) Tx() pgx.Tx                       { return nil }

type errorRow struct{ err error }

func (r errorRow) Scan(...any) error { return r.err }

func (w *watchedTx) after(ctx context.Context) error {
	if w.failBefore < 0 || w.injected {
		return nil
	}
	w.injected = true
	if !w.abort {
		return errInjected
	}
	_, err := w.Tx.Exec(ctx, `select 1 / 0`)
	return err
}

func (w *watchedTx) index(clause string) int {
	for position, statement := range w.statements {
		if strings.Contains(statement.sql, clause) {
			return position
		}
	}
	return -1
}

type projectionWriter struct {
	name  string
	table string
	write func(ctx context.Context, tx pgx.Tx) error
	left  func(ctx context.Context) ([]string, error)
}

func projectionWriters(t *testing.T, run *projectionRun) []projectionWriter {
	t.Helper()
	commentID := mustUUID(t, run)
	blockVersion := 900
	blockAddress := run.specRef + "#watched"
	return []projectionWriter{{
		name:  "the comment write",
		table: "comments",
		write: func(ctx context.Context, tx pgx.Tx) error {
			stored, err := commentStored(ctx, tx, commentID, model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC(),
				graphstore.VisibilityProject, nil, &run.projectID, run.project, nil)
			if err != nil {
				return err
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				graphstore.QueueNodes(b, stored.written)
				return nil
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				insert into comments (id, issue_key, author, body, node_kind, node_address)
				values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'A watched remark.', $3, $1)
			`, commentID, run.issue, graphstore.KindComment); err != nil {
				return err
			}
			return graphstore.Caused(ctx, tx, stored.written, graphstore.NoEvent)
		},
		left: func(ctx context.Context) ([]string, error) {
			return readStrings(ctx, run.database.Pool, `
				select 'comments ' || row_to_json(c)::text from comments c where c.id::text = $1
				union all
				select 'graph_nodes ' || row_to_json(n)::text from graph_nodes n where n.kind = 'comment' and n.id = $1
			`, commentID)
		},
	}, {
		name:  "the block index",
		table: "document_blocks",
		write: func(ctx context.Context, tx pgx.Tx) error {
			markdown := "# Watched\n\nA watched passage.\n"
			blocks := []model.ArtifactBlock{{ID: "watched", Type: "paragraph", From: 11, To: len(markdown) - 1}}
			_, won, written, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, run.specID, blockVersion, time.Now().UTC(), markdown, blocks, nil, nil, text.Origins{}, refs.TypedFacts{})
			if err != nil {
				return err
			}
			if !won {
				return fmt.Errorf("the pass at version %d lost the fence, so it wrote nothing to watch", blockVersion)
			}
			return graphstore.Caused(ctx, tx, written, graphstore.NoEvent)
		},
		left: func(ctx context.Context) ([]string, error) {
			return readStrings(ctx, run.database.Pool, `
				select 'document_blocks ' || row_to_json(b)::text from document_blocks b
				where b.artifact_id = $2::uuid and b.node_address = $1
				union all
				select 'graph_nodes ' || row_to_json(n)::text from graph_nodes n where n.kind = 'block' and n.id = $1
			`, blockAddress, run.specID)
		},
	}}
}

func mustUUID(t *testing.T, run *projectionRun) string {
	t.Helper()
	var id string
	if err := run.database.Pool.QueryRow(context.Background(), `select gen_random_uuid()::text`).Scan(&id); err != nil {
		t.Fatalf("draw an id for the watched comment: %v", err)
	}
	return id
}

func requireOneTransactionPerWrite(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, writer := range projectionWriters(t, run) {
		watched := run.runWatched(t, ctx, writer, -1, false)
		leftover, err := writer.left(ctx)
		if err != nil {
			t.Fatalf("read what %s left behind: %v", writer.name, err)
		}
		if len(leftover) != 0 {
			t.Errorf("%s left these rows committed after its transaction rolled back:\n  %s\nand ran these statements outside that transaction:\n  %s",
				writer.name, strings.Join(leftover, "\n  "), strings.Join(watched.elsewhere(), "\n  "))
		}
		if off := watched.elsewhere(); len(off) != 0 {
			t.Errorf("%s ran statements outside its transaction:\n  %s", writer.name, strings.Join(off, "\n  "))
		}
		traced := watched.traced.all()
		tracedNode := watched.traced.index("insert into graph_nodes")
		if tracedNode < 0 {
			t.Fatalf("%s issued no node write on the run's pool; it ran %v", writer.name, traced)
		}
		nodeBackend := traced[tracedNode].pid
		if nodeBackend != watched.backend {
			t.Errorf("%s wrote its node on backend %d, and the transaction it was handed holds backend %d",
				writer.name, nodeBackend, watched.backend)
		}
		if len(watched.statements) < 2 {
			t.Fatalf("%s issued %d statement through its transaction", writer.name, len(watched.statements))
		}
		nodeWrite := watched.index("insert into graph_nodes")
		if nodeWrite < 0 {
			t.Fatalf("%s issued no node write", writer.name)
		}
		projection := watched.index("into " + writer.table)
		if projection < 0 {
			t.Fatalf("%s wrote no row of %s", writer.name, writer.table)
		}
		if projection < nodeWrite {
			t.Errorf("%s writes the %s row at statement %d before its node at %d", writer.name, writer.table, projection, nodeWrite)
		}
		wanted := watched.statements[nodeWrite]
		for position, statement := range watched.statements {
			if statement.pid != wanted.pid || statement.txid != wanted.txid {
				t.Errorf("%s ran statement %d on backend %d in transaction %d, want backend %d transaction %d: %s",
					writer.name, position, statement.pid, statement.txid, wanted.pid, wanted.txid, statement.sql)
			}
		}
	}
}

func (r *projectionRun) runWatched(t *testing.T, ctx context.Context, writer projectionWriter, failBefore int, abort bool) *watchedTx {
	t.Helper()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", writer.name, err)
	}
	watched := &watchedTx{Tx: tx, failBefore: failBefore, abort: abort,
		traced: &watchedWrite{}, backend: tx.Conn().PgConn().PID()}
	ctx = context.WithValue(ctx, watchedWriteKey{}, watched.traced)
	writeErr := writer.write(ctx, watched)
	if writeErr == nil {
		writeErr = watched.after(ctx)
	}
	if failBefore < 0 && writeErr != nil {
		t.Fatalf("%s failed with nothing injected: %v", writer.name, writeErr)
	}
	if failBefore >= 0 && writeErr == nil {
		t.Errorf("%s ran to the end with a failure injected before statement %d", writer.name, failBefore)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll %s back: %v", writer.name, err)
	}
	return watched
}

func requireNeitherSideSurvivesAFailure(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, writer := range projectionWriters(t, run) {
		whole := run.runWatched(t, ctx, writer, -1, false)
		projection := whole.index("into " + writer.table)
		if projection < 0 {
			t.Fatalf("%s wrote no row of %s", writer.name, writer.table)
		}
		for _, injection := range []struct {
			what  string
			point int
		}{
			{"before the projection write", projection},
			{"after the projection write", len(whole.statements)},
		} {
			for _, abort := range []bool{false, true} {
				how := "the writer is handed a failure"
				if abort {
					how = "a statement of the write errors"
				}
				failed := run.runWatched(t, ctx, writer, injection.point, abort)
				leftover, err := writer.left(ctx)
				if err != nil {
					t.Fatalf("read what %s left: %v", writer.name, err)
				}
				if len(leftover) != 0 {
					t.Errorf("%s, failed %s while %s, left these rows committed:\n  %s\nand ran these statements outside its transaction:\n  %s\nthe two commit together or not at all",
						writer.name, injection.what, how, strings.Join(leftover, "\n  "), strings.Join(failed.elsewhere(), "\n  "))
				}
			}
		}
		t.Logf("%s: neither side survives a failure before or after the projection write, injected either way", writer.name)
	}
}

func requireEveryRowHasItsNodeAndTuples(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, table := range projectedTables {
		orphans, err := readStrings(ctx, run.database.Pool, `
			select coalesce(row.node_kind, '(none)') || ' ' || coalesce(row.node_address, '(none)')
				|| ': the row at xmin ' || row.xmin::text
				|| ', its node at xmin ' || coalesce(node.xmin::text, '(no node)')
				|| ', its tuples at xmin ' || coalesce(facts.xmins, '(no tuple)')
			from `+table+` row
			left join graph_nodes node on node.kind = row.node_kind and node.id = row.node_address
			left join lateral (
				select string_agg(distinct fact.xmin::text, ', ') as xmins,
					bool_or(fact.xmin::text = row.xmin::text) as same
				from graph_tuples fact
				where fact.from_kind = row.node_kind and fact.from_id = row.node_address
			) facts on true
			where node.kind is null
			   or node.xmin::text <> row.xmin::text
			   or facts.same is not true
			order by 1
		`)
		if err != nil {
			t.Fatalf("read the rows of %s against the store: %v", table, err)
		}
		if len(orphans) != 0 {
			t.Errorf("%s holds %d row(s) whose node and tuples were not written by the row's own transaction:\n  %s",
				table, len(orphans), strings.Join(orphans, "\n  "))
		}
		var written int
		if err := run.database.Pool.QueryRow(ctx, `select count(*) from `+table).Scan(&written); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		if written == 0 {
			t.Errorf("the run wrote no row of %s, so nothing of it was read", table)
		}
		t.Logf("%s: %d rows, each with its node and the facts its own transaction stated", table, written)
	}
	for _, comment := range run.comments {
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, run.database.Pool, graphstore.KindComment, comment)
		if err != nil || !found {
			t.Fatalf("read the node of comment %s: found %v, %v", comment, found, err)
		}
		if node.Supertag != graphstore.KindComment || node.State != graphstore.StateLive || node.SourceEvent == graphstore.NoEvent {
			t.Errorf("the node of comment %s is %+v, want the comment supertag, live, and caused by the event that stored it", comment, node)
		}
		for attribute, want := range map[string]string{
			graphstore.AttributeVisibility: graphstore.VisibilityProject,
			graphstore.AttributeState:      graphstore.StateLive,
		} {
			value, held, err := graphstore.CurrentValue(ctx, run.database.Pool, graphstore.KindComment, comment, attribute)
			if err != nil {
				t.Fatalf("read the %s of comment %s: %v", attribute, comment, err)
			}
			if !held || value != want {
				t.Errorf("comment %s states %s = %q (held %v), want %q", comment, attribute, value, held, want)
			}
		}
	}
	anchored := run.relations(t, ctx, graphstore.TupleAnchoredTo)
	if len(anchored) != 1 || anchored[0] != run.specRef {
		t.Errorf("the run's anchored_to tuples point at %v, want the spec alone", anchored)
	}
	owned := run.relations(t, ctx, graphstore.TupleOwnedBy)
	if len(owned) != 1 || !strings.HasPrefix(owned[0], run.project+"/") {
		t.Errorf("the run's owned_by tuples point at %v, want the project document alone", owned)
	}
}

func (r *projectionRun) relations(t *testing.T, ctx context.Context, kind string) []string {
	t.Helper()
	ends, err := readStrings(ctx, r.database.Pool, `
		select to_id from graph_tuples
		where from_kind = $1 and kind = $2 and to_kind = 'artifact' and asserted
		order by to_id
	`, graphstore.KindComment, kind)
	if err != nil {
		t.Fatalf("read the %s tuples of the run's comments: %v", kind, err)
	}
	return ends
}

const (
	moverLine     = "A line that moves."
	moverMarkdown = "# Moves\n\n> A quoted line.\n>\n> " + moverLine + "\n"
)

type moverBlock struct {
	id, blockType, excerpt, parent, address, xmin string
	changedVersion                                int
}

func (r *projectionRun) moverBlocks(t *testing.T, ctx context.Context) []moverBlock {
	t.Helper()
	rows, err := r.database.Pool.Query(ctx, `
		select block_id, type, coalesce(excerpt, ''), coalesce(parent_block_id, ''), coalesce(node_address, ''),
		       xmin::text, changed_version
		from document_blocks where artifact_id = $1::uuid
		order by block_id
	`, r.moverID)
	if err != nil {
		t.Fatalf("read the mover document's blocks: %v", err)
	}
	defer rows.Close()
	var blocks []moverBlock
	for rows.Next() {
		var block moverBlock
		if err := rows.Scan(&block.id, &block.blockType, &block.excerpt, &block.parent, &block.address,
			&block.xmin, &block.changedVersion); err != nil {
			t.Fatalf("scan a block of the mover document: %v", err)
		}
		blocks = append(blocks, block)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the mover document's blocks: %v", err)
	}
	return blocks
}

func requireAReparentCarriesItsTuplesTransaction(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	before := run.moverBlocks(t, ctx)
	var moving, quote moverBlock
	for _, block := range before {
		switch {
		case block.blockType == "blockquote":
			quote = block
		case block.blockType == "paragraph" && block.excerpt == moverLine:
			moving = block
		}
	}
	if quote.id == "" || moving.id == "" || moving.parent != quote.id {
		t.Fatalf("the mover document holds %+v, want the paragraph %q inside a quote", before, moverLine)
	}
	moved := dispatchRequest(t, run.handler, http.MethodPost, "/api/v1/artifacts/"+run.moverID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "move", "block": moving.id, "after": "block:" + quote.id}},
	}, "alice")
	if moved.Code != http.StatusOK || !strings.Contains(moved.Body.String(), `"changed":true`) {
		t.Fatalf("move the paragraph out of the quote: status=%d body=%s", moved.Code, moved.Body.String())
	}
	asserted := awaitSettledOn(t, "the store to hold a part_of tuple from "+moving.address+" to its document (the tuples' transactions read last)", func() ([]string, bool) {
		tuples, err := readStrings(ctx, run.database.Pool, `
			select xmin::text from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = 'artifact' and asserted
			order by seq
		`, refs.BlockNodeKind, moving.address, graphstore.TuplePartOf)
		if err != nil {
			t.Fatalf("read the moved block's part_of tuple to its document: %v", err)
		}
		return tuples, len(tuples) != 0
	}, run.documentClock)
	if len(asserted) != 1 {
		t.Fatalf("the store holds %d part_of tuples from %s to its document, want the one its reparent appended", len(asserted), moving.address)
	}
	var after moverBlock
	for _, block := range run.moverBlocks(t, ctx) {
		if block.id == moving.id {
			after = block
		}
	}
	if after.parent != "" {
		t.Fatalf("after the move the moved block's row names the parent %q, and its part_of tuple names its document", after.parent)
	}
	if after.changedVersion != moving.changedVersion {
		t.Fatalf("the move took the moved block's changed_version from %d to %d, so its row was rewritten for its text and not for its parent alone",
			moving.changedVersion, after.changedVersion)
	}
	retracted, err := readStrings(ctx, run.database.Pool, `
		select xmin::text from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $1 and to_id = $4 and not asserted
		order by seq
	`, refs.BlockNodeKind, moving.address, graphstore.TuplePartOf, quote.address)
	if err != nil {
		t.Fatalf("read the retraction of the moved block's part_of the quote: %v", err)
	}
	var node string
	if err := run.database.Pool.QueryRow(ctx, `select xmin::text from graph_nodes where kind = $1 and id = $2`,
		refs.BlockNodeKind, moving.address).Scan(&node); err != nil {
		t.Fatalf("read the moved block's node: %v", err)
	}
	t.Logf("the moved block %s: its row at xmin %s (inserted at %s), the part_of tuple its reparent appended at xmin %s, the retraction of its part_of the quote at xmin %v, its node at xmin %s",
		moving.address, after.xmin, moving.xmin, asserted[0], retracted, node)
	if after.xmin != asserted[0] {
		t.Errorf("the reparented block %s's row carries xmin %s and the part_of tuple its reparent appended carries xmin %s: the update of the column and the fact it projects are not one transaction's",
			moving.address, after.xmin, asserted[0])
	}
}

func requireTwoWritersOverOneNodeCommitInTurn(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	before, err := projectionCensus(ctx, run.database)
	if err != nil {
		t.Fatalf("read the census before the two writes: %v", err)
	}
	if before != 0 {
		t.Fatalf("the census reads %d difference before the two writes, and the run's own paths wrote every row", before)
	}
	held := run.comments[0]
	node := func(state string) []graphstore.Node {
		return []graphstore.Node{{
			Kind: graphstore.KindComment, ID: held, Supertag: graphstore.KindComment,
			Visibility: graphstore.VisibilityProject, State: state,
			MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
		}}
	}
	first, err := run.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first write: %v", err)
	}
	defer first.Rollback(ctx)
	if err := graphstore.Write(ctx, first, node(graphstore.StateLive), nil); err != nil {
		t.Fatalf("the first write: %v", err)
	}
	// The second write's transaction is begun here, so the run knows its backend; from the moment
	// the goroutine starts, the goroutine alone uses it.
	second, err := run.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the second write: %v", err)
	}
	secondBackend := second.Conn().PgConn().PID()
	written := make(chan error, 1)
	go func() {
		if err := graphstore.Write(ctx, second, node(graphstore.StateLive), nil); err != nil {
			_ = second.Rollback(ctx)
			written <- err
			return
		}
		written <- second.Commit(ctx)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, first, secondBackend, written); early {
		t.Fatalf("the second write over the node finished while the first held it, without queueing behind it: %v", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first write: %v", err)
	}
	if err := testwait.Receive(t, "the second write over the node to commit once the first committed", written); err != nil {
		t.Fatalf("the second write: %v", err)
	}
	after, err := projectionCensus(ctx, run.database)
	if err != nil {
		t.Fatalf("read the census after the two writes: %v", err)
	}
	if after != 0 {
		t.Errorf("the census reads %d difference after the two writes, want none", after)
	}
}

func projectionCensus(ctx context.Context, database *store.Store) (int, error) {
	total := 0
	for _, table := range projectedTables {
		var missing int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from `+table+` where node_kind is null or node_address is null
		`).Scan(&missing); err != nil {
			return 0, fmt.Errorf("count the rows of %s naming no node: %w", table, err)
		}
		total += missing
	}
	var unprojected int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_nodes node
		where node.kind = $1 and not exists (
			select 1 from comments row where row.node_kind = node.kind and row.node_address = node.id)
	`, graphstore.KindComment).Scan(&unprojected); err != nil {
		return 0, fmt.Errorf("count the comment nodes no row projects: %w", err)
	}
	return total + unprojected, nil
}

func readStrings(ctx context.Context, q store.Queryer, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var answers []string
	for rows.Next() {
		var answer string
		if err := rows.Scan(&answer); err != nil {
			return nil, err
		}
		answers = append(answers, answer)
	}
	return answers, rows.Err()
}
