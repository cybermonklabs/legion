// Package ompsessions is Oh My Pi's SQL session table as Legion uses it, and the settled
// runtime.kubernetes.session_store the daemon reads it under (store.go: the union, the file name
// DSNFileVariable points at, libpq's own name for a unix socket, and the two URL spellings of one
// unix-socket endpoint). The table is Oh My Pi's own (sql-session-storage.ts at
// the release .omp-pin names): it creates and migrates omp_session_files and
// omp_session_files_parts, the lease table omp_session_leases, the blob and reference tables
// omp_session_files_blobs and omp_session_files_refs, and the id table omp_session_files_ids,
// where its login may make it, when it starts, keys a session by the path
// its file would have had (the
// session file a claim records), and reads a session as the row's content followed by its parts in
// offset order. Legion reads it to hold a resume to a session the table holds (Written, the role
// launcher's check) and to find the file of a session named by its id alone (FindByID, the same
// launcher's lookup), seeds it once from the files sessions were kept in before (Import,
// `legion sessions import`), and keeps a Claude Code session's files in it as Oh My Pi's own writes
// would (Append and Replace, the role launcher's, which no Oh My Pi runs beside).
//
// Titles, Describe and DescribeFile read session metadata from the table, content and files.
//
// Every statement runs in a transaction that one version-selected message opens and pins
// (open.go), which sets back for the transaction each setting of LeftSettings that another client
// could have left on a pooled server connection, and names each statement legion-session-client in
// the server's log (inTransaction). A transaction whose server connection the client cannot repair,
// one that refused the opening, answered a statement with 25006 or 42501, or ended before the client
// sent COMMIT, closes that connection, so a pool closes the server connection too, and runs again
// from its start on a new one, at most four times in all; once COMMIT was sent, a lost connection is
// returned and nothing runs again.
package ompsessions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Oh My Pi's two session-storage variables (session-storage-config.ts): StorageVariable set to
// SQLStorage keeps every session in the database whose postgres:// URL the file DSNFileVariable
// names holds. Any other storage keeps each session a file.
const (
	StorageVariable = "OMP_SESSION_STORAGE"
	DSNFileVariable = "OMP_SESSION_SQL_DSN_FILE"
	SQLStorage      = "sql"
)

var createTables = []string{
	"CREATE TABLE IF NOT EXISTS public.omp_session_files (path TEXT PRIMARY KEY, content TEXT NOT NULL, mtime_ms BIGINT NOT NULL, " +
		"title TEXT, title_source TEXT, title_updated_at TEXT, byte_len BIGINT)",
	"CREATE TABLE IF NOT EXISTS public.omp_session_files_parts (path TEXT NOT NULL, start_offset BIGINT NOT NULL, content TEXT NOT NULL, " +
		"PRIMARY KEY (path, start_offset))",
}

const closeBound = 5 * time.Second

const readOnlyCheck = "SELECT reset_val FROM pg_catalog.pg_settings WHERE name = 'default_transaction_read_only'"

// ReadOnlyDefaultError is a write's refusal where the login or the database defaults each
// transaction to read-only: the opening's BEGIN … READ WRITE would override that default, and the
// client keeps it as a refusal instead. The write rolls back, writes nothing and keeps its
// connection (readOnlyCheck); a read still answers.
type ReadOnlyDefaultError struct{}

func (*ReadOnlyDefaultError) Error() string {
	return "default_transaction_read_only = on is a default of the login or the database, and the client writes no session there"
}

var errHolderClosed = errors.New("the session database connection was closed by its holder, and the client opens no new one in its place")

// ErrOpeningMetadata refuses an opening when startup metadata has no leading server major version.
// No SQL is sent on the refusing physical connection. It stays open and its capability stays unread.
var ErrOpeningMetadata = errors.New("the session database startup metadata has no readable server version. No SQL was sent on this physical connection")

type pinned struct{ tx pgx.Tx }

func (p pinned) exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	return p.tx.Exec(ctx, sql, arguments...)
}

func (p pinned) queryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	return p.tx.QueryRow(ctx, sql, arguments...)
}

func (p pinned) query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error) {
	return p.tx.Query(ctx, sql, arguments...)
}

