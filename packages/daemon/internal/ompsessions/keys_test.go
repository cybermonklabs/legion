package ompsessions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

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

func grantKeyTables(role string) string {
	return "GRANT SELECT, INSERT, UPDATE, DELETE ON public.omp_session_files_ids, public.omp_session_files_refs, public.omp_session_files_blobs TO " + role
}

func connectWithKeys(t *testing.T, statements ...[]string) (*Conn, *pgx.Conn) {
	t.Helper()
	conn, dsn := connectWithTables(t)
	fixture := connectFor(t, dsn)
	for _, statement := range slices.Concat(statements...) {
		if _, err := fixture.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return conn, fixture
}

func idOf(t *testing.T, fixture *pgx.Conn, path string) (string, bool) {
	t.Helper()
	rows, err := fixture.Query(context.Background(), "SELECT session_id FROM public.omp_session_files_ids WHERE path = $1", path)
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

func refsOf(t *testing.T, fixture *pgx.Conn, path string) []string {
	t.Helper()
	rows, err := fixture.Query(context.Background(), "SELECT sha256 FROM public.omp_session_files_refs WHERE path = $1 ORDER BY sha256 COLLATE \"C\"", path)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := column(rows)
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

func blobHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func putBlobs(t *testing.T, fixture *pgx.Conn, hashes ...string) {
	t.Helper()
	for _, hash := range hashes {
		if _, err := fixture.Exec(context.Background(), "INSERT INTO public.omp_session_files_blobs (sha256, content, byte_len, mime_type, created_ms) "+
			"VALUES ($1, '\\x00'::bytea, 1, 'image/png', 0)", hash); err != nil {
			t.Fatal(err)
		}
	}
}

func imageLine(hashes ...string) string {
	var images []string
	for _, hash := range hashes {
		images = append(images, `{"type":"image","data":"blob:sha256:`+hash+`","mimeType":"image/png"}`)
	}
	return `{"type":"message","message":{"role":"user","content":[` + strings.Join(images, ",") + `]}}` + "\n"
}

const titleSlot = `{"type":"title","v":1,"title":"Legion tester · INFRA-7923","source":"auto","updatedAt":"2026-12-05T00:00:00.000Z","pad":"   "}` + "\n"

func TestTheHeaderIDIsTheStoresRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, head, want string
		ok               bool
	}{
		{"a header", header("Abc-1"), "abc-1", true},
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
		{"an id with capitals outside ASCII", header("ÀBC-\u212A"), "Àbc-\u212A", true},
		{"an id whose capitals are ASCII but one", header("É-ID"), "É-id", true},
		{"an id of 255 units", header(strings.Repeat("a", 253) + "😀"), strings.Repeat("a", 253) + "😀", true},
		{"an id of 256 units", header(strings.Repeat("a", 254) + "😀"), "", false},
		{"an id of 300 characters", header(strings.Repeat("a", 300)), "", false},
		{"an empty id", header(""), "", false},
		{"an id with U+0000", header(`a\u0000b`), "", false},
		{"an id with a lone high surrogate", header(`a\ud800b`), "", false},
		{"an id with a lone low surrogate", header(`a\uDC00`), "", false},
		{"an id with its surrogates the wrong way round", header(`\udc00\ud800`), "", false},
		{"an id with a pair of surrogates", header(`a\ud83d\uDE00`), "a😀", true},
		{"an id with U+FFFD", header("a\uFFFD" + `\ufffd`), "a\uFFFD\uFFFD", true},
		{"an id with an escaped backslash before a u", header(`a\\ud800`), `a\ud800`, true},
		{"no JSON", "not json\n", "", false},
	} {
		if id, ok := headerID([]byte(row.head)); id != row.want || ok != row.ok {
			t.Errorf("%s: headerID = %q, %t; want %q, %t", row.name, id, ok, row.want, row.ok)
		}
	}
}

func explain(t *testing.T, fixture *pgx.Conn, statement string, arguments ...any) []string {
	t.Helper()
	rows, err := fixture.Query(context.Background(), "EXPLAIN (COSTS OFF) "+statement, arguments...)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := column(rows)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestFindByIDReadsTheIDTableByItsIndexAndEachCandidatesHeader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, fixture := connectWithKeys(t, idTable, refTables)
	if _, err := fixture.Exec(ctx, "INSERT INTO omp_session_files (path, content, mtime_ms, byte_len) "+
		"SELECT $1::text || '/--other-' || (g % 40) || '--/2026-11-19T22-12-27-829Z_' || md5(g::text) || '.jsonl', c, $2::bigint + g, octet_length(c) "+
		"FROM generate_series(1, 4000) g, LATERAL (SELECT '{\"type\":\"session\",\"version\":3,\"id\":\"' || md5(g::text) || '\"}' || E'\\n' AS c) s",
		podSessions, podSessionWritten); err != nil {
		t.Fatalf("seed the other sessions: %v", err)
	}
	if _, err := fixture.Exec(ctx, "INSERT INTO omp_session_files_ids (path, session_id) "+
		"SELECT path, (split_part(content, E'\\n', 1)::json)->>'id' FROM omp_session_files"); err != nil {
		t.Fatalf("seed the other sessions' id rows: %v", err)
	}
	finds := func(t *testing.T, id, want string) {
		t.Helper()
		if path, found, unlisted, err := FindByID(ctx, conn, id); err != nil || !found || unlisted || path != want {
			t.Errorf("FindByID(%q) = %q, %t, unlisted %t, %v; want %s through its id row", id, path, found, unlisted, err, want)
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

	foreign := named("state-workspaces-cybermonklabs-legion-infra-4108", "23-12-27-829")
	other := podSessionID[:30] + "28aa01"
	if err := Replace(ctx, conn, foreign, Absent, []byte(header(other)), at(3)); err != nil {
		t.Fatal(err)
	}
	if id, ok := idOf(t, fixture, foreign); !ok || id != other {
		t.Fatalf("Replace of a file whose header names %s left the id row %q, %t; want %s", other, id, ok, other)
	}
	for _, statement := range []string{
		"UPDATE omp_session_files_ids SET session_id = $1 WHERE path = $2",
		"INSERT INTO omp_session_files_ids (path, session_id) VALUES ($2 || '.gone', $1)",
	} {
		if _, err := fixture.Exec(ctx, statement, podSessionID, foreign); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := fixture.Exec(ctx, "ANALYZE omp_session_files, omp_session_files_ids"); err != nil {
		t.Fatal(err)
	}

	t.Run("the newest file whose header names the id, passing over another session's", func(t *testing.T) {
		finds(t, podSessionID, tieA)
		finds(t, strings.ToUpper(podSessionID), tieA)
	})

	t.Run("the id table is read through its index", func(t *testing.T) {
		plan := explain(t, fixture, byIDTable, podSessionID)
		t.Logf("EXPLAIN of FindByID's candidates:\n%s", strings.Join(plan, "\n"))
		if !slices.ContainsFunc(plan, func(line string) bool {
			return strings.Contains(line, "Index") && strings.Contains(line, "omp_session_files_sid")
		}) {
			t.Errorf("the plan of FindByID's candidates reads no index omp_session_files_sid")
		}
		if slices.ContainsFunc(plan, func(line string) bool { return strings.Contains(line, "Seq Scan") }) {
			t.Errorf("the plan of FindByID's candidates scans a table whole")
		}
		trace := &tracer{}
		traced := tracedConn(t, fixture.Config().ConnString(), trace)
		trace.take()
		if path, found, unlisted, err := FindByID(ctx, traced, podSessionID); err != nil || !found || unlisted || path != tieA {
			t.Errorf("FindByID(%q) = %q, %t, unlisted %t, %v; want %s", podSessionID, path, found, unlisted, err, tieA)
		}
		sent, _ := trace.take()
		if sentCount(sent, byIDTable) != 1 || sentCount(sent, byName) != 0 {
			t.Errorf("FindByID of a session the id table leads to sent %q; want one read of the table and no read by name", texts(sent))
		}
	})

	t.Run("control: the statement before the id table answers the other session's file and scans the table", func(t *testing.T) {
		const before = byName + " LIMIT 1"
		suffix := "_" + podSessionID + ".jsonl"
		var newest storedFile
		if err := fixture.QueryRow(ctx, before, len(suffix), suffix).Scan(&newest.Path, &newest.MtimeMS); err != nil {
			t.Fatal(err)
		}
		if newest.Path != foreign {
			t.Errorf("the statement before the id table answers %s, want %s, the newer file of another session: the fixture shows nothing", newest.Path, foreign)
		}
		if plan := explain(t, fixture, before, len(suffix), suffix); !slices.ContainsFunc(plan, func(line string) bool { return strings.Contains(line, "Seq Scan on omp_session_files") }) {
			t.Errorf("the plan of the statement before the id table does not scan omp_session_files whole:\n%s", strings.Join(plan, "\n"))
		}
	})

	t.Run("a file named for the id that has no row in the id table is found by its name", func(t *testing.T) {
		id := podSessionID[:30] + "28aa02"
		want := podFolder + "/2026-11-19T22-15-27-829Z_" + id + ".jsonl"
		putSession(t, fixture, want, id, podSessionWritten)
		if path, found, unlisted, err := FindByID(ctx, conn, id); err != nil || !found || !unlisted || path != want {
			t.Errorf("FindByID(%q) = %q, %t, unlisted %t, %v; want %s, found by its name", id, path, found, unlisted, err, want)
		}
	})
}

type loggedCopy struct {
	Path    string `json:"path"`
	MtimeMS int64  `json:"mtime_ms"`
}

type copiesLine struct {
	Level       string       `json:"level"`
	Session     string       `json:"session"`
	SessionFile string       `json:"sessionFile"`
	Copies      []loggedCopy `json:"copies"`
	Error       string       `json:"error"`
}

func linesLoggedBy(t *testing.T, call func()) []copiesLine {
	t.Helper()
	var written bytes.Buffer
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	defer func() {
		slog.SetDefault(previous)
		log.SetOutput(output)
		log.SetFlags(flags)
	}()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&written, nil)))
	call()
	var lines []copiesLine
	for text := range strings.Lines(written.String()) {
		var line copiesLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("the log line %q: %v", text, err)
		}
		lines = append(lines, line)
	}
	return lines
}

