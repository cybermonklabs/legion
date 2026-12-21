package auditexport_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// exportDB is a migrated database of the test's own on BROKER_TEST_DATABASE_URL and the work pool
// the exporter runs on.
func exportDB(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	st := storetest.Open(t)
	pool, err := st.WorkPool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st, pool
}

// activeGeneration is the generation the registry names active, read as the fixture's
// administrator (storetest.AdminPool): the registry is the migration role's alone, and st's
// serving login reads no row of it.
func activeGeneration(t *testing.T, st *store.Store) audit.SourceGeneration {
	t.Helper()
	var active uuid.UUID
	if err := storetest.AdminPool(t, st.Pool).QueryRow(context.Background(), `select active from audit_generation_registry`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	return audit.SourceGeneration(active)
}

// rotate makes a fresh generation active and answers it, as `envoy-broker audit-generation rotate`
// does: as the migration role, on the fixture's migration login (storetest.MigrationURL,
// store.OpenPreparedMigrations), never on st's serving one.
func rotate(t *testing.T, st *store.Store) audit.SourceGeneration {
	t.Helper()
	migration, err := store.OpenPreparedMigrations(context.Background(), storetest.MigrationURL(t, st.Pool.Config().ConnString()))
	if err != nil {
		t.Fatalf("open the fixture's migration login: %v", err)
	}
	defer migration.Close()
	fresh := uuid.New()
	if rotation, err := migration.RotateAuditGeneration(context.Background(), fresh); err != nil || rotation.Result != store.Rotated {
		t.Fatalf("rotate: %+v, %v", rotation, err)
	}
	return audit.SourceGeneration(fresh)
}

// login is an audit event that names no enrollment and no request, tagged name by its credential
// id, so AppendAudit, the broker's one writer, reads no other table for its facts.
func login(name string) audit.TokenLogin {
	return audit.TokenLogin{Actor: "launcher:" + name, CredentialID: name, Service: "s", Subject: "sub", KeyThumbprint: "tp",
		Expires: time.Now().Add(time.Hour), TokenExpires: time.Now().Add(time.Hour)}
}

// begin opens a READ COMMITTED transaction of st's request pool, rolled back when t ends unless
// it committed.
func begin(t *testing.T, st *store.Store) pgx.Tx {
	t.Helper()
	tx, err := st.Pool.BeginTx(context.Background(), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	return tx
}

// appendIn appends name's row in tx, as a release appends its rows in its own transaction.
func appendIn(t *testing.T, tx pgx.Tx, name string) {
	t.Helper()
	if err := store.AppendAudit(context.Background(), tx, login(name)); err != nil {
		t.Fatalf("append %s: %v", name, err)
	}
}

// release appends name's row in a transaction of its own and commits it, as a secret's release
// does: it must succeed whatever the exporter's bucket answers.
func release(t *testing.T, st *store.Store, name string) {
	t.Helper()
	tx := begin(t, st)
	appendIn(t, tx, name)
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s: %v", name, err)
	}
}

// localRow is the committed row name tagged: its full export position and its at, read with the
// schema's own columns rather than through the code under test.
func localRow(t *testing.T, st *store.Store, name string) store.AuditExportCandidate {
	t.Helper()
	var generation uuid.UUID
	var xact *string
	var row store.AuditExportCandidate
	if err := st.Pool.QueryRow(context.Background(), `select source_generation, xact_id::text, id, at from audit where detail->>'credential_id' = $1`, name).
		Scan(&generation, &xact, &row.Cursor.AuditID, &row.At); err != nil {
		t.Fatalf("read %s's row: %v", name, err)
	}
	row.Cursor.Generation, row.Cursor.Phase, row.At = audit.SourceGeneration(generation), audit.CursorLegacy, row.At.UTC()
	if xact != nil {
		id, err := strconv.ParseUint(*xact, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		row.Cursor.Phase, row.Cursor.XactID = audit.CursorXact, id
	}
	return row
}

// rowDetail is the detail the tests' row source serves for audit id.
func rowDetail(id int64) any { return object{{"row", strconv.FormatInt(id, 10)}} }

// rowFixture is the row the tests' row source serves for one selected identity, at c.
func rowFixture(c audit.Cursor, at time.Time) fixture {
	return fixture{cursor: c, at: at, kind: "grant.used", detail: rowDetail(c.AuditID), facts: absent{}}
}

// testRows is the tests' row source in place of the store's per-row source. Each Window call is
// one source operation, as the store's is: on its first, it reads the selected row's own
// transaction id from the database, by the identity discovery selected, in one short query that
// ends before it goes on, and each call fills the caller's buffer from the row's projection, its
// columns served from the bounded fixture source (archive_source_test.go) as structural spans,
// until the buffer is full or the row ends.
func testRows(pool *pgxpool.Pool) auditexport.RowSource {
	return func(identity audit.ProjectionIdentity, version uint32) (auditexport.Window, error) {
		if version != audit.ProjectionVersion1 {
			return nil, fmt.Errorf("test row source: projection version %d", version)
		}
		return &testRow{pool: pool, identity: identity, version: version}, nil
	}
}

type testRow struct {
	pool       *pgxpool.Pool
	identity   audit.ProjectionIdentity
	version    uint32
	projection *audit.Projection
}

func (r *testRow) Window(ctx context.Context, dst []byte) (int, bool, error) {
	if r.projection == nil {
		var xact *string
		if err := r.pool.QueryRow(ctx, `select xact_id::text from audit where source_generation = $1 and id = $2 and at = $3`,
			uuid.UUID(r.identity.SourceGeneration), r.identity.AuditID, r.identity.At).Scan(&xact); err != nil {
			return 0, false, err
		}
		c := audit.Cursor{Generation: r.identity.SourceGeneration, Phase: audit.CursorLegacy, AuditID: r.identity.AuditID}
		if xact != nil {
			id, err := strconv.ParseUint(*xact, 10, 64)
			if err != nil {
				return 0, false, err
			}
			c.Phase, c.XactID = audit.CursorXact, id
		}
		projection, err := audit.NewProjection(r.version, r.identity, rowFixture(c, r.identity.At).source(), audit.Redactor{})
		if err != nil {
			return 0, false, err
		}
		r.projection = projection
	}
	return fillFrom(ctx, r.projection, dst)
}

func newExporter(t *testing.T, pool *pgxpool.Pool, archive *auditexport.Archive) *auditexport.Exporter {
	t.Helper()
	exporter, err := auditexport.NewExporter(auditexport.ExporterConfig{Pool: pool, Archive: archive, Rows: testRows(pool)})
	if err != nil {
		t.Fatal(err)
	}
	return exporter
}

// committed is generation's progress row: its cursor and the object it names.
func committed(t *testing.T, st *store.Store, generation audit.SourceGeneration) (audit.Cursor, string) {
	t.Helper()
	var phase string
	var xact *string
	var lastID int64
	var object *string
	if err := st.Pool.QueryRow(context.Background(), `select phase, xact_id::text, last_id, confirmed_object from audit_export_cursor where source_generation = $1`,
		uuid.UUID(generation)).Scan(&phase, &xact, &lastID, &object); err != nil {
		t.Fatal(err)
	}
	c := audit.Cursor{Generation: generation, Phase: audit.CursorLegacy, AuditID: lastID}
	if phase == "xid" {
		id, err := strconv.ParseUint(*xact, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		c.Phase, c.XactID = audit.CursorXact, id
	}
	if object == nil {
		return c, ""
	}
	return c, *object
}

// keyOf is the batch index key that starts after start, written out from the schema.
func keyOf(start audit.Cursor) string {
	return "audit/v1/" + start.Generation.String() + "/" + position(start) + ".ndjson"
}

// archived walks generation's batch indexes from the generation's start along each one's end,
// verifying each completely, and answers every row they hold, in order, and the keys walked.
func archived(t *testing.T, archive *auditexport.Archive, bucket *gcstest.GCS, generation audit.SourceGeneration) ([]auditexport.Witness, []string) {
	t.Helper()
	var rows []auditexport.Witness
	var keys []string
	for start := audit.GenerationStart(generation); ; {
		key := keyOf(start)
		if _, held := bucket.Inspect(key); !held {
			return rows, keys
		}
		summary, err := archive.VerifyIndex(t.Context(), key, auditexport.AllRows(), func(w auditexport.Witness) error {
			rows = append(rows, w)
			return nil
		})
		if err != nil {
			t.Fatalf("verify %s: %v", key, err)
		}
		keys = append(keys, key)
		start = summary.End
	}
}

// requireArchivedOnce fails t unless generation's archive chain holds exactly want, each once, in
// that order, at its own at, and the committed cursor stands at the last of them.
func requireArchivedOnce(t *testing.T, st *store.Store, archive *auditexport.Archive, bucket *gcstest.GCS, generation audit.SourceGeneration, want ...store.AuditExportCandidate) []string {
	t.Helper()
	rows, keys := archived(t, archive, bucket, generation)
	got := make([]string, len(rows))
	for i, w := range rows {
		got[i] = position(w.Cursor()) + "@" + w.At.Format(time.RFC3339Nano)
	}
	wanted := make([]string, len(want))
	for i, row := range want {
		wanted[i] = position(row.Cursor) + "@" + row.At.Format(time.RFC3339Nano)
	}
	if strings.Join(got, " ") != strings.Join(wanted, " ") {
		t.Fatalf("generation %s's archive holds\n  %q\nwant each row once, in export order:\n  %q", generation, got, wanted)
	}
	if len(want) > 0 {
		if c, object := committed(t, st, generation); c != want[len(want)-1].Cursor || object != keys[len(keys)-1] {
			t.Fatalf("generation %s's cursor stands at %s naming %q; want %s naming %q", generation, position(c), object, position(want[len(want)-1].Cursor), keys[len(keys)-1])
		}
	}
	return keys
}

// drainUntil runs the exporter's rounds until holds: a round exports only rows below the
// snapshot's xmin, which another transaction on the shared server can hold back for a moment.
func drainUntil(t *testing.T, exporter *auditexport.Exporter, what string, holds func() bool) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		if err := exporter.Drain(t.Context()); err != nil {
			t.Logf("a round answered %v", err)
		}
		return holds()
	})
}