func inTransaction(ctx context.Context, conn *Conn, readOnly bool, fn func(pinned) error) error {
	if conn.evidenceSocket != nil {
		conn.evidenceSocket.begin(ctx)
		defer conn.evidenceSocket.end()
	}
	drop := func() {
		if conn.evidenceSocket != nil {
			closeEvidenceTransport(conn.evidenceSocket.transport)
			_ = conn.c.Close(ctx)
			return
		}
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeBound)
		defer cancel()
		_ = conn.c.Close(closing)
	}
	var last error
	err := pg.UntilCommitted(ctx, pg.RetrySessionStore, nil, func(ctx context.Context, _ int) error {
		start := pg.SessionStep{At: pg.SessionStart, Held: conn.closed, Closed: conn.c.IsClosed(), Ended: ctx.Err()}
		start.Busy = !start.Closed && conn.c.TxStatus() != 'I'
		switch pg.DecideSessionStep(start) {
		case pg.SessionRefuse:
			if start.Held {
				return errHolderClosed
			}
			return fmt.Errorf("open a transaction on a connection already in a transaction (status %q): "+
				"a call of the package runs on a connection of its own", conn.c.TxStatus())
		case pg.SessionCloseAndReturn:
			drop()
			return failed("the call's context ended "+stageNames[pg.SessionStart], start.Ended, start.Ended)
		case pg.SessionReopenConnection:
			err := conn.c.Reopen(ctx)
			s := pg.SessionStep{At: pg.SessionReopen, Err: err, Ended: ctx.Err()}
			switch pg.DecideSessionStep(s) {
			case pg.SessionCloseAndReturn:
				return failed("the call's context ended "+stageNames[pg.SessionReopen], err, s.Ended)
			case pg.SessionRefuse:
				return failed("open a new connection in place of the one that ended",
					pgdsn.ConnectError(dsnFileSetting, conn.c.Config().ConnString(), err), nil)
			}
			conn.openingVersion = openingUnread
		}
		if conn.openingVersion == openingUnread {
			version := parseOpeningVersion(conn.c.ServerVersion())
			if version == openingUnread {
				return ErrOpeningMetadata
			}
			conn.openingVersion = version
		}
		opening := OpenWrite16
		if conn.openingVersion == openingCapable {
			opening = OpenWrite17
			if readOnly {
				opening = OpenRead17
			}
		} else if readOnly {
			opening = OpenRead16
		}
		s := pg.SessionStep{At: pg.SessionOpening}
		tx, err := conn.c.BeginTx(ctx, pgx.TxOptions{BeginQuery: opening})
		if err == nil && !readOnly {
			s.At = pg.SessionCheck
			var reset string
			err = tx.QueryRow(ctx, readOnlyCheck).Scan(&reset)
			s.ReadOnlyDefault = err == nil && reset == "on"
		}
		if err == nil && !s.ReadOnlyDefault {
			s.At = pg.SessionWork
			err = fn(pinned{tx})
		}
		if err == nil && !s.ReadOnlyDefault {
			s.At = pg.SessionCommit
			err = tx.Commit(ctx)
		}
		s.Err, s.Closed, s.Ended = err, conn.c.IsClosed(), ctx.Err()
		switch pg.DecideSessionStep(s) {
		case pg.SessionGoOn:
			return nil
		case pg.SessionRollBack:
			_ = tx.Rollback(ctx)
			switch {
			case s.ReadOnlyDefault:
				return &ReadOnlyDefaultError{}
			case s.At == pg.SessionCheck:
				return failed("read whether the login or the database defaults to read-only", err, nil)
			}
			return err
		case pg.SessionCloseAndReturn:
			drop()
			if s.Ended != nil {
				return failed("the call's context ended "+stageNames[s.At], err, s.Ended)
			}
			return commitFailed(err, s.Closed)
		}
		drop()
		last = err
		return &pg.TryAgainError{Err: err}
	})
	if errors.Is(err, pg.ErrTriesSpent) {
		return bounded(last)
	}
	return err
}

var stageNames = [...]string{
	pg.SessionStart: "before the transaction opened", pg.SessionReopen: "while a new connection opened",
	pg.SessionOpening: "at the opening", pg.SessionCheck: "at the read-only check",
	pg.SessionWork: "in the transaction's work", pg.SessionCommit: "at COMMIT",
}

type stepError struct {
	text  string
	ended error
}

func (e *stepError) Error() string { return e.text }
func (e *stepError) Unwrap() error { return e.ended }

func failed(what string, err, ended error) error {
	text := what
	if err != nil {
		text += ": " + err.Error()
	}
	return &stepError{text: text, ended: ended}
}