//nolint:paralleltest // it swaps the process's default logger (slog.SetDefault), to which a test beside it would write.
func TestFindByIDLogsEachFileThatNamesTheSessionWhereTheIDTableListsSeveral(t *testing.T) {
	ctx := context.Background()
	_, fixture := connectWithKeys(t, idTable)
	trace := &tracer{}
	conn := tracedConn(t, fixture.Config().ConnString(), trace)
	file := func(folder, id string) string {
		return podSessions + "/--" + folder + "--/2026-11-19T22-12-27-829Z_" + id + ".jsonl"
	}
	list := func(t *testing.T, id, path, headerID string, mtimeMs int64) {
		t.Helper()
		putSession(t, fixture, path, headerID, mtimeMs)
		if _, err := fixture.Exec(ctx, "INSERT INTO public.omp_session_files_ids (path, session_id) VALUES ($1, $2)", path, id); err != nil {
			t.Fatal(err)
		}
	}
	threeCopies := func(t *testing.T, id string) []loggedCopy {
		t.Helper()
		copies := []loggedCopy{
			{file("newest", id), podSessionWritten + 2}, {file("second", id), podSessionWritten + 1}, {file("oldest", id), podSessionWritten},
		}
		for _, stored := range copies {
			list(t, id, stored.Path, id, stored.MtimeMS)
		}
		return copies
	}
	atHeaderRead := func(t *testing.T, n int, act func(conn *pgx.Conn)) {
		t.Helper()
		read := 0
		trace.hook(func(conn *pgx.Conn, sql string) {
			if sql != headOf {
				return
			}
			if read++; read == n {
				act(conn)
			}
		})
		t.Cleanup(func() { trace.hook(nil) })
	}
	logs := func(t *testing.T, ctx context.Context, id, want string) []copiesLine {
		t.Helper()
		return linesLoggedBy(t, func() {
			if path, found, unlisted, err := FindByID(ctx, conn, id); err != nil || !found || unlisted || path != want {
				t.Errorf("FindByID(%q) = %q, %t, unlisted %t, %v; want %s through its id row", id, path, found, unlisted, err, want)
			}
		})
	}

	t.Run("several files name the session, two of them written at one time, beside other sessions' files", func(t *testing.T) {
		const id = "copied"
		tieA, tieB, oldest := file("tie-a", id), file("tie-b", id), file("oldest", id)
		list(t, id, file("newer-foreign", id), "another", podSessionWritten+3)
		list(t, id, tieB, id, podSessionWritten+2)
		list(t, id, tieA, id, podSessionWritten+2)
		list(t, id, file("older-foreign", id), "another", podSessionWritten+1)
		list(t, id, oldest, id, podSessionWritten)
		want := []copiesLine{{Level: "WARN", Session: id, SessionFile: tieA, Copies: []loggedCopy{
			{tieA, podSessionWritten + 2}, {tieB, podSessionWritten + 2}, {oldest, podSessionWritten},
		}}}
		if got := logs(t, ctx, id, tieA); !reflect.DeepEqual(got, want) {
			t.Errorf("FindByID logged %+v; want one line of the three files that name the session: %+v", got, want)
		}
	})

	t.Run("one file names the session, beside other sessions' files", func(t *testing.T) {
		const id = "single"
		list(t, id, file("newer-foreign", id), "another", podSessionWritten+2)
		list(t, id, file("right", id), id, podSessionWritten+1)
		list(t, id, file("older-foreign", id), "another", podSessionWritten)
		if got := logs(t, ctx, id, file("right", id)); len(got) != 0 {
			t.Errorf("FindByID logged %+v; want no line where one file names the session", got)
		}
	})

	t.Run("the connection ends between the headers", func(t *testing.T) {
		const id = "reconnected"
		copies := threeCopies(t, id)
		atHeaderRead(t, 3, func(conn *pgx.Conn) { endBackend(t, fixture, conn.PgConn().PID()) })
		want := []copiesLine{{Level: "WARN", Session: id, SessionFile: copies[0].Path, Copies: copies}}
		if got := logs(t, ctx, id, copies[0].Path); !reflect.DeepEqual(got, want) {
			t.Errorf("FindByID logged %+v; want one line that holds each file once: %+v", got, want)
		}
	})

	t.Run("a header after the picked file's cannot be read", func(t *testing.T) {
		const id = "unreadable"
		copies := threeCopies(t, id)
		cut, cancel := context.WithCancel(ctx)
		defer cancel()
		atHeaderRead(t, 3, func(*pgx.Conn) { cancel() })
		got := logs(t, cut, id, copies[0].Path)
		if len(got) != 1 || !strings.Contains(got[0].Error, copies[2].Path) {
			t.Fatalf("FindByID logged %+v; want one line whose error names %s", got, copies[2].Path)
		}
		got[0].Error = ""
		if want := (copiesLine{Level: "WARN", Session: id, SessionFile: copies[0].Path, Copies: copies[:2]}); !reflect.DeepEqual(got[0], want) {
			t.Errorf("FindByID logged %+v; want the picked file and the files read before the failure: %+v", got[0], want)
		}
	})

	t.Run("a slow later header does not spend the caller's remaining deadline", func(t *testing.T) {
		const id = "slow-diagnostic"
		copies := threeCopies(t, id)
		caller, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		atHeaderRead(t, 2, func(*pgx.Conn) {
			lock, err := fixture.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
			if _, err := lock.Exec(ctx, "LOCK TABLE public.omp_session_files IN ACCESS EXCLUSIVE MODE"); err != nil {
				t.Fatal(err)
			}
		})
		got := logs(t, caller, id, copies[0].Path)
		if caller.Err() != nil {
			t.Errorf("the diagnostic spent the caller's remaining deadline: %v", caller.Err())
		}
		if len(got) != 1 || !strings.Contains(got[0].Error, copies[1].Path) ||
			!strings.Contains(got[0].Error, context.DeadlineExceeded.Error()) {
			t.Fatalf("FindByID logged %+v; want the later header's deadline exceeded", got)
		}
		got[0].Error = ""
		if want := (copiesLine{Level: "WARN", Session: id, SessionFile: copies[0].Path, Copies: copies[:1]}); !reflect.DeepEqual(got[0], want) {
			t.Errorf("FindByID logged %+v; want the picked file without a changed answer: %+v", got[0], want)
		}
	})

	t.Run("the text log of a pod quotes each path and names its file time", func(t *testing.T) {
		const id = "printed"
		copies := []loggedCopy{{file("two words", id), podSessionWritten + 1}, {file("older", id), podSessionWritten}}
		for _, stored := range copies {
			list(t, id, stored.Path, id, stored.MtimeMS)
		}
		var written bytes.Buffer
		output, flags := log.Writer(), log.Flags()
		defer func() {
			log.SetOutput(output)
			log.SetFlags(flags)
		}()
		log.SetOutput(&written)
		if path, found, _, err := FindByID(ctx, conn, id); err != nil || !found || path != copies[0].Path {
			t.Errorf("FindByID(%q) = %q, %t, %v; want %s", id, path, found, err, copies[0].Path)
		}
		for _, stored := range copies {
			if want := strconv.Quote("{path:" + strconv.Quote(stored.Path) + " mtime_ms:" + strconv.FormatInt(stored.MtimeMS, 10) + "}"); !strings.Contains(written.String(), want[1:len(want)-1]) {
				t.Errorf("the default logger wrote %s; want it to hold %s", written.String(), want)
			}
		}
	})
}

