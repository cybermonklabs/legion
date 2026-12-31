//go:build twobuild

package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	corpusFixtureOutput   = "DISPATCH_TEST_CORPUS_FIXTURE_OUT"
	corpusFixtureInput    = "DISPATCH_TEST_CORPUS_FIXTURE"
	corpusFixtureDatabase = "dispatch_uploaded_corpus"
)

type corpusFixture struct {
	PreviousBuild            string
	PreviousRecordsRoomState bool
	Projects                 [2]string
	Documents                [2][]corpusDocument
	Launcher                 string
	Postgres                 string
	LocaleCType              string
	Tar                      string
	directory                string
}

func openCorpusFixture(t *testing.T, build previousBuild) *corpusFixture {
	t.Helper()
	dir := os.Getenv(corpusFixtureInput)
	if dir == "" {
		return nil
	}
	if os.Getenv(corpusFixtureOutput) != "" {
		t.Fatal("the corpus fixture builder must start with a fresh database")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "corpus.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := corpusFixture{directory: dir}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("read the uploaded corpus: %v", err)
	}
	if fixture.PreviousBuild != build.commit {
		t.Fatalf("corpus fixture previous build = %q, want %q", fixture.PreviousBuild, build.commit)
	}
	if fixture.Projects[0] == "" || fixture.Projects[1] == "" || fixture.Projects[0] == fixture.Projects[1] {
		t.Fatalf("corpus fixture needs two distinct writing projects, got %q", fixture.Projects)
	}
	return &fixture
}

func buildCorpusFixture(t *testing.T, dir string, build previousBuild, builds *twoBuilds, sides []documentSide, directions, projects [2]string, previousRecordsRoomState bool) {
	t.Helper()
	fixture := corpusFixture{
		PreviousBuild: build.commit, PreviousRecordsRoomState: previousRecordsRoomState, Projects: projects,
		Launcher: os.Getenv("PG_SERVER"), Postgres: os.Getenv("POSTGRES"),
		LocaleCType: os.Getenv("LOCALE_CTYPE"), Tar: os.Getenv("PG_SNAPSHOT_TAR_RUNFILE"),
	}
	var running sync.WaitGroup
	for index, writer := range sides {
		running.Go(func() {
			t.Run(directions[index]+" corpus", func(t *testing.T) {
				fixture.Documents[index] = writeCorpus(t, builds, writer, sides[1-index], projects[index])
			})
		})
	}
	running.Wait()
	if t.Failed() {
		return
	}
	waitForEveryEventPublished(t, builds.database)
	stop(t, builds.current())
	stop(t, builds.previous())

	writeCorpusFile(t, filepath.Join(dir, "rows.gz"), func(out io.Writer) error {
		compressed := gzip.NewWriter(out)
		writeCorpusRows(t, builds.database, compressed)
		return compressed.Close()
	})
	keepCorpusDatabase(t, builds.database)
	writeCorpusFile(t, filepath.Join(dir, "corpus.json"), func(out io.Writer) error {
		return json.NewEncoder(out).Encode(fixture)
	})
}