func bounded(err error) error {
	what := fmt.Sprintf("the transaction failed on each of its %d tries, each on a connection the client then closed: ", pg.SessionStoreTries)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return failed(what+"the last failed with SQLSTATE "+fault.SQLState(err), err, nil)
	}
	return failed(what+"the server ended the last one's connection and gave no SQLSTATE", err, nil)
}

func commitFailed(err error, closed bool) error {
	switch {
	case errors.Is(err, pgx.ErrTxCommitRollback):
		return failed("the server refused COMMIT, answering it with ROLLBACK, so the transaction did not commit, "+
			"and the client runs it no more", err, nil)
	case fault.SessionCommitAnswered(err, closed):
		return failed("the server refused COMMIT with SQLSTATE "+fault.SQLState(err)+", so the transaction did not commit, "+
			"and the client runs it no more", err, nil)
	}
	return failed("COMMIT was sent, and the connection ended or the server refused it, so whether the "+
		"transaction committed is not known, and the client runs it no more", err, nil)
}

const notTables = "SELECT c.relname, c.relkind FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace " +
	"WHERE n.nspname = 'public' AND c.relname IN ('omp_session_files', 'omp_session_files_parts') AND c.relkind <> 'r' ORDER BY c.relname"

var relationKinds = map[string]string{
	"v": "a view", "m": "a materialized view", "f": "a foreign table", "p": "a partitioned table",
	"S": "a sequence", "i": "an index", "I": "a partitioned index", "c": "a composite type", "t": "a TOAST table",
}