func TestFindByIDReadsByNameWhereTheIDTableLeadsToNoFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, fixture := connectWithKeys(t, idTable)
	trace := &tracer{}
	conn := tracedConn(t, fixture.Config().ConnString(), trace)
	file := func(folder, id string) string {
		return podSessions + "/--" + folder + "--/2026-11-19T22-12-27-829Z_" + id + ".jsonl"
	}
	list := func(t *testing.T, path, id string) {
		t.Helper()
		if _, err := fixture.Exec(ctx, "INSERT INTO public.omp_session_files_ids (path, session_id) VALUES ($1, $2)", path, id); err != nil {
			t.Fatal(err)
		}
	}
	findsByName := func(t *testing.T, id, want string) {
		t.Helper()
		if path, found, unlisted, err := FindByID(ctx, conn, id); err != nil || !found || !unlisted || path != want {
			t.Errorf("FindByID(%q) = %q, %t, unlisted %t, %v; want %s, found by its name", id, path, found, unlisted, err, want)
		}
	}
	findsNone := func(t *testing.T, id string) {
		t.Helper()
		if path, found, unlisted, err := FindByID(ctx, conn, id); err != nil || found || unlisted || path != "" {
			t.Errorf("FindByID(%q) = %q, %t, unlisted %t, %v; want no session and no error", id, path, found, unlisted, err)
		}
	}

	t.Run("the table names only a file whose header names another session", func(t *testing.T) {
		foreign, right := file("foreign", "misled"), file("right", "misled")
		putSession(t, fixture, foreign, "another", podSessionWritten+1)
		putSession(t, fixture, right, "misled", podSessionWritten)
		list(t, foreign, "misled")
		findsByName(t, "misled", right)
	})

	t.Run("an id row whose path is gone, and the file under another path", func(t *testing.T) {
		list(t, file("gone", "left-behind"), "left-behind")
		putSession(t, fixture, file("here", "left-behind"), "left-behind", podSessionWritten)
		findsByName(t, "left-behind", file("here", "left-behind"))
	})

	t.Run("a file that moves after the table named it and before its header is read", func(t *testing.T) {
		from, to := file("from", "moving"), file("to", "moving")
		putSession(t, fixture, from, "moving", podSessionWritten)
		list(t, from, "moving")
		moved := false
		trace.hook(func(_ *pgx.Conn, sql string) {
			if moved || sql != headOf {
				return
			}
			moved = true
			for _, table := range []string{"public.omp_session_files", "public.omp_session_files_ids"} {
				if _, err := fixture.Exec(ctx, "UPDATE "+table+" SET path = $1 WHERE path = $2", to, from); err != nil {
					t.Errorf("move the file in %s: %v", table, err)
				}
			}
		})
		defer trace.hook(nil)
		findsByName(t, "moving", to)
		if !moved {
			t.Error("FindByID read no header of a file the table named, so the file moved nowhere")
		}
	})

	t.Run("a key that is no absolute path of a .jsonl file is passed over", func(t *testing.T) {
		for _, path := range []string{"sessions/2026-11-19T22-12-27-829Z_misplaced.jsonl", podFolder + "/misplaced", podFolder + "/.jsonl", podSessionID} {
			putSession(t, fixture, path, "misplaced", podSessionWritten)
			list(t, path, "misplaced")
		}
		findsNone(t, "misplaced")
	})

	t.Run("no file at all", func(t *testing.T) {
		list(t, file("gone", "no-file"), "no-file")
		findsNone(t, "no-file")
		findsNone(t, "never-stored")
	})
}

