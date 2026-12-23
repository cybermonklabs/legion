package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/lint/projectionwrites"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/testcheckout"
)

var projectedTables = slices.Sorted(maps.Keys(censustest.ProjectedColumns))

// TestNoProjectionRowIsWrittenWithoutTheStore holds every writer of a projected table to the
// one rule the projections rest on: a row of one of them is written only by a transaction that
// writes the row's node in the store first, and the two commit together or not at all.
//
// The source half is the code-rule analyzer projectionwrites (internal/lint/projectionwrites): it
// names every statement of the module's Go code that writes a projected table, so a new writer
// cannot arrive unnoticed, and holds each one that makes or unmakes a row or sets a column the
// store states to the store writer's call path. This test holds the migrations to the same rule,
// read as the analyzer reads a string (projectionwrites.Clauses): no migration makes or unmakes a
// row of a projected table or sets a column the store states (censustest.ProjectedColumns, which
// holds every column of a projected table the census compares, as graphcensus's
// TestEveryColumnTheCensusComparesIsOneTheProjectionScanHolds requires).
// TestAProjectionRowCommitsOnlyWithItsNode holds the Postgres halves, which are the proof.
func TestNoProjectionRowIsWrittenWithoutTheStore(t *testing.T) {
	t.Parallel()
	t.Run("no migration writes a projected table", func(t *testing.T) {
		requireNoMigrationWritesAProjection(t)
	})
}

// TestAProjectionRowCommitsOnlyWithItsNode is the Postgres half of the rule
// TestNoProjectionRowIsWrittenWithoutTheStore holds every writer to: a failure injected between
// the two writes leaves neither side, a row whose node was never written is refused inside the
// statement that writes it, the real write paths leave every row they insert with its node and
// its tuples from the transaction that inserted the row, and an update of a column a tuple
// projects carries the transaction of the tuple it appended.
func TestAProjectionRowCommitsOnlyWithItsNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newProjectionRun(t)
	t.Run("no stored function or trigger writes a projected table", func(t *testing.T) {
		requireNoStoredFunctionWritesAProjection(t, ctx, run)
	})
	t.Run("no projected table carries a deferred check", func(t *testing.T) {
		requireNoDeferredCheckOnAProjection(t, ctx, run)
	})
	t.Run("a row naming a node the store does not hold is refused inside the statement", func(t *testing.T) {
		requireTheForeignKeyRefusesInsideTheStatement(t, ctx, run)
	})
	t.Run("every statement of a write runs in the node write's own transaction", func(t *testing.T) {
		requireOneTransactionPerWrite(t, ctx, run)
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
}

func requireNoMigrationWritesAProjection(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	read := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join("../store/migrations", entry.Name()))
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		if pgmigrate.IsBaselineText(string(body)) {
			continue
		}
		read++
		for _, clause := range projectionwrites.Clauses(pgmigrate.WithoutComments(string(body))) {
			if !clause.Held {
				t.Logf("migration %s: %s: no column it sets is one a tuple projects", entry.Name(), clause.Text)
				continue
			}
			t.Errorf("migration %s writes %s: %s", entry.Name(), clause.Table, clause.Text)
		}
	}
	if read == 0 {
		t.Fatal("no migration was read, so nothing was checked")
	}
	t.Logf("%d migrations read, none making or unmaking a row of a projected table or setting a column a tuple projects", read)
}

type projectionRun struct {
	handler   http.Handler
	database  *store.Store
	issue     string
	specID    string
	specRef   string
	project   string
	comments  []string
	projectID string
	moverID   string
}

func newProjectionRun(t *testing.T) *projectionRun {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(), store: storetest.TracedStore(t, storetest.Open(t), connectionWatch{}),
	})
	issue := createInteractionIssue(t, handler, "PROJ", "A projection of its node",
		"# Spec\n\nA passage the anchor names.\n")
	run := &projectionRun{handler: handler, database: database, issue: issue.Key, specID: issue.PrimaryArtifactID, project: "PROJ"}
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
	return run
}