// CreateTables makes Oh My Pi's two session tables where the database has none (createTables), so a
// database no Oh My Pi has opened yet takes a session. Import runs it before its write, and a
// writer of Append and Replace once per connection before its first. A relation of either name in
// public that is no table, a view another login made in its place say, CREATE TABLE IF NOT EXISTS
// leaves as it is, so CreateTables refuses it, naming it and its kind.
func CreateTables(ctx context.Context, conn *Conn) error {
	err := inTransaction(ctx, conn, false, func(p pinned) error {
		for _, statement := range createTables {
			if _, err := p.exec(ctx, statement); err != nil {
				return err
			}
		}
		rows, err := p.query(ctx, notTables)
		if err != nil {
			return err
		}
		defer rows.Close()
		var refused []string
		for rows.Next() {
			var name, kind string
			if err := rows.Scan(&name, &kind); err != nil {
				return err
			}
			what, ok := relationKinds[kind]
			if !ok {
				what = fmt.Sprintf("a relation of kind %q", kind)
			}
			refused = append(refused, fmt.Sprintf("public.%s is %s, not a table", name, what))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(refused) > 0 {
			return fmt.Errorf("%s: another login made it in place of Oh My Pi's table, and Legion reads and writes no such "+
				"relation", strings.Join(refused, "; "))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("create Oh My Pi's session tables: %w", err)
	}
	return nil
}

// ReadDSN is the connection URL a DSN file holds, trimmed as Oh My Pi trims it. Every caller reads
// the session database's: Connect, which opens it, and the launcher's own resume lookup
// (launcher.sessionWritten), which reads the file afresh before each attempt so a URL rewritten
// under it is picked up. Its refusals name neither what the file holds nor its path, where a URL
// pasted in place of the path would be: a file that cannot be read is named by why (fileerr.Err),
// which still unwraps to the read's error, and a URL holding an unencoded "@" after its user part,
// where a password holding an "@" or a "/" leaves part of itself (pgdsn.Refusal), is named by the
// file alone, since every connect error would print that part.
func ReadDSN(file string) (string, error) {
	body, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read the database URL file: %w", fileerr.Err(err))
	}
	dsn := strings.TrimSpace(string(body))
	if dsn == "" {
		return "", errors.New("the database URL file is empty")
	}
	if err := pgdsn.Refusal(dsnFileSetting, dsn); err != nil {
		return "", err
	}
	return dsn, nil
}

// Conn is a connection to the session database, which Connect and ConnectURL open and its caller
// closes. It holds its connection (pg.SessionStoreConn) unexported, and inTransaction alone runs
// statements on it, so code outside the package can neither run a statement on it nor hand it to
// code that would: no other package's interface or function takes a Conn
// (TestNoStatementRunsOutsideTheHelper holds the package to this). inTransaction puts a new
// connection, opened from the old one's configuration, in place of one that ended or that it could
// not repair, so a caller keeps the *Conn it holds across the close. closed is its holder's Close,
// which is final. openingVersion is the opening this physical connection selects, read once from
// its startup server_version (openingUnread until then) and cleared when inTransaction replaces the
// connection.
type Conn struct {
	c              *pg.SessionStoreConn
	closed         bool
	openingVersion openingVersion
	evidenceSocket *evidenceSocket
}

// Close closes the connection, its caller's to call once it has done with it. It is final: a call
// of the package on the Conn is then refused, and opens no new connection.
func (c *Conn) Close(ctx context.Context) error {
	c.closed = true
	if c.evidenceSocket != nil {
		closeEvidenceTransport(c.evidenceSocket.transport)
	}
	return c.c.Close(ctx)
}

// IsClosed says whether the connection is closed: by its holder, or one that broke, which a caller
// opens again (the keeper's connect). A call of the package on one that broke opens a new one
// itself.
func (c *Conn) IsClosed() bool { return c.closed || c.c.IsClosed() }

// Connect opens the session database whose URL dsnFile holds. A refusal names the database's
// address, never the URL's password (pgdsn.ConnectError).
func Connect(ctx context.Context, dsnFile string) (*Conn, error) {
	dsn, err := ReadDSN(dsnFile)
	if err != nil {
		return nil, err
	}
	return ConnectURL(ctx, dsn)
}

type sessionClosePolicy uint8

const abortEvidenceSocket sessionClosePolicy = 1

// ConnectURL opens the session database at dsn, a URL ReadDSN read. A refusal names the
// database's address, never the URL's password (pgdsn.ConnectError).
func ConnectURL(ctx context.Context, dsn string) (*Conn, error) {
	return connectSessionURL(ctx, dsn, 0)
}

func connectSessionURL(ctx context.Context, dsn string, closePolicy sessionClosePolicy) (*Conn, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, pgdsn.ConnectError(dsnFileSetting, dsn, err)
	}
	var socket *evidenceSocket
	if closePolicy == abortEvidenceSocket {
		socket = configureEvidenceTransport(config)
		socket.begin(ctx)
		defer socket.end()
	}
	conn, err := pg.DialSessionStore(ctx, config, nil)
	if err != nil {
		return nil, pgdsn.ConnectError(dsnFileSetting, dsn, err)
	}
	return &Conn{c: conn, evidenceSocket: socket}, nil
}

const dsnFileSetting = "the database URL file"

func tableMissing(err error) bool {
	return err != nil && fault.Postgres(fault.SessionStoreRepair, err).Class == fault.Gone
}

// Written is when the session the table holds at path was last written: the row's mtime_ms, which
// Oh My Pi sets on every write, an append included, and Import sets to the copied file's. ok is false
// when the table holds no such session; a database no Oh My Pi has opened has no table yet, and so
// holds none.
func Written(ctx context.Context, conn *Conn, path string) (at time.Time, ok bool, err error) {
	var mtime int64
	err = inTransaction(ctx, conn, true, func(p pinned) error {
		mtime = 0
		return p.queryRow(ctx, "SELECT mtime_ms FROM public.omp_session_files WHERE path = $1", path).Scan(&mtime)
	})
	if tableMissing(err) || errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("look up session %s: %w", path, err)
	}
	return time.UnixMilli(mtime), true, nil
}

// FindByID is the path of the newest session the table holds under the session id id, for a start
// of the role launcher that names a session by its id alone (shimwire.LauncherStart.ResumeSession):
// the path of the row whose path ends in `_<id>.jsonl`, the one with the greatest mtime_ms, then
// the least path. It compares the path's last characters with that suffix as text (right(path, n),
// n the suffix's length in characters), never with LIKE, so a `_` or a `%` in the id matches only
// itself. found is false when the table holds no such session; a database no Oh My Pi has opened
// has no table yet, and so holds none, as Written answers. It refuses an id that is not a single
// path element (empty, or holding `/` or NUL) before any query.
func FindByID(ctx context.Context, conn *Conn, id string) (path string, found bool, err error) {
	if id == "" || strings.ContainsAny(id, "/\x00") {
		return "", false, fmt.Errorf("look up session %q by its id: the id is not a single path element", id)
	}
	suffix := "_" + id + ".jsonl"
	err = inTransaction(ctx, conn, true, func(p pinned) error {
		path = ""
		return p.queryRow(ctx,
			"SELECT path FROM public.omp_session_files WHERE right(path, $1) = $2 ORDER BY mtime_ms DESC, path ASC LIMIT 1",
			utf8.RuneCountInString(suffix), suffix).Scan(&path)
	})
	if tableMissing(err) || errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("look up session %s by its id: %w", id, err)
	}
	return path, true, nil
}