func TestFindByIDReadsTheHeaderFromTheRowAloneWhereThereIsNoPartsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, store := range []struct {
		name     string
		made     []string
		unlisted bool
	}{
		{"a store with omp_session_files only", nil, false},
		{"a store with an id table that has no row of the file", idTable, true},
	} {
		t.Run(store.name, func(t *testing.T) {
			conn, fixture := connectWithKeys(t, store.made)
			putSession(t, fixture, podSessionFile, podSessionID, podSessionWritten)
			if _, err := fixture.Exec(ctx, "DROP TABLE public.omp_session_files_parts"); err != nil {
				t.Fatal(err)
			}
			if path, found, unlisted, err := FindByID(ctx, conn, podSessionID); err != nil || !found || unlisted != store.unlisted || path != podSessionFile {
				t.Errorf("FindByID = %q, %t, unlisted %t, %v; want %s, unlisted %t", path, found, unlisted, err, podSessionFile, store.unlisted)
			}
			if d, found, err := DescribeHead(ctx, conn, podSessionFile); err != nil || !found || d.ID != podSessionID {
				t.Errorf("DescribeHead = %+v, %t, %v; want the session %s", d, found, err, podSessionID)
			}
		})
	}

	t.Run("a parts table that goes before the header is read is an error, not a session that is gone", func(t *testing.T) {
		_, fixture := connectWithKeys(t, idTable)
		putSession(t, fixture, podSessionFile, podSessionID, podSessionWritten)
		trace := &tracer{}
		conn := tracedConn(t, fixture.Config().ConnString(), trace)
		trace.hook(func(_ *pgx.Conn, sql string) {
			if sql == headOf {
				if _, err := fixture.Exec(ctx, "DROP TABLE IF EXISTS public.omp_session_files_parts"); err != nil {
					t.Error(err)
				}
			}
		})
		defer trace.hook(nil)
		if path, found, _, err := FindByID(ctx, conn, podSessionID); err == nil || found {
			t.Errorf("FindByID = %q, %t, %v; want an error", path, found, err)
		}
	})
}