func keepCorpusDatabase(t *testing.T, database *store.Store) {
	t.Helper()
	name := database.Pool.Config().ConnConfig.Database
	testwait.Returns(t, "close the uploaded corpus database", database.Pool.Close)
	admin, err := pgx.Connect(t.Context(), os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	// The test harness drops its own database once the builder exits.
	if _, err := admin.Exec(t.Context(), "create database "+pgx.Identifier{corpusFixtureDatabase}.Sanitize()+
		" template "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		t.Fatalf("keep the database written by the upload API: %v", err)
	}
}

func writeCorpusFile(t *testing.T, path string, write func(io.Writer) error) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := write(file); err != nil {
		t.Fatalf("write corpus fixture %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func restoreCorpusFixture(t *testing.T, fixture *corpusFixture) *store.Store {
	t.Helper()
	start := time.Now()
	database := startCorpusPostgres(t, fixture)
	t.Logf("restored the uploaded corpus in %s", time.Since(start))
	start = time.Now()
	file, err := os.Open(filepath.Join(fixture.directory, "rows.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	expected, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer expected.Close()
	count := writeCorpusRows(t, database, &corpusRowComparison{expected: expected})
	extra, err := io.Copy(io.Discard, expected)
	if err != nil {
		t.Fatalf("read the end of the uploaded corpus row witness: %v", err)
	}
	if extra != 0 {
		t.Fatalf("the uploaded corpus row witness has %d extra bytes after the restored rows", extra)
	}
	t.Logf("matched %d restored corpus rows to the upload witness in %s", count, time.Since(start))
	return database
}

func startCorpusPostgres(t *testing.T, fixture *corpusFixture) *store.Store {
	t.Helper()
	root := os.Getenv("TEST_SRCDIR")
	runfile := func(path string) string {
		if root == "" || path == "" || !filepath.IsLocal(path) {
			t.Fatalf("invalid PostgreSQL corpus runfile %q", path)
		}
		return filepath.Join(root, path)
	}
	// Use a short directory so PostgreSQL's Unix socket path fits even on long Bazel paths.
	work, err := os.MkdirTemp("/tmp", "dispatch-corpus-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(work); err != nil {
			t.Error(err)
		}
	})
	command := exec.CommandContext(t.Context(), "bash", runfile(fixture.Launcher), "-c", "listen_addresses=", "-c", "unix_socket_directories="+work)
	command.Env = append(os.Environ(),
		"PORT=5432", "TEST_TMPDIR="+work, "TEST_UNDECLARED_OUTPUTS_DIR=", "RUNFILES_DIR=/",
		"POSTGRES="+runfile(fixture.Postgres), "LOCALE_CTYPE="+runfile(fixture.LocaleCType),
		"PG_SNAPSHOT_TAR="+runfile(fixture.Tar), "PG_SNAPSHOT_ARCHIVE="+filepath.Join(fixture.directory, "postgres.tar.zst"),
	)
	procgroup.Prepare(command)
	command.WaitDelay = testwait.CleanupShare()
	postgres := cmdtest.Start(t, "the restored corpus PostgreSQL", command)
	postgres.WaitForOutput(t, "database system is ready to accept connections")
	dsn := url.URL{
		Scheme: "postgres", User: url.User("postgres"), Host: "127.0.0.1:5432", Path: "/" + corpusFixtureDatabase,
		RawQuery: url.Values{"host": {work}, "sslmode": {"disable"}}.Encode(),
	}
	database, err := store.Open(testwait.Context(t), dsn.String())
	if err != nil {
		t.Fatalf("open the restored corpus database: %v", err)
	}
	database.FileSearch = store.FileSearchAll
	t.Cleanup(func() { testwait.Returns(t, "close the restored corpus pool", database.Pool.Close) })
	return database
}

type corpusRowComparison struct {
	expected io.Reader
	buffer   []byte
}

func (match *corpusRowComparison) Write(actual []byte) (int, error) {
	if cap(match.buffer) < len(actual) {
		match.buffer = make([]byte, len(actual))
	}
	expected := match.buffer[:len(actual)]
	if _, err := io.ReadFull(match.expected, expected); err != nil {
		return 0, fmt.Errorf("uploaded rows ended before the restored rows: %w", err)
	}
	if !bytes.Equal(expected, actual) {
		return 0, fmt.Errorf("restored rows differ from the API-written corpus")
	}
	return len(actual), nil
}

func writeCorpusRows(t *testing.T, database *store.Store, output io.Writer) int64 {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local timezone = 'UTC'`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `
		select n.nspname, c.relname, c.relkind::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r','m','S') and c.relpersistence <> 't'
		  and n.nspname <> 'information_schema' and left(n.nspname, 3) <> 'pg_'
		order by n.nspname collate "C", c.relname collate "C"`)
	if err != nil {
		t.Fatal(err)
	}
	type relation struct{ Schema, Name, Kind string }
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
	if err != nil {
		t.Fatal(err)
	}
	var count int64
	pg := tx.Conn().PgConn()
	for _, table := range tables {
		name := pgx.Identifier{table.Schema, table.Name}.Sanitize()
		if _, err := fmt.Fprintf(output, "relation %q\n", name); err != nil {
			t.Fatalf("compare corpus relation %s: %v", name, err)
		}
		query := `copy (select owned::text from only ` + name + ` as owned order by owned::text collate "C") to stdout`
		if table.Kind == "S" {
			// PostgreSQL restores last_value and is_called. Its WAL reservation can differ.
			query = `copy (select last_value, is_called from only ` + name + `) to stdout`
		}
		tag, err := pg.CopyTo(ctx, output, query)
		if err != nil {
			t.Fatalf("compare corpus rows in %s: %v", name, err)
		}
		count += tag.RowsAffected()
	}
	if count == 0 {
		t.Fatal("the database held no rows to prove corpus equivalence")
	}
	return count
}

func requireCorpusInventory(t *testing.T, builds *twoBuilds, writer, reader documentSide, project string, documents []corpusDocument) []corpusDocument {
	t.Helper()
	files := corpusFiles(t, writer.corpus)
	rows, err := builds.database.Pool.Query(t.Context(), `
		select a.name, a.id::text from artifacts a join issues i on i.key = a.issue_key
		where i.project_key = $1 and i.title = 'Corpus documents' and a.name like 'corpus-%.md'`, project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	stored := make(map[string]string)
	for rows.Next() {
		var name, id string
		if err := rows.Scan(&name, &id); err != nil {
			t.Fatal(err)
		}
		if _, found := stored[name]; found {
			t.Fatalf("the corpus project %s holds two artifacts named %s", project, name)
		}
		stored[name] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	position := 0
	for index, file := range files {
		markdown, wanted := readCorpusFile(t, builds, writer, reader, file)
		if !wanted {
			continue
		}
		name := fmt.Sprintf("corpus-%d.md", index)
		id := stored[name]
		if position >= len(documents) || id == "" || documents[position] != (corpusDocument{File: file, ArtifactID: id, Source: sha256.Sum256(markdown)}) {
			t.Fatalf("the restored %s corpus differs at source %s and artifact %s", writer.name, file, name)
		}
		delete(stored, name)
		position++
	}
	if position == 0 || position != len(documents) || len(stored) != 0 {
		t.Fatalf("the restored %s corpus has %d checked files for %d fixture entries and %d extra artifacts", writer.name, position, len(documents), len(stored))
	}
	return documents
}