// Read is the session the table holds at path as Oh My Pi reads it (readFull): the row's content,
// then each of its parts in offset order, in one statement so both come from one snapshot. ok is
// false when the table holds no such session.
func Read(ctx context.Context, conn *Conn, path string) (content []byte, ok bool, err error) {
	var buffer bytes.Buffer
	err = inTransaction(ctx, conn, true, func(p pinned) error {
		buffer.Reset()
		ok = false
		rows, err := p.query(ctx,
			"SELECT 0 AS kind, 0::bigint AS start_offset, content FROM public.omp_session_files WHERE path = $1 "+
				"UNION ALL SELECT 1, start_offset, content FROM public.omp_session_files_parts WHERE path = $1 "+
				"ORDER BY kind, start_offset", path)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind int
			var offset int64
			var piece string
			if err := rows.Scan(&kind, &offset, &piece); err != nil {
				return err
			}
			if kind == 0 {
				ok = true
			}
			buffer.WriteString(piece)
		}
		return rows.Err()
	})
	if tableMissing(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read session %s: %w", path, err)
	}
	if !ok {
		return nil, false, nil
	}
	return buffer.Bytes(), true, nil
}

// Outcome is what Import did with a session.
type Outcome string

const (
	// Copied is a session Import wrote.
	Copied Outcome = "copied"
	// Identical is a session the table already held, byte for byte.
	Identical Outcome = "identical"
)

// Summary names a session's content without carrying it: its size in bytes and its sha256.
type Summary struct {
	Bytes  int
	SHA256 string
}

func (s Summary) String() string { return fmt.Sprintf("%d bytes, sha256 %s", s.Bytes, s.SHA256) }

// Summarize is content's Summary.
func Summarize(content []byte) Summary {
	sum := sha256.Sum256(content)
	return Summary{Bytes: len(content), SHA256: hex.EncodeToString(sum[:])}
}

// ConflictError is Import's refusal of a session the table already holds with other content: an
// agent has written it under SQL storage since, or another file was copied there.
type ConflictError struct {
	Path         string
	Held, Copied Summary
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("the session table already holds %s with other content (%s; the file is %s): it is left as it is",
		e.Path, e.Held, e.Copied)
}

// Import writes content as the session at path the way Oh My Pi reads a row an older release of it
// wrote: the whole of it as the row's content, byte_len its size in bytes, mtime_ms mtime, no title
// and no parts, with any part left under path by an earlier session deleted in the same
// transaction, since a session reads as its row followed by its parts. It first creates the two
// tables when the database has none (createTables). A session the table already holds is left as
// it is: Identical when it is content byte for byte, a *ConflictError otherwise. Content Postgres
// cannot keep as text, a byte sequence that is not UTF-8 or a NUL byte, Postgres refuses itself, and
// the transaction writes nothing.
func Import(ctx context.Context, conn *Conn, path string, content []byte, mtime time.Time) (Outcome, error) {
	if err := CreateTables(ctx, conn); err != nil {
		return "", err
	}
	inserted := false
	err := inTransaction(ctx, conn, false, func(p pinned) error {
		inserted = false
		tag, err := p.exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, $3, $4) "+
			"ON CONFLICT (path) DO NOTHING", path, string(content), mtime.UnixMilli(), len(content))
		if err != nil {
			return err
		}
		if inserted = tag.RowsAffected() == 1; !inserted {
			return nil
		}
		_, err = p.exec(ctx, "DELETE FROM public.omp_session_files_parts WHERE path = $1", path)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("write session %s: %w", path, err)
	}
	if inserted {
		return Copied, nil
	}
	held, ok, err := Read(ctx, conn, path)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("session %s was in the table when the copy was written and gone when it was compared: copy it again", path)
	}
	if !bytes.Equal(held, content) {
		return "", &ConflictError{Path: path, Held: Summarize(held), Copied: Summarize(content)}
	}
	return Identical, nil
}

// Absent is the byte_len a writer holds for a session the table has no row for.
const Absent int64 = -1

const partBytes = 1024 * 1024