// cursorAt reports whether generation's committed cursor stands at c.
func cursorAt(t *testing.T, st *store.Store, c audit.Cursor) func() bool {
	return func() bool {
		got, _ := committed(t, st, c.Generation)
		return got == c
	}
}

// TestRowsCommittedOutOfIdOrderAreExportedOnce: rows whose transactions commit out of id order,
// and out of transaction-id order, each reach the archive once, in (xact_id, id) order. A
// transaction holding the lowest transaction id keeps every later one's committed row from
// export, since that transaction may yet commit a row that sorts before them: a horizon of the
// highest committed id would export row c and never row a, and an id-ordered export would put a
// after b and c. An aborted transaction's row never appears, and every round after the last adds
// nothing.
func TestRowsCommittedOutOfIdOrderAreExportedOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	archive, bucket := newArchive(t)
	exporter := newExporter(t, pool, archive)
	generation := activeGeneration(t, st)

	a := begin(t, st)
	if _, err := a.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	b := begin(t, st)
	appendIn(t, b, "b")
	release(t, st, "c")
	if err := exporter.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := committed(t, st, generation); c != audit.GenerationStart(generation) {
		t.Fatalf("with a lower transaction still open the cursor moved to %s", position(c))
	}
	if rows, _ := archived(t, archive, bucket, generation); len(rows) != 0 {
		t.Fatalf("with a lower transaction still open the archive holds %d rows", len(rows))
	}

	appendIn(t, a, "a")
	if err := a.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rowA, rowC := localRow(t, st, "a"), localRow(t, st, "c")
	if !(rowA.Cursor.AuditID > rowC.Cursor.AuditID && rowA.Cursor.XactID < rowC.Cursor.XactID) {
		t.Fatalf("fixture: row a %s must hold the higher id and the lower transaction than row c %s", position(rowA.Cursor), position(rowC.Cursor))
	}
	drainUntil(t, exporter, "row a exported", cursorAt(t, st, rowA.Cursor))
	if c, _ := committed(t, st, generation); c != rowA.Cursor {
		t.Fatalf("with b still open the cursor stands at %s; want a's %s alone", position(c), position(rowA.Cursor))
	}

	if err := b.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	aborted := begin(t, st)
	appendIn(t, aborted, "aborted")
	if err := aborted.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rowB := localRow(t, st, "b")
	drainUntil(t, exporter, "rows b and c exported", cursorAt(t, st, rowC.Cursor))
	for range 2 {
		if err := exporter.Drain(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requireArchivedOnce(t, st, archive, bucket, generation, rowA, rowB, rowC)
}

// stopAfterUpload ends its exporter's context as soon as its first upload request returns: an
// exporter that stops after its index write and before its compare-and-set.
type stopAfterUpload struct {
	base http.RoundTripper
	stop context.CancelFunc
	once sync.Once
}

func (s *stopAfterUpload) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := s.base.RoundTrip(request)
	if request.Method == http.MethodPost && strings.HasPrefix(request.URL.Path, "/upload/") {
		s.once.Do(s.stop)
	}
	return response, err
}

