package ompsessions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// idTable is the id table as the database's owner makes it on a shared session database
// (INFRA-7950's statements), and refTables the blob and reference tables as Oh My Pi's store makes
// them at the pinned release (createBlobsTable, createRefsTable and createRefsIndex,
// sql-session-storage.ts). Legion makes none of them, so a test makes them as their owner would.
var (
	idTable = []string{
		"CREATE TABLE IF NOT EXISTS public.omp_session_files_ids (path TEXT PRIMARY KEY, session_id TEXT NOT NULL)",
		"CREATE INDEX IF NOT EXISTS omp_session_files_sid ON public.omp_session_files_ids (session_id)",
	}
	refTables = []string{
		"CREATE TABLE IF NOT EXISTS public.omp_session_files_blobs (sha256 TEXT PRIMARY KEY, content BYTEA NOT NULL, " +
			"byte_len BIGINT NOT NULL, mime_type TEXT, created_ms BIGINT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS public.omp_session_files_refs (path TEXT NOT NULL, sha256 TEXT NOT NULL, PRIMARY KEY (path, sha256))",
		"CREATE INDEX IF NOT EXISTS omp_session_files_rhash ON public.omp_session_files_refs (sha256)",
	}
)

// connectWithKeys is connectWithTables' database with statements, each of idTable or refTables,
// run in it as their owner would.
func connectWithKeys(t *testing.T, statements ...[]string) *Conn {
	t.Helper()
	conn := connectWithTables(t)
	for _, statement := range slices.Concat(statements...) {
		if _, err := conn.c.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return conn
}

// idOf is path's row of the id table: the id it holds, and whether there is one.
func idOf(t *testing.T, conn *Conn, path string) (string, bool) {
	t.Helper()
	rows, err := conn.c.Query(context.Background(), "SELECT session_id FROM omp_session_files_ids WHERE path = $1", path)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := column(rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) == 0 {
		return "", false
	}
	return ids[0], true
}

// refsOf is each blob path's references name, in sha256 order.
func refsOf(t *testing.T, conn *Conn, path string) []string {
	t.Helper()
	rows, err := conn.c.Query(context.Background(), "SELECT sha256 FROM omp_session_files_refs WHERE path = $1 ORDER BY sha256 COLLATE \"C\"", path)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := column(rows)
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

// blobHash is the name of a blob whose bytes are content: its sha256 in lower-case hex.
func blobHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// putBlobs puts a row of the blob table for each of hashes, as the store lands a blob.
func putBlobs(t *testing.T, conn *Conn, hashes ...string) {
	t.Helper()
	for _, hash := range hashes {
		if _, err := conn.c.Exec(context.Background(), "INSERT INTO omp_session_files_blobs (sha256, content, byte_len, mime_type, created_ms) "+
			"VALUES ($1, '\\x00'::bytea, 1, 'image/png', 0)", hash); err != nil {
			t.Fatal(err)
		}
	}
}

// imageLine is a message entry whose content holds an image for each of hashes, each by its blob
// reference, as Oh My Pi persists an image it has put in its blob store.
func imageLine(hashes ...string) string {
	var images []string
	for _, hash := range hashes {
		images = append(images, `{"type":"image","data":"blob:sha256:`+hash+`","mimeType":"image/png"}`)
	}
	return `{"type":"message","message":{"role":"user","content":[` + strings.Join(images, ",") + `]}}` + "\n"
}

// titleSlot is a title slot line as Oh My Pi writes it first in a session file.
const titleSlot = `{"type":"title","v":1,"title":"Legion tester · INFRA-7923","source":"auto","updatedAt":"2026-12-05T00:00:00.000Z","pad":"   "}` + "\n"

// The id Oh My Pi's store keeps for a file is the one its session header names, read by the
// store's own rule (sessionHeaderIdInPrefix): the first line, or the line after a title slot,
// whole up to its newline, a JSON object whose type is "session" and whose id is a string, each
// key as written.
func TestTheHeaderIDIsTheStoresRule(t *testing.T) {
	for _, row := range []struct {
		name, head, want string
		ok               bool
	}{
		{"a header", header("Abc-1"), "Abc-1", true},
		{"a header after a title slot", titleSlot + header("abc-1"), "abc-1", true},
		{"a header ended by CRLF", `{"type":"session","id":"abc-1"}` + "\r\n", "abc-1", true},
		{"a title slot whose v is 1.0", strings.Replace(titleSlot, `"v":1`, `"v":1.0`, 1) + header("abc-1"), "abc-1", true},
		{"a title slot whose source is null, which is no title slot", strings.Replace(titleSlot, `"auto"`, "null", 1) + header("abc-1"), "", false},
		{"a title slot alone", titleSlot, "", false},
		{"a header with no newline after it", `{"type":"session","id":"abc-1"}`, "", false},
		{"a blank line before the header", "\n" + header("abc-1"), "", false},
		{"another record first", `{"type":"message"}` + "\n" + header("abc-1"), "", false},
		{"keys in another case", `{"TYPE":"session","ID":"abc-1"}` + "\n", "", false},
		{"an id that is null", `{"type":"session","id":null}` + "\n", "", false},
		{"an id that is a number", `{"type":"session","id":7}` + "\n", "", false},
		{"no JSON", "not json\n", "", false},
	} {
		if id, ok := headerID([]byte(row.head)); id != row.want || ok != row.ok {
			t.Errorf("%s: headerID = %q, %t; want %q, %t", row.name, id, ok, row.want, row.ok)
		}
	}
}

// baseFindByID is FindByID's statement before it read the id table: the newest row whose path ends
// in `_<id>.jsonl`, by its name alone. It is the controls' statement.
const baseFindByID = "SELECT path FROM public.omp_session_files WHERE right(path, $1) = $2 ORDER BY mtime_ms DESC, path ASC LIMIT 1"

// explain is the plan the server gives statement with arguments, one line of it per element.
func explain(t *testing.T, conn *Conn, statement string, arguments ...any) []string {
	t.Helper()
	rows, err := conn.c.Query(context.Background(), "EXPLAIN (COSTS OFF) "+statement, arguments...)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := column(rows)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// FindByID reads the id table through its index on session_id, then each candidate's first bytes:
// it answers the newest file whose session header names the id, the lesser path of two written in
// the same millisecond, and a file Import wrote whole in its row as one whose session is in its
// parts. A newer file the id table names under the id, whose header names another session, is
// passed over, and so is an id row whose file is gone. The id is compared in lower case, as the
// store keeps it. Its company is 4000 files of other sessions, each with its id row, as a shared
// store holds them, so the planner has a table to choose an index over. The controls are
// FindByID's statement before the id table, on the same rows: it answers the newer file of another
// session, and its plan reads the whole session table.
func TestFindByIDReadsTheIDTableByItsIndexAndEachCandidatesHeader(t *testing.T) {
	ctx := context.Background()
	conn := connectWithKeys(t, idTable, refTables)
	if _, err := conn.c.Exec(ctx, "INSERT INTO omp_session_files (path, content, mtime_ms, byte_len) "+
		"SELECT $1::text || '/--other-' || (g % 40) || '--/2026-11-19T22-12-27-829Z_' || md5(g::text) || '.jsonl', c, $2::bigint + g, octet_length(c) "+
		"FROM generate_series(1, 4000) g, LATERAL (SELECT '{\"type\":\"session\",\"version\":3,\"id\":\"' || md5(g::text) || '\"}' || E'\\n' AS c) s",
		podSessions, podSessionWritten); err != nil {
		t.Fatalf("seed the other sessions: %v", err)
	}
	if _, err := conn.c.Exec(ctx, "INSERT INTO omp_session_files_ids (path, session_id) "+
		"SELECT path, (split_part(content, E'\\n', 1)::json)->>'id' FROM omp_session_files"); err != nil {
		t.Fatalf("seed the other sessions' id rows: %v", err)
	}
	finds := func(t *testing.T, id, want string) {
		t.Helper()
		if path, found, err := FindByID(ctx, conn, id); err != nil || !found || path != want {
			t.Errorf("FindByID(%q) = %q, %t, %v; want %s", id, path, found, err, want)
		}
	}
	at := func(minutes int) time.Time {
		return time.UnixMilli(podSessionWritten).Add(time.Duration(minutes) * time.Minute)
	}
	named := func(folder, stamp string) string {
		return podSessions + "/--" + folder + "--/2026-11-19T" + stamp + "Z_" + podSessionID + ".jsonl"
	}

	if err := Replace(ctx, conn, podSessionFile, Absent, []byte(podSession), at(0)); err != nil {
		t.Fatal(err)
	}
	finds(t, podSessionID, podSessionFile)

	imported := named("imported", "22-13-27-829")
	if _, err := Import(ctx, conn, imported, []byte(titleSlot+podSession), at(1)); err != nil {
		t.Fatal(err)
	}
	finds(t, podSessionID, imported)

	tieA, tieB := named("tie-a", "22-14-27-829"), named("tie-b", "22-14-27-829")
	for _, path := range []string{tieB, tieA} {
		if err := Replace(ctx, conn, path, Absent, []byte(podSession), at(2)); err != nil {
			t.Fatal(err)
		}
	}
	finds(t, podSessionID, tieA)

	// A newer file named for the session that holds another one, which the id table names under
	// the session's id: a row the store's rule no longer holds, as an older build's move leaves it.
	foreign := named("state-workspaces-cybermonklabs-legion-infra-4108", "23-12-27-829")
	other := podSessionID[:30] + "28aa01"
	if err := Replace(ctx, conn, foreign, Absent, []byte(header(other)), at(3)); err != nil {
		t.Fatal(err)
	}
	if id, ok := idOf(t, conn, foreign); !ok || id != other {
		t.Fatalf("Replace of a file whose header names %s left the id row %q, %t; want %s", other, id, ok, other)
	}
	for _, statement := range []string{
		"UPDATE omp_session_files_ids SET session_id = $1 WHERE path = $2",
		"INSERT INTO omp_session_files_ids (path, session_id) VALUES ($2 || '.gone', $1)",
	} {
		if _, err := conn.c.Exec(ctx, statement, podSessionID, foreign); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := conn.c.Exec(ctx, "ANALYZE omp_session_files, omp_session_files_ids"); err != nil {
		t.Fatal(err)
	}

	t.Run("the newest file whose header names the id, passing over another session's", func(t *testing.T) {
		finds(t, podSessionID, tieA)
		finds(t, strings.ToUpper(podSessionID), tieA)
	})

	t.Run("the id table is read through its index", func(t *testing.T) {
		plan := explain(t, conn, byIDTable, podSessionID)
		t.Logf("EXPLAIN of FindByID's candidates:\n%s", strings.Join(plan, "\n"))
		if !slices.ContainsFunc(plan, func(line string) bool {
			return strings.Contains(line, "Index") && strings.Contains(line, "omp_session_files_sid")
		}) {
			t.Errorf("the plan of FindByID's candidates reads no index omp_session_files_sid")
		}
		if slices.ContainsFunc(plan, func(line string) bool { return strings.Contains(line, "Seq Scan") }) {
			t.Errorf("the plan of FindByID's candidates scans a table whole")
		}
	})

	t.Run("control: the statement before the id table answers the other session's file and scans the table", func(t *testing.T) {
		suffix := "_" + podSessionID + ".jsonl"
		var path string
		if err := conn.c.QueryRow(ctx, baseFindByID, utf8.RuneCountInString(suffix), suffix).Scan(&path); err != nil {
			t.Fatal(err)
		}
		t.Logf("control: the statement before the id table answers %s", path)
		if path != foreign {
			t.Errorf("the statement before the id table answers %s, want %s, the newer file of another session: the fixture shows nothing", path, foreign)
		}
		plan := explain(t, conn, baseFindByID, utf8.RuneCountInString(suffix), suffix)
		t.Logf("control: EXPLAIN of the statement before the id table:\n%s", strings.Join(plan, "\n"))
		if !slices.ContainsFunc(plan, func(line string) bool { return strings.Contains(line, "Seq Scan on omp_session_files") }) {
			t.Errorf("the plan of the statement before the id table does not scan omp_session_files whole")
		}
	})
}

// Each write keeps the file's id row and its blob references as Oh My Pi's store would: a write
// that sets the bytes from offset 0 (Import, Replace, an Append to an empty row) upserts the id its
// session header names, past a title slot, in lower case, or deletes the row where it names none;
// an Append past offset 0 leaves it. A reference is written for each blob the content names that
// the blob table holds, and none for one it lacks; a whole write (Import, Replace) drops the
// references the content no longer names, and an Append adds to them.
func TestEachWriteKeepsTheIDRowAndTheReferences(t *testing.T) {
	ctx := context.Background()
	conn := connectWithKeys(t, idTable, refTables)
	h1, h2, h3, absent := blobHash("one"), blobHash("two"), blobHash("three"), blobHash("absent")
	putBlobs(t, conn, h1, h2, h3)
	sorted := func(hashes ...string) []string { return slices.Sorted(slices.Values(hashes)) }
	keeps := func(t *testing.T, what, path, wantID string, wantRefs []string) {
		t.Helper()
		id, ok := idOf(t, conn, path)
		if wantID == "" && ok || wantID != "" && (!ok || id != wantID) {
			t.Errorf("after %s the id row of %s is %q (%t); want %q", what, path, id, ok, wantID)
		}
		if refs := refsOf(t, conn, path); !slices.Equal(refs, wantRefs) {
			t.Errorf("after %s the references of %s are %q; want %q", what, path, refs, wantRefs)
		}
	}

	path := podSessions + "/--keys--/2026-12-05T00-00-00-000Z_mixed.jsonl"
	content := titleSlot + header("Mixed-Case-ID") + imageLine(h1, absent) + imageLine(h1)
	if err := Replace(ctx, conn, path, Absent, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "a first whole write", path, "mixed-case-id", []string{h1})
	saved := int64(len(content))

	appended := header("another") + imageLine(h2)
	if err := Append(ctx, conn, path, saved, []byte(appended), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an append past offset 0", path, "mixed-case-id", sorted(h1, h2))
	saved += int64(len(appended))

	content = header("second") + imageLine(h3)
	if err := Replace(ctx, conn, path, saved, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "a whole write over it", path, "second", []string{h3})
	saved = int64(len(content))

	content = `{"type":"message"}` + "\n"
	if err := Replace(ctx, conn, path, saved, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "a whole write that names no session and no blob", path, "", nil)

	// Import replaces what an earlier file at its path left: an id row and a reference of a
	// session since deleted.
	imported := podSessions + "/--keys--/2026-12-05T00-01-00-000Z_imported.jsonl"
	for _, statement := range []string{
		"INSERT INTO omp_session_files_ids (path, session_id) VALUES ($1, 'stale')",
		"INSERT INTO omp_session_files_refs (path, sha256) VALUES ($1, '" + h1 + "')",
	} {
		if _, err := conn.c.Exec(ctx, statement, imported); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := Import(ctx, conn, imported, []byte(header("imported-id")+imageLine(h2, absent)), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an Import", imported, "imported-id", []string{h2})
	if found, ok, err := FindByID(ctx, conn, "imported-id"); err != nil || !ok || found != imported {
		t.Errorf("FindByID of the imported session = %q, %t, %v; want %s", found, ok, err, imported)
	}

	empty := podSessions + "/--keys--/2026-12-05T00-02-00-000Z_empty.jsonl"
	if err := Replace(ctx, conn, empty, Absent, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an empty whole write", empty, "", nil)
	if err := Append(ctx, conn, empty, 0, []byte(header("first-line")+imageLine(h1)), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an append at offset 0", empty, "first-line", []string{h1})

	t.Run("a database with no id table", func(t *testing.T) {
		conn := connectWithKeys(t, refTables)
		putBlobs(t, conn, h1)
		if err := Replace(ctx, conn, path, Absent, []byte(header("no-ids")+imageLine(h1)), time.Now()); err != nil {
			t.Fatal(err)
		}
		if refs := refsOf(t, conn, path); !slices.Equal(refs, []string{h1}) {
			t.Errorf("the references are %q; want %q", refs, []string{h1})
		}
	})

	t.Run("a database with no reference table", func(t *testing.T) {
		conn := connectWithKeys(t, idTable)
		if err := Replace(ctx, conn, path, Absent, []byte(header("no-refs")+imageLine(h1)), time.Now()); err != nil {
			t.Fatal(err)
		}
		if id, ok := idOf(t, conn, path); !ok || id != "no-refs" {
			t.Errorf("the id row is %q (%t); want no-refs", id, ok)
		}
	})
}

// A write's id row and references are written in the write's own transaction: where its COMMIT is
// refused, here by a deferred constraint trigger on the reference table that raises at COMMIT once
// the transaction wrote a reference, so the refusal itself shows that it did, the write leaves
// neither, nor its row or parts. Each of Import, Replace and an Append at offset 0, which writes an
// id row, is held to it. A refused COMMIT closes the client's connection, so the test reads the
// tables on a connection of its own.
func TestAWriteThatRollsBackLeavesNeitherTheIDRowNorTheReferences(t *testing.T) {
	ctx := context.Background()
	conn := connectWithKeys(t, idTable, refTables)
	raw, err := pgx.ConnectConfig(ctx, conn.c.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	inspect := &Conn{c: raw}
	t.Cleanup(func() { _ = inspect.Close(context.Background()) })
	h1 := blobHash("one")
	putBlobs(t, inspect, h1)
	empty := podSessions + "/--rollback--/2026-12-05T00-00-00-000Z_append.jsonl"
	if err := Replace(ctx, conn, empty, Absent, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	const refusal = "the test refuses this commit"
	for _, statement := range []string{
		"CREATE FUNCTION public.refuse_commit() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION '" + refusal + "'; END$$",
		"CREATE CONSTRAINT TRIGGER refuse_commit AFTER INSERT ON public.omp_session_files_refs " +
			"DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION public.refuse_commit()",
	} {
		if _, err := inspect.c.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	content := []byte(header("rolled-back") + imageLine(h1))
	for _, write := range []struct {
		name, path string
		run        func(path string) error
		row        bool
	}{
		{"Import", podSessions + "/--rollback--/2026-12-05T00-00-00-000Z_import.jsonl", func(path string) error {
			_, err := Import(ctx, conn, path, content, time.Now())
			return err
		}, false},
		{"Replace", podSessions + "/--rollback--/2026-12-05T00-00-00-000Z_replace.jsonl", func(path string) error {
			return Replace(ctx, conn, path, Absent, content, time.Now())
		}, false},
		{"an Append at offset 0", empty, func(path string) error { return Append(ctx, conn, path, 0, content, time.Now()) }, true},
	} {
		t.Run(write.name, func(t *testing.T) {
			if err := write.run(write.path); err == nil || !strings.Contains(err.Error(), refusal) {
				t.Fatalf("%s whose COMMIT the trigger refused = %v; want it refused naming %q", write.name, err, refusal)
			}
			if id, ok := idOf(t, inspect, write.path); ok {
				t.Errorf("%s that rolled back left the id row %q", write.name, id)
			}
			if refs := refsOf(t, inspect, write.path); len(refs) > 0 {
				t.Errorf("%s that rolled back left the references %q", write.name, refs)
			}
			if read, found, err := Read(ctx, conn, write.path); err != nil || found != write.row || len(read) != 0 {
				t.Errorf("%s that rolled back left %q (row %t, %v); want %s", write.name, read, found, err,
					map[bool]string{true: "the empty row it found", false: "no row"}[write.row])
			}
		})
	}
}