// MovedError is Append's and Replace's refusal of a session whose row is not the one its writer
// last saved: another writer moved it since, and nothing was written. Saved is the byte_len the
// writer last saved and Held the one the table holds, either Absent for no row.
type MovedError struct {
	Path        string
	Saved, Held int64
}

func (e *MovedError) Error() string {
	return fmt.Sprintf("session %s moved under its writer: the table holds %s where the writer last saved %s",
		e.Path, describeLength(e.Held), describeLength(e.Saved))
}

func describeLength(n int64) string {
	if n == Absent {
		return "no row"
	}
	return fmt.Sprintf("%d bytes", n)
}

// Append adds content to the end of the session at path as Oh My Pi's own append does
// (sql-session-storage.ts's append): one part at the row's old byte_len holding all of content, the
// row's byte_len grown by content's size in bytes and its mtime_ms set to mtime, in one
// transaction. It is a compare-and-set on the row: the row is locked first (lockSize's SELECT …
// FOR UPDATE) and written only when its byte_len is saved, what the writer last saved, so a row
// another writer moved, or none, is a *MovedError and nothing is written. The tables must exist
// (CreateTables). Content Postgres cannot keep as text, a byte sequence that is not UTF-8 or a NUL
// byte, Postgres refuses itself, naming the session, and the transaction writes nothing.
func Append(ctx context.Context, conn *Conn, path string, saved int64, content []byte, mtime time.Time) error {
	if saved == Absent {
		return fmt.Errorf("write session %s: the table holds no row to append to", path)
	}
	return write(ctx, conn, path, saved, func(p pinned) error {
		if _, err := p.exec(ctx, "INSERT INTO public.omp_session_files_parts (path, start_offset, content) VALUES ($1, $2, $3)",
			path, saved, string(content)); err != nil {
			return err
		}
		_, err := p.exec(ctx, "UPDATE public.omp_session_files SET byte_len = $2, mtime_ms = $3 WHERE path = $1",
			path, saved+int64(len(content)), mtime.UnixMilli())
		return err
	})
}

// Replace writes content as the whole session at path as Oh My Pi's own full write does
// (writeFull): the row's content empty, its byte_len content's size in bytes and its mtime_ms
// mtime, every part under path deleted, and content stored as parts of at most partBytes, each
// ending on a UTF-8 character boundary, in one transaction. It is a compare-and-set as Append is:
// with saved Absent the row is written only when path has none (insertRowIfMissing), and
// otherwise only when the locked row's byte_len is saved; any other row is a *MovedError and
// nothing is written. The tables must exist (CreateTables), and content Postgres cannot keep as
// text is refused as Append's is.
func Replace(ctx context.Context, conn *Conn, path string, saved int64, content []byte, mtime time.Time) error {
	return write(ctx, conn, path, saved, func(p pinned) error {
		if _, err := p.exec(ctx, "UPDATE public.omp_session_files SET content = '', byte_len = $2, mtime_ms = $3 WHERE path = $1",
			path, len(content), mtime.UnixMilli()); err != nil {
			return err
		}
		if _, err := p.exec(ctx, "DELETE FROM public.omp_session_files_parts WHERE path = $1", path); err != nil {
			return err
		}
		for start := 0; start < len(content); {
			end := min(start+partBytes, len(content))
			for end < len(content) && content[end]&0xc0 == 0x80 {
				end--
			}
			if _, err := p.exec(ctx, "INSERT INTO public.omp_session_files_parts (path, start_offset, content) VALUES ($1, $2, $3)",
				path, start, string(content[start:end])); err != nil {
				return err
			}
			start = end
		}
		return nil
	})
}

func write(ctx context.Context, conn *Conn, path string, saved int64, apply func(p pinned) error) error {
	var moved *MovedError
	err := inTransaction(ctx, conn, false, func(p pinned) error {
		moved = nil
		if saved == Absent {
			var inserted string
			err := p.queryRow(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, '', 0, 0) "+
				"ON CONFLICT (path) DO NOTHING RETURNING path", path).Scan(&inserted)
			if err == nil {
				return apply(p)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		held := Absent
		err := p.queryRow(ctx, "SELECT byte_len FROM public.omp_session_files WHERE path = $1 FOR UPDATE", path).Scan(&held)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if held != saved {
			moved = &MovedError{Path: path, Saved: saved, Held: held}
			return moved
		}
		return apply(p)
	})
	if moved != nil {
		return moved
	}
	if err != nil {
		return fmt.Errorf("write session %s: %w", path, err)
	}
	return nil
}