// TestAnExporterThatStopsAfterItsWriteCopiesNoRowTwice: an exporter that stops after its batch
// index is stored and before its compare-and-set leaves the cursor where it was. A fresh exporter's
// startup round, the ordinary path of every start, rebuilds a batch from that cursor with two more
// rows committed since, finds the stopped one's index under the same key, verifies it and every
// local row of its range, advances the cursor to that index's end without writing over it, and
// exports the two later rows in the next batch: every row once, the stored index unchanged.
func TestAnExporterThatStopsAfterItsWriteCopiesNoRowTwice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	generation := activeGeneration(t, st)
	for _, name := range []string{"r1", "r2", "r3"} {
		release(t, st, name)
	}
	r3 := localRow(t, st, "r3")

	bucket := gcstest.ServeGCS(t, testBucket)
	bucket.Grant("storage.objects.create", "storage.objects.get")
	stopped, stop := context.WithCancel(ctx)
	defer stop()
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	client, err := auditexport.NewGCS(ctx, testBucket, append(bucket.ClientOptions(), option.WithHTTPClient(&http.Client{Transport: &stopAfterUpload{base: base, stop: stop}}))...)
	if err != nil {
		t.Fatal(err)
	}
	first := newExporter(t, pool, auditexport.NewArchive(client))
	firstKey := keyOf(audit.GenerationStart(generation))
	// All three rows are below a snapshot's xmin first, so the stopped write holds all three.
	testwait.Eventually(t, "the three rows below the snapshot's xmin", func() bool {
		found, err := store.DiscoverAuditExport(ctx, pool, generation, 3, nil)
		return err == nil && len(found.Candidates) == 3
	})
	if err := first.Drain(stopped); err == nil {
		t.Fatal("the exporter that stopped after its write answered no failure")
	}
	written, held := bucket.Inspect(firstKey)
	if !held {
		t.Fatal("the stopped exporter wrote no index")
	}
	if c, object := committed(t, st, generation); c != audit.GenerationStart(generation) || object != "" {
		t.Fatalf("an exporter that stopped after its write moved the cursor to %s naming %q", position(c), object)
	}
	stopRows, _ := archived(t, auditexport.NewArchive(mustGCS(t, bucket)), bucket, generation)
	if len(stopRows) != 3 || stopRows[2].Cursor() != r3.Cursor {
		t.Fatalf("the stopped exporter's index holds %d rows ending at %v; want r1 to r3", len(stopRows), stopRows)
	}

	release(t, st, "r4")
	release(t, st, "r5")
	archive := auditexport.NewArchive(mustGCS(t, bucket))
	second := newExporter(t, pool, archive)
	running, end := context.WithCancel(ctx)
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		second.Run(running)
	}()
	defer func() { end(); <-ran }()
	testwait.Eventually(t, "the second exporter's startup round adopting the stored index", func() bool {
		c, _ := committed(t, st, generation)
		return c.Compare(r3.Cursor) >= 0
	})
	r5 := localRow(t, st, "r5")
	testwait.Eventually(t, "the later rows exported", func() bool {
		if cursorAt(t, st, r5.Cursor)() {
			return true
		}
		if err := second.Drain(ctx); err != nil {
			t.Logf("a round answered %v", err)
		}
		return cursorAt(t, st, r5.Cursor)()
	})
	if after, _ := bucket.Inspect(firstKey); after.Generation != written.Generation || string(after.Body) != string(written.Body) {
		t.Fatalf("the stopped exporter's index was written over: generation %d, now %d", written.Generation, after.Generation)
	}
	keys := requireArchivedOnce(t, st, archive, bucket, generation,
		localRow(t, st, "r1"), localRow(t, st, "r2"), r3, localRow(t, st, "r4"), r5)
	if len(keys) < 2 || keys[0] != firstKey {
		t.Fatalf("the archive chain is %q; want the stopped exporter's index, then the later rows'", keys)
	}
}