func TestTheHeadIsReadAcrossTheRowAndItsPartsAndNoFurtherThanItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, fixture := connectWithKeys(t)
	store := func(t *testing.T, id string, pieces ...string) string {
		t.Helper()
		path := podFolder + "/2026-11-19T22-12-27-829Z_" + id + ".jsonl"
		if _, err := fixture.Exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, $3, $4)",
			path, pieces[0], podSessionWritten, len(strings.Join(pieces, ""))); err != nil {
			t.Fatal(err)
		}
		offset := len(pieces[0])
		for _, piece := range pieces[1:] {
			if _, err := fixture.Exec(ctx, "INSERT INTO public.omp_session_files_parts (path, start_offset, content) VALUES ($1, $2, $3)",
				path, offset, piece); err != nil {
				t.Fatal(err)
			}
			offset += len(piece)
		}
		return path
	}

	t.Run("a header that starts in the row and ends in a part", func(t *testing.T) {
		line := header("split")
		path := store(t, "split", line[:20], line[20:30], line[30:], strings.Repeat("x", 2*headBytes), "past the bound", "further past it")
		if got, found, _, err := FindByID(ctx, conn, "split"); err != nil || !found || got != path {
			t.Errorf("FindByID = %q, %t, %v; want %s", got, found, err, path)
		}
		rows, err := fixture.Query(ctx, headOf, path, headBytes)
		if err != nil {
			t.Fatal(err)
		}
		pieces, err := column(rows)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{line[:20], line[20:30], line[30:], strings.Repeat("x", headBytes)}; !slices.Equal(pieces, want) {
			t.Errorf("the read of the head took %d pieces of %d bytes; want the %d that start before byte %d, each cut to it",
				len(pieces), len(strings.Join(pieces, "")), len(want), headBytes)
		}
	})

	t.Run("a header that ends past the bound in bytes and before it in characters", func(t *testing.T) {
		slot := strings.Replace(titleSlot, `"pad":"   "`, `"pad":"`+strings.Repeat("é", headBytes/2)+`"`, 1)
		store(t, "late", slot[:len(titleSlot)/2], slot[len(titleSlot)/2:]+header("late"))
		if got, found, _, err := FindByID(ctx, conn, "late"); err != nil || found {
			t.Errorf("FindByID = %q, %t, %v; want no session: its header ends past byte %d", got, found, err, headBytes)
		}
	})
}