func requireNoStoredFunctionWritesAProjection(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	functions, read := catalogueProjectionWrites(t, ctx, run, `
		select p.proname, p.prosrc || coalesce(E'\n' || pg_get_function_sqlbody(p.oid), '')
		from pg_proc p
		join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = current_schema()
			and p.prolang <> (select l.oid from pg_language l where l.lanname = 'internal')
	`)
	if read == 0 {
		t.Fatal("no stored function was read, so nothing was checked")
	}
	if len(functions) != 0 {
		t.Errorf("stored functions write a projected table:\n  %s", strings.Join(functions, "\n  "))
	}
	triggers, fired := catalogueProjectionWrites(t, ctx, run, `
		select c.relname || '.' || t.tgname
				|| case when t.tgdeferrable then ' (deferrable constraint trigger)' else '' end
				|| ' -> ' || p.proname,
			p.prosrc || coalesce(E'\n' || pg_get_function_sqlbody(p.oid), '')
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_namespace n on n.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and n.nspname = current_schema()
	`)
	if fired == 0 {
		t.Fatal("no trigger was read, so nothing was checked")
	}
	if len(triggers) != 0 {
		t.Errorf("triggers write a projected table:\n  %s", strings.Join(triggers, "\n  "))
	}
	t.Logf("%d stored functions and %d triggers of the schema read", read, fired)
}

func catalogueProjectionWrites(t *testing.T, ctx context.Context, run *projectionRun, query string) ([]string, int) {
	t.Helper()
	rows, err := run.database.Pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("read the catalogue: %v", err)
	}
	defer rows.Close()
	var writes []string
	read := 0
	for rows.Next() {
		var name, body string
		if err := rows.Scan(&name, &body); err != nil {
			t.Fatalf("read a row of the catalogue: %v", err)
		}
		read++
		for _, clause := range projectionwrites.Clauses(pgmigrate.WithoutComments(body)) {
			if !clause.Held {
				t.Logf("%s: %s: no column it sets is one a tuple projects", name, clause.Text)
				continue
			}
			writes = append(writes, fmt.Sprintf("%s writes %s: %s", name, clause.Table, clause.Text))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the catalogue: %v", err)
	}
	return writes, read
}

var deferredCountersOfAProjection = []string{
	"comments constraint comments_watermark",
	"comments trigger comments_watermark",
}

func requireNoDeferredCheckOnAProjection(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	deferred, err := readStrings(ctx, run.database.Pool, `
		select c.relname || ' constraint ' || n.conname
		from pg_constraint n join pg_class c on c.oid = n.conrelid
		where c.relname = any($1) and n.condeferrable
		union all
		select c.relname || ' trigger ' || t.tgname
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relname = any($1) and t.tgdeferrable
		order by 1
	`, projectedTables)
	if err != nil {
		t.Fatalf("read the deferred checks of the projected tables: %v", err)
	}
	deferred = slices.DeleteFunc(deferred, func(found string) bool {
		return slices.Contains(deferredCountersOfAProjection, found)
	})
	if len(deferred) != 0 {
		t.Errorf("the projected tables carry deferred checks %v, and a deferred check runs at COMMIT, away from the writer", deferred)
	}
	keys, err := readStrings(ctx, run.database.Pool, `
		select c.relname || ' ' || n.conname from pg_constraint n join pg_class c on c.oid = n.conrelid
		where c.relname = any($1) and n.contype = 'f' and n.confrelid = 'graph_nodes'::regclass
		order by 1
	`, projectedTables)
	if err != nil {
		t.Fatalf("read the node foreign keys: %v", err)
	}
	if len(keys) != len(projectedTables) {
		t.Errorf("the tables carry %v, want one foreign key to graph_nodes on each of %v", keys, projectedTables)
	}
}