func mustGCS(t *testing.T, bucket *gcstest.GCS) *auditexport.GCS {
	t.Helper()
	client, err := auditexport.NewGCS(t.Context(), testBucket, bucket.ClientOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// openTransactions counts the transactions open on st's database now, the asking one's aside.
func openTransactions(t *testing.T, st *store.Store) int {
	t.Helper()
	var open int
	if err := st.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and xact_start is not null`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	return open
}

// TestAReleaseSucceedsWhileTheBucketRefusesWrites: while the exporter's upload is held at the
// bucket, no transaction of its database is open and a release commits; once the bucket refuses
// every write (403), a round fails, the cursor stays, releases still commit, and the lag rises
// with the unexported backlog, a failed sample included.
func TestAReleaseSucceedsWhileTheBucketRefusesWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	archive, bucket := newArchive(t)
	exporter := newExporter(t, pool, archive)
	generation := activeGeneration(t, st)
	release(t, st, "before")
	before := localRow(t, st, "before")
	// The row must be eligible before the held round, or the round makes no upload to hold.
	testwait.Eventually(t, "the first row below the snapshot's xmin", func() bool {
		found, err := store.DiscoverAuditExport(ctx, pool, generation, 1, nil)
		return err == nil && len(found.Candidates) == 1
	})

	hold := bucket.HoldNextUpload()
	drained := make(chan error, 1)
	go func() { drained <- exporter.Drain(ctx) }()
	testwait.Receive(t, "the held upload", hold.Entered())
	if open := openTransactions(t, st); open != 0 {
		t.Fatalf("%d transactions are open while the exporter's upload is held; want none", open)
	}
	release(t, st, "during the held upload")
	hold.Release()
	if err := testwait.Receive(t, "the held round", drained); err != nil {
		t.Fatalf("the held round: %v", err)
	}
	if c, _ := committed(t, st, generation); c != before.Cursor {
		t.Fatalf("after the held round the cursor stands at %s; want %s", position(c), position(before.Cursor))
	}

	bucket.Grant("storage.objects.get")
	release(t, st, "refused")
	refused := localRow(t, st, "refused")
	testwait.Eventually(t, "a round that reaches the refusing bucket", func() bool {
		var apiErr *googleapi.Error
		return errors.As(exporter.Drain(ctx), &apiErr) && apiErr.Code == http.StatusForbidden
	})
	release(t, st, "after the refusal")
	if c, _ := committed(t, st, generation); c != before.Cursor {
		t.Fatalf("a refused round moved the cursor to %s", position(c))
	}
	if err := exporter.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	first, known := exporter.Lag()
	if !known || first <= 0 {
		t.Fatalf("the lag with an unexported backlog reads %v, %t; want a positive value", first, known)
	}
	// floor is the age of row refused, an unexported row, so the lag is at least that.
	floor := rowAge(t, st, refused.Cursor.AuditID)
	if err := exporter.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	second, _ := exporter.Lag()
	if second < floor || second <= first {
		t.Fatalf("the lag read %v, then %v, while the unexported row refused's age had reached %v; want it rising with the backlog", first, second, floor)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := exporter.SampleLag(gone); err == nil {
		t.Fatal("a sample on an ended context succeeded")
	}
	testwait.Eventually(t, "the lag after a failed sample rising past the last one", func() bool {
		lag, known := exporter.Lag()
		return known && lag > second
	})
	if _, keys := archived(t, archive, bucket, generation); len(keys) != 1 {
		t.Fatalf("the refusing bucket holds %d indexes; want the one written before it refused", len(keys))
	}
}

// copyRows writes rows into generation with the given transaction ids and audit ids, as a move's
// restore writes the rows it copies from another history, whose transaction counter ran ahead of
// this database's. It is one of store/audit_writer_test.go's listed fixtures: nothing but a
// restore writes those columns, and AppendAudit takes this database's own transaction id. The
// restore is the fixture administrator's (storetest.AdminPool), never st's serving login.
func copyRows(t *testing.T, st *store.Store, generation audit.SourceGeneration, ids []int64, xacts []uint64) {
	t.Helper()
	admin := storetest.AdminPool(t, st.Pool)
	for i := range ids {
		detail := `{"credential_id":"copied-` + strconv.FormatInt(ids[i], 10) + `"}`
		if _, err := admin.Exec(context.Background(),
			`insert into audit (id, at, kind, actor, detail, facts, xact_id, source_generation)
			 values ($1, $2, 'grant.used', 'launcher:copied', $3::jsonb, '{}'::jsonb, $4::text::xid8, $5)`,
			ids[i], time.Now().UTC(), detail, strconv.FormatUint(xacts[i], 10), [16]byte(generation)); err != nil {
			t.Fatalf("copy the other history's row %d: %v", ids[i], err)
		}
	}
}

// currentXact is a transaction id the database has handed out by now.
func currentXact(t *testing.T, st *store.Store) uint64 {
	t.Helper()
	var text string
	if err := st.Pool.QueryRow(context.Background(), `select pg_current_xact_id()::text`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestASealedGenerationDoesNotUseTheDestinationHorizon: rows copied from another history carry
// transaction ids far above this database's counter, and ids above its sequence. While their
// generation is active, they sort after every transaction this database can still run, so none of
// them is exported. Once a rotation seals that generation before writers resume, it takes no
// horizon: every copied row is exported once, and so is every new row of the fresh generation,
// whose transaction ids and audit ids are lower than the copied ones.
func TestASealedGenerationDoesNotUseTheDestinationHorizon(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	archive, bucket := newArchive(t)
	exporter := newExporter(t, pool, archive)
	copied := activeGeneration(t, st)
	ahead := currentXact(t, st) + 1_000_000
	copyRows(t, st, copied, []int64{900_000_001, 900_000_002, 900_000_003}, []uint64{ahead, ahead, ahead + 5})

	if err := exporter.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, _ := archived(t, archive, bucket, copied); len(rows) != 0 {
		t.Fatalf("the active generation's rows above every running transaction were exported: %d", len(rows))
	}

	fresh := rotate(t, st)
	release(t, st, "new-1")
	release(t, st, "new-2")
	newRows := []store.AuditExportCandidate{localRow(t, st, "new-1"), localRow(t, st, "new-2")}
	copiedRows := []store.AuditExportCandidate{localRow(t, st, "copied-900000001"), localRow(t, st, "copied-900000002"), localRow(t, st, "copied-900000003")}
	if newRows[0].Cursor.XactID >= ahead || newRows[0].Cursor.AuditID >= copiedRows[0].Cursor.AuditID || newRows[0].Cursor.Generation != fresh {
		t.Fatalf("fixture: the fresh generation's first row %s must have a lower transaction and id than the copied ones", position(newRows[0].Cursor))
	}
	drainUntil(t, exporter, "both generations exported", func() bool {
		return cursorAt(t, st, copiedRows[2].Cursor)() && cursorAt(t, st, newRows[1].Cursor)()
	})
	requireArchivedOnce(t, st, archive, bucket, copied, copiedRows...)
	requireArchivedOnce(t, st, archive, bucket, fresh, newRows...)
}

// otherWriter is a batch of rows another exporter published at start, each row with detail's
// content, through its own archive client of the same bucket.
func otherWriter(t *testing.T, bucket *gcstest.GCS, start audit.Cursor, rows []store.AuditExportCandidate, detail func(int64) any) auditexport.IndexSummary {
	t.Helper()
	batch := newBatch(t, auditexport.NewArchive(mustGCS(t, bucket)), start)
	for _, row := range rows {
		f := rowFixture(row.Cursor, row.At)
		f.detail = detail(row.Cursor.AuditID)
		mustAdd(t, batch, f)
	}
	return mustPublish(t, batch)
}

// TestReconciliationUsesTheObjectProjectionVersion: an index stored under the cursor's key is
// read under the projection version it records. One that records a version this binary has no
// codec for is refused, even when its bytes would verify under version 1: its generation's
// cursor stays, the object stays as it was, the lag counts that generation's backlog, and the
// other generation and a release go on. One of version 1 whose rows' projections differ from the
// local rows' under that version is refused too. One of version 1 whose rows match is adopted:
// the cursor moves to its end and the rows after it follow in the next index.
func TestReconciliationUsesTheObjectProjectionVersion(t *testing.T) {
	t.Parallel()
	t.Run("an unsupported version stops its generation alone", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st, pool := exportDB(t)
		archive, bucket := newArchive(t)
		exporter := newExporter(t, pool, archive)
		old := activeGeneration(t, st)
		release(t, st, "old-1")
		release(t, st, "old-2")
		oldRows := []store.AuditExportCandidate{localRow(t, st, "old-1"), localRow(t, st, "old-2")}
		fresh := rotate(t, st)
		release(t, st, "fresh-1")
		freshRow := localRow(t, st, "fresh-1")

		// Another exporter's index of the old rows, relabelled as version 2: its bytes are a valid
		// version 1 index.
		scratch := gcstest.ServeGCS(t, testBucket)
		scratch.Grant("storage.objects.create", "storage.objects.get")
		summary := otherWriter(t, scratch, audit.GenerationStart(old), oldRows, rowDetail)
		stored, _ := scratch.Inspect(summary.Key)
		stored.Metadata["projection_version"] = "2"
		bucket.SeedObject(summary.Key, gcstest.Seed{ContentType: stored.ContentType, Body: stored.Body, Metadata: stored.Metadata})
		seeded, _ := bucket.Inspect(summary.Key)

		drainUntil(t, exporter, "the fresh generation exported", cursorAt(t, st, freshRow.Cursor))
		for range 2 {
			err := exporter.Drain(ctx)
			if !errors.Is(err, auditexport.ErrUnsupportedVersion) {
				t.Fatalf("a round over the version 2 index answered %v; want the unsupported version", err)
			}
		}
		if c, object := committed(t, st, old); c != audit.GenerationStart(old) || object != "" {
			t.Fatalf("the version 2 index moved its generation's cursor to %s naming %q", position(c), object)
		}
		if after, _ := bucket.Inspect(summary.Key); after.Generation != seeded.Generation {
			t.Fatalf("the version 2 index was written over")
		}
		release(t, st, "a release beside the stopped generation")
		if err := exporter.SampleLag(ctx); err != nil {
			t.Fatal(err)
		}
		if lag, known := exporter.Lag(); !known || lag <= 0 {
			t.Fatalf("the lag with a stopped generation's backlog reads %v, %t; want a positive value", lag, known)
		}
		requireArchivedOnce(t, st, archive, bucket, fresh, freshRow)
	})
	t.Run("a version 1 index with other projections is refused", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st, pool := exportDB(t)
		archive, bucket := newArchive(t)
		exporter := newExporter(t, pool, archive)
		generation := activeGeneration(t, st)
		release(t, st, "one")
		release(t, st, "two")
		rows := []store.AuditExportCandidate{localRow(t, st, "one"), localRow(t, st, "two")}
		summary := otherWriter(t, bucket, audit.GenerationStart(generation), rows, func(int64) any { return object{{"row", "another projection"}} })
		testwait.Eventually(t, "a round that reads the conflicting index", func() bool {
			return errors.Is(exporter.Drain(ctx), auditexport.ErrCorrupt)
		})
		if c, _ := committed(t, st, generation); c != audit.GenerationStart(generation) {
			t.Fatalf("a conflicting index moved the cursor to %s", position(c))
		}
		if _, held := bucket.Inspect(keyOf(summary.End)); held {
			t.Fatal("the exporter went on past the conflicting index")
		}
	})
	t.Run("a matching version 1 index is adopted", func(t *testing.T) {
		t.Parallel()
		st, pool := exportDB(t)
		archive, bucket := newArchive(t)
		exporter := newExporter(t, pool, archive)
		generation := activeGeneration(t, st)
		for _, name := range []string{"one", "two", "three"} {
			release(t, st, name)
		}
		rows := []store.AuditExportCandidate{localRow(t, st, "one"), localRow(t, st, "two"), localRow(t, st, "three")}
		winner := otherWriter(t, bucket, audit.GenerationStart(generation), rows[:2], rowDetail)
		drainUntil(t, exporter, "the rows after the adopted index", cursorAt(t, st, rows[2].Cursor))
		keys := requireArchivedOnce(t, st, archive, bucket, generation, rows...)
		if len(keys) != 2 || keys[0] != winner.Key {
			t.Fatalf("the chain is %q; want the adopted index %s, then the third row's", keys, winner.Key)
		}
	})
}

// rowAge is how old row id is by the database's clock, in seconds.
func rowAge(t *testing.T, st *store.Store, id int64) float64 {
	t.Helper()
	var age float64
	if err := st.Pool.QueryRow(context.Background(), `select extract(epoch from clock_timestamp() - at)::float8 from audit where id = $1`, id).Scan(&age); err != nil {
		t.Fatal(err)
	}
	return age
}

// TestCommittedBacklogLagIncludesRowsBehindXmin: the lag is absent until the first sample, 0 once
// every row is exported, and, while a transaction holding a lower transaction id keeps two later
// committed rows from export, the database clock minus the older of those rows' at: they count
// though the exporter may not select them yet. Once the holder commits and every row is exported,
// it reads 0 again.
func TestCommittedBacklogLagIncludesRowsBehindXmin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	archive, _ := newArchive(t)
	exporter := newExporter(t, pool, archive)
	generation := activeGeneration(t, st)
	if lag, known := exporter.Lag(); known {
		t.Fatalf("the lag before any sample reads %v; want it absent", lag)
	}
	release(t, st, "first")
	first := localRow(t, st, "first")
	drainUntil(t, exporter, "the first row exported", cursorAt(t, st, first.Cursor))
	if err := exporter.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	if lag, known := exporter.Lag(); !known || lag != 0 {
		t.Fatalf("with every row exported the lag reads %v, %t; want 0", lag, known)
	}

	holder := begin(t, st)
	appendIn(t, holder, "held")
	release(t, st, "behind-1")
	release(t, st, "behind-2")
	behind := localRow(t, st, "behind-1")
	if err := exporter.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := committed(t, st, generation); c != first.Cursor {
		t.Fatalf("rows behind a held lower transaction were exported: the cursor stands at %s", position(c))
	}
	low := rowAge(t, st, behind.Cursor.AuditID)
	if err := exporter.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	high := rowAge(t, st, behind.Cursor.AuditID)
	if lag, _ := exporter.Lag(); lag < low || lag > high {
		t.Fatalf("the lag reads %v; want the age of the oldest committed row behind the held transaction, between %v and %v", lag, low, high)
	}

	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	last := localRow(t, st, "behind-2")
	drainUntil(t, exporter, "every row exported", cursorAt(t, st, last.Cursor))
	if err := exporter.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	if lag, _ := exporter.Lag(); lag != 0 {
		t.Fatalf("with every row exported again the lag reads %v; want 0", lag)
	}
}

// setCursor writes c as its generation's committed cursor, as a restore of the progress table
// leaves it, outside the exporter: as the fixture administrator (storetest.AdminPool), never st's
// serving login.
func setCursor(t *testing.T, st *store.Store, c audit.Cursor) {
	t.Helper()
	var xact *string
	phase := "legacy"
	if c.Phase == audit.CursorXact {
		text := strconv.FormatUint(c.XactID, 10)
		phase, xact = "xid", &text
	}
	if _, err := storetest.AdminPool(t, st.Pool).Exec(context.Background(), `update audit_export_cursor set phase = $2, xact_id = $3::text::xid8, last_id = $4 where source_generation = $1`,
		uuid.UUID(c.Generation), phase, xact, c.AuditID); err != nil {
		t.Fatal(err)
	}
}

// TestAnActiveCursorWithoutItsAnchorStopsOnlyItsGeneration: an active generation's committed
// cursor that names no row of it, below the snapshot's xmax, as a restore without a rotation can
// leave it, stops that generation: every round answers ErrAuditExportAnchorMissing, the cursor
// stays and nothing is archived, and its row is never taken as drained. The lag counts that
// generation's backlog from its start rather than from the refused cursor, after which no row
// follows: the oldest row's age, never a false zero. A sealed generation whose cursor names no row
// of it, as a restored history's may, still exports the row after its cursor.
func TestAnActiveCursorWithoutItsAnchorStopsOnlyItsGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	archive, bucket := newArchive(t)
	exporter := newExporter(t, pool, archive)
	sealed := activeGeneration(t, st)
	release(t, st, "sealed-row")
	sealedRow := localRow(t, st, "sealed-row")
	active := rotate(t, st)
	release(t, st, "active-row")
	activeRow := localRow(t, st, "active-row")

	sealedCursor := audit.Cursor{Generation: sealed, Phase: audit.CursorXact, XactID: sealedRow.Cursor.XactID - 1, AuditID: sealedRow.Cursor.AuditID}
	activeCursor := audit.Cursor{Generation: active, Phase: audit.CursorXact, XactID: activeRow.Cursor.XactID, AuditID: activeRow.Cursor.AuditID + 1_000_000}
	setCursor(t, st, sealedCursor)
	setCursor(t, st, activeCursor)

	drainUntil(t, exporter, "the sealed generation's row exported", cursorAt(t, st, sealedRow.Cursor))
	for range 2 {
		err := exporter.Drain(ctx)
		if !errors.Is(err, store.ErrAuditExportAnchorMissing) || errors.Is(err, store.ErrAuditExportCursorAhead) {
			t.Fatalf("a round over the active generation's unanchored cursor answered %v; want ErrAuditExportAnchorMissing", err)
		}
	}
	if c, object := committed(t, st, active); c != activeCursor || object != "" {
		t.Fatalf("the unanchored cursor moved to %s naming %q", position(c), object)
	}
	if _, held := bucket.Inspect(keyOf(activeCursor)); held {
		t.Fatal("the exporter archived rows after an unanchored cursor")
	}
	witnesses, err := verifyAll(t, archive, keyOf(sealedCursor))
	if err != nil || len(witnesses) != 1 || witnesses[0].Cursor() != sealedRow.Cursor {
		t.Fatalf("the sealed generation's index after its unanchored cursor: %v, %v; want its row", witnesses, err)
	}
	low := rowAge(t, st, activeRow.Cursor.AuditID)
	if err := exporter.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	if lag, known := exporter.Lag(); !known || lag < low {
		t.Fatalf("the lag of the stopped generation reads %v, %t; want at least the age of its row, %v", lag, known, low)
	}
}

// TestAHistoryMismatchDropsTheExportersVerifiedPosition: an exporter that already drained a
// generation through its last row, and so verified that position, meets a changed history in the
// same process: a restore without a rotation leaves a row that sorts before that position
// unexported and a cursor ahead of the database's transactions. Every round answers
// ErrAuditExportCursorAhead and moves nothing. The lag counts the generation from its start, not
// from the position verified before the change, after which no row follows: at least the oldest
// row's age, never a false zero.
func TestAHistoryMismatchDropsTheExportersVerifiedPosition(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	archive, _ := newArchive(t)
	exporter := newExporter(t, pool, archive)
	generation := activeGeneration(t, st)
	for _, name := range []string{"before-1", "before-2"} {
		release(t, st, name)
	}
	first, last := localRow(t, st, "before-1"), localRow(t, st, "before-2")
	drainUntil(t, exporter, "the generation drained through its last row", cursorAt(t, st, last.Cursor))
	if err := exporter.Drain(ctx); err != nil {
		t.Fatal(err)
	}

	// The restored history: a row whose transaction sorts before the verified position, and a
	// cursor ahead of every transaction this database has begun.
	copyRows(t, st, generation, []int64{900_000_201}, []uint64{first.Cursor.XactID - 1})
	ahead := audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: currentXact(t, st) + 1_000_000, AuditID: 5}
	setCursor(t, st, ahead)
	for range 2 {
		if err := exporter.Drain(ctx); !errors.Is(err, store.ErrAuditExportCursorAhead) {
			t.Fatalf("a round over the changed history answered %v; want ErrAuditExportCursorAhead", err)
		}
	}
	if c, _ := committed(t, st, generation); c != ahead {
		t.Fatalf("the refused cursor moved to %s", position(c))
	}
	low := rowAge(t, st, first.Cursor.AuditID)
	if err := exporter.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	if lag, known := exporter.Lag(); !known || lag < low {
		t.Fatalf("the lag after the history changed reads %v, %t; want at least the oldest row's age, %v, counted from the generation's start", lag, known, low)
	}
}