func TestEachWriteKeepsTheIDRowAndTheReferences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, fixture := connectWithKeys(t, idTable, refTables)
	h1, h2, h3, deleted := blobHash("one"), blobHash("two"), blobHash("three"), blobHash("deleted")
	absent, dropped := blobHash("absent"), blobHash("dropped")
	putBlobs(t, fixture, h1, h2, h3, deleted)
	sorted := func(hashes ...string) []string { return slices.Sorted(slices.Values(hashes)) }
	keeps := func(t *testing.T, what, path, wantID string, wantRefs []string) {
		t.Helper()
		id, ok := idOf(t, fixture, path)
		if wantID == "" && ok || wantID != "" && (!ok || id != wantID) {
			t.Errorf("after %s the id row of %s is %q (%t); want %q", what, path, id, ok, wantID)
		}
		if refs := refsOf(t, fixture, path); !slices.Equal(refs, wantRefs) {
			t.Errorf("after %s the references of %s are %q; want %q", what, path, refs, wantRefs)
		}
	}

	path := podSessions + "/--keys--/2026-12-05T00-00-00-000Z_mixed.jsonl"
	content := titleSlot + header("Mixed-Case-ID") + imageLine(h1, absent) + imageLine(h1)
	if err := Replace(ctx, conn, path, Absent, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "a first whole write", path, "mixed-case-id", sorted(h1, absent))
	saved := int64(len(content))

	appended := header("another") + imageLine(h2, deleted, dropped)
	if err := Append(ctx, conn, path, saved, []byte(appended), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an append past offset 0", path, "mixed-case-id", sorted(h1, absent, h2, deleted, dropped))
	saved += int64(len(appended))

	if _, err := fixture.Exec(ctx, "DELETE FROM public.omp_session_files_blobs WHERE sha256 = $1", deleted); err != nil {
		t.Fatal(err)
	}

	content = header("second") + imageLine(absent, deleted, h3)
	if err := Replace(ctx, conn, path, saved, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "a whole write over it that still names a blob deleted since", path, "second", sorted(absent, deleted, h3))
	saved = int64(len(content))

	content = `{"type":"message"}` + "\n"
	if err := Replace(ctx, conn, path, saved, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "a whole write that names no session and no blob", path, "", nil)

	imported := podSessions + "/--keys--/2026-12-05T00-01-00-000Z_imported.jsonl"
	for _, statement := range []string{
		"INSERT INTO omp_session_files_ids (path, session_id) VALUES ($1, 'stale')",
		"INSERT INTO omp_session_files_refs (path, sha256) VALUES ($1, '" + h1 + "')",
	} {
		if _, err := fixture.Exec(ctx, statement, imported); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := Import(ctx, conn, imported, []byte(header("imported-id")+imageLine(h2, absent)), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an Import", imported, "imported-id", sorted(h2, absent))
	if path, found, unlisted, err := FindByID(ctx, conn, "imported-id"); err != nil || !found || unlisted || path != imported {
		t.Errorf("FindByID of the imported session = %q, %t, unlisted %t, %v; want %s through its id row", path, found, unlisted, err, imported)
	}

	empty := podSessions + "/--keys--/2026-12-05T00-02-00-000Z_empty.jsonl"
	if err := Replace(ctx, conn, empty, Absent, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an empty whole write", empty, "", nil)
	if err := Append(ctx, conn, empty, 0, []byte(header("first-line")+imageLine(h1, absent)), time.Now()); err != nil {
		t.Fatal(err)
	}
	keeps(t, "an append at offset 0", empty, "first-line", sorted(h1, absent))

	for i, written := range []struct {
		what   string
		pieces []string
		want   string
	}{
		{"a title slot, then the header", []string{titleSlot, header("After-A-Slot")}, "after-a-slot"},
		{"a header line cut across three writes", []string{`{"type":"session",`, `"version":3,`, `"id":"in-three"}` + "\n"}, "in-three"},
		{"a title slot, then a cut header line", []string{titleSlot + `{"type":"session",`, `"id":"cut-after-a-slot"}` + "\n"}, "cut-after-a-slot"},
		{"a header line that no write completes", []string{`{"type":"session",`, `"id":"incomplete"}`}, ""},
		{"another record, then a header", []string{`{"type":"message"}` + "\n", header("second-line")}, ""},
		{"a header, then another one", []string{header("first-one"), header("second-one")}, "first-one"},
		{"a header line that ends past the bound", []string{`{"type":"session","pad":"` + strings.Repeat("x", headBytes-40), `","id":"past-the-bound"}` + "\n"}, ""},
	} {
		path := podSessions + "/--keys--/2026-12-05T00-04-00-000Z_append-" + strconv.Itoa(i) + ".jsonl"
		if err := Replace(ctx, conn, path, Absent, []byte(written.pieces[0]), time.Now()); err != nil {
			t.Fatalf("%s: %v", written.what, err)
		}
		saved := int64(len(written.pieces[0]))
		for _, piece := range written.pieces[1:] {
			if err := Append(ctx, conn, path, saved, []byte(piece), time.Now()); err != nil {
				t.Fatalf("%s: %v", written.what, err)
			}
			saved += int64(len(piece))
		}
		keeps(t, written.what, path, written.want, nil)
	}

	t.Run("an append reads the stored head only where fewer than two lines are before it", func(t *testing.T) {
		trace := &tracer{}
		traced := tracedConn(t, fixture.Config().ConnString(), trace)
		path := podSessions + "/--keys--/2026-12-05T00-05-00-000Z_reads.jsonl"
		saved := int64(0)
		for _, piece := range []struct {
			what, content string
			counts, heads int
		}{
			{"the first bytes", titleSlot, 0, 0},
			{"the second line", header("counted"), 1, 1},
			{"a line after two others", strings.Repeat("x", headBytes) + "\n", 1, 0},
			{"a line past the bound", "{}\n", 0, 0},
		} {
			trace.take()
			var err error
			if saved == 0 {
				err = Replace(ctx, traced, path, Absent, []byte(piece.content), time.Now())
			} else {
				err = Append(ctx, traced, path, saved, []byte(piece.content), time.Now())
			}
			if err != nil {
				t.Fatalf("write %s: %v", piece.what, err)
			}
			saved += int64(len(piece.content))
			sent, _ := trace.take()
			if counts, heads := sentCount(sent, newlinesBefore), sentCount(sent, headOf); counts != piece.counts || heads != piece.heads {
				t.Errorf("the write of %s counted the lines before it %d times and read the head %d times; want %d and %d",
					piece.what, counts, heads, piece.counts, piece.heads)
			}
		}
		keeps(t, "the four writes", path, "counted", nil)
	})

	t.Run("a write locks each stored blob that the session names or named before", func(t *testing.T) {
		trace := &tracer{}
		traced := tracedConn(t, fixture.Config().ConnString(), trace)
		path := podSessions + "/--keys--/2026-12-05T00-06-00-000Z_locks.jsonl"
		content := header("locks") + imageLine(h1)
		if err := Replace(ctx, traced, path, Absent, []byte(content), time.Now()); err != nil {
			t.Fatal(err)
		}
		var unlocked []string
		trace.hook(func(_ *pgx.Conn, sql string) {
			if !strings.HasPrefix(sql, "INSERT INTO public.omp_session_files_refs") {
				return
			}
			rows, err := fixture.Query(ctx, "SELECT sha256 FROM public.omp_session_files_blobs FOR UPDATE SKIP LOCKED")
			if err != nil {
				t.Error(err)
				return
			}
			if unlocked, err = column(rows); err != nil {
				t.Error(err)
			}
		})
		defer trace.hook(nil)
		if err := Replace(ctx, traced, path, int64(len(content)), []byte(header("locks")+imageLine(h2, absent)), time.Now()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(unlocked, []string{h3}) {
			t.Errorf("as the write that names %s in place of %s adds its references, another transaction can lock the blobs %q; want only %q", h2, h1, unlocked, h3)
		}
	})

	for i, unkeyed := range []struct{ what, id string }{
		{"an empty id", ""}, {"an id with U+0000", `a\u0000b`}, {"an id with a lone surrogate", `a\ud800b`}, {"an id of 256 units", strings.Repeat("a", 256)},
	} {
		content := []byte(header(unkeyed.id) + imageLine(h1))
		path := podSessions + "/--keys--/2026-12-05T00-03-00-000Z_unkeyed-" + strconv.Itoa(i)
		if err := Replace(ctx, conn, path+".jsonl", Absent, content, time.Now()); err != nil {
			t.Errorf("Replace with a header that names %s = %v; want it stored", unkeyed.what, err)
		}
		keeps(t, "Replace with a header that names "+unkeyed.what, path+".jsonl", "", []string{h1})
		if _, err := Import(ctx, conn, path+"-imported.jsonl", content, time.Now()); err != nil {
			t.Errorf("Import of a file whose header names %s = %v; want it copied", unkeyed.what, err)
		}
		keeps(t, "Import of a file whose header names "+unkeyed.what, path+"-imported.jsonl", "", []string{h1})
	}

	t.Run("a database with no id table", func(t *testing.T) {
		conn, fixture := connectWithKeys(t, refTables)
		putBlobs(t, fixture, h1)
		if err := Replace(ctx, conn, path, Absent, []byte(header("no-ids")+imageLine(h1)), time.Now()); err != nil {
			t.Fatal(err)
		}
		if refs := refsOf(t, fixture, path); !slices.Equal(refs, []string{h1}) {
			t.Errorf("the references are %q; want %q", refs, []string{h1})
		}
	})

	t.Run("a database with no reference table", func(t *testing.T) {
		conn, fixture := connectWithKeys(t, idTable)
		if err := Replace(ctx, conn, path, Absent, []byte(header("no-refs")+imageLine(h1)), time.Now()); err != nil {
			t.Fatal(err)
		}
		if id, ok := idOf(t, fixture, path); !ok || id != "no-refs" {
			t.Errorf("the id row is %q (%t); want no-refs", id, ok)
		}
	})
}

func TestAWriteThatRollsBackLeavesNeitherTheIDRowNorTheReferences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, inspect := connectWithKeys(t, idTable, refTables)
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
		if _, err := inspect.Exec(ctx, statement); err != nil {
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