func requireTheForeignKeyRefusesInsideTheStatement(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	tx, err := run.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write with no node: %v", err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		insert into comments (issue_key, author, body, node_kind, node_address)
		values ($1, '{"kind":"user","id":"alice"}', 'A row whose node was never written.', $2, gen_random_uuid()::text)
	`, run.issue, graphstore.KindComment)
	if !store.ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Fatalf("the insert of a row naming no node answered %v, want the foreign key's %s", err, pgerrcode.ForeignKeyViolation)
	}
	if _, err := tx.Exec(ctx, `select 1`); err == nil {
		t.Error("the transaction read on after the refusal, so the check did not run inside the statement")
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
		for position, statement := range traced {
			if statement.pid != nodeBackend {
				t.Errorf("%s ran statement %d on backend %d, and its node write on backend %d: %s",
					writer.name, position, statement.pid, nodeBackend, statement.sql)
			}
		}

		if len(watched.statements) < 2 {
			t.Fatalf("%s issued %d statement through its transaction, which is no write", writer.name, len(watched.statements))
		}
		nodeWrite := watched.index("insert into graph_nodes")
		if nodeWrite < 0 {
			t.Fatalf("%s issued no node write; it ran %v", writer.name, statementTexts(watched.statements))
		}
		projection := watched.index("into " + writer.table)
		if projection < 0 {
			t.Fatalf("%s wrote no row of %s; it ran %v", writer.name, writer.table, statementTexts(watched.statements))
		}
		if projection < nodeWrite {
			t.Errorf("%s writes the %s row at statement %d and its node at %d: the node comes first, because the foreign key is checked inside the row's own statement",
				writer.name, writer.table, projection, nodeWrite)
		}
		wanted := watched.statements[nodeWrite]
		for position, statement := range watched.statements {
			if statement.pid != wanted.pid || statement.txid != wanted.txid {
				t.Errorf("%s ran statement %d on backend %d in transaction %d, and its node write on backend %d in transaction %d: %s",
					writer.name, position, statement.pid, statement.txid, wanted.pid, wanted.txid, statement.sql)
			}
		}
		if off := watched.elsewhere(); len(off) == 0 {
			t.Logf("%s ran %d statements on the run's pool, all on backend %d, and its transaction %d", writer.name, len(traced), nodeBackend, wanted.txid)
		}
	}
}

func statementTexts(statements []issuedStatement) []string {
	texts := make([]string, len(statements))
	for index, statement := range statements {
		texts[index] = statement.sql
	}
	return texts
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
	var asserted []string
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var err error
		asserted, err = readStrings(ctx, run.database.Pool, `
			select xmin::text from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = 'artifact' and asserted
			order by seq
		`, refs.BlockNodeKind, moving.address, graphstore.TuplePartOf)
		if err != nil {
			t.Fatalf("read the moved block's part_of tuple to its document: %v", err)
		}
		if len(asserted) != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("15s after the move the store holds no part_of tuple from %s to its document", moving.address)
		}
	}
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
	second := make(chan error, 1)
	go func() {
		tx, err := run.database.Pool.Begin(ctx)
		if err != nil {
			second <- err
			return
		}
		if err := graphstore.Write(ctx, tx, node(graphstore.StateLive), nil); err != nil {
			_ = tx.Rollback(ctx)
			second <- err
			return
		}
		second <- tx.Commit(ctx)
	}()
	select {
	case err := <-second:
		t.Fatalf("the second write over the node finished while the first held it: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first write: %v", err)
	}
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("the second write: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the second write never finished after the first committed")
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

func repositoryRoot(t *testing.T) string {
	t.Helper()
	if runfiles := testcheckout.Runfile(""); runfiles != "" {
		return runfiles
	}
	here := testcheckout.Dir(t)
	for directory := here; ; {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(directory, marker)); err == nil {
				return directory
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no repository root above %s", here)
		}
		directory = parent
	}
}
