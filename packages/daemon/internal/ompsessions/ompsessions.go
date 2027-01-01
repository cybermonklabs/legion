package ompsessions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

const (
	StorageVariable     = "OMP_SESSION_STORAGE"
	DSNFileVariable     = "OMP_SESSION_SQL_DSN_FILE"
	CreateTableVariable = "OMP_SESSION_SQL_CREATE_TABLE"
	SQLStorage          = "sql"
)

func CreatesTables(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return value != "0" && value != "false"
}

var sessionTables = [...]string{"omp_session_files", "omp_session_files_parts"}

var createTables = []string{
	"CREATE TABLE IF NOT EXISTS public.omp_session_files (path TEXT PRIMARY KEY, content TEXT NOT NULL, mtime_ms BIGINT NOT NULL, " +
		"title TEXT, title_source TEXT, title_updated_at TEXT, byte_len BIGINT)",
	"CREATE TABLE IF NOT EXISTS public.omp_session_files_parts (path TEXT NOT NULL, start_offset BIGINT NOT NULL, content TEXT NOT NULL, " +
		"PRIMARY KEY (path, start_offset))",
}

const closeBound = 5 * time.Second

const readOnlyCheck = "SELECT reset_val FROM pg_catalog.pg_settings WHERE name = 'default_transaction_read_only'"

type ReadOnlyDefaultError struct{}

func (*ReadOnlyDefaultError) Error() string {
	return "default_transaction_read_only = on is a default of the login or the database, and the client writes no session there"
}

var errHolderClosed = errors.New("the session database connection was closed by its holder, and the client opens no new one in its place")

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
			conn.reopened++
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

// StepFailed says that err is a failure of the transaction itself and not of what ran in it: its connection, its
// read-only check, its COMMIT or the end of its context. Such an error keeps at most the text of the server's answer.
func StepFailed(err error) bool {
	var step *stepError
	var readOnly *ReadOnlyDefaultError
	return errors.As(err, &step) || errors.As(err, &readOnly)
}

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

const sessionTableKinds = "SELECT c.relname, c.relkind FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace " +
	"WHERE n.nspname = 'public' AND c.relname IN ('omp_session_files', 'omp_session_files_parts') ORDER BY c.relname"

var relationKinds = map[string]string{
	"v": "a view", "m": "a materialized view", "f": "a foreign table", "p": "a partitioned table",
	"S": "a sequence", "i": "an index", "I": "a partitioned index", "c": "a composite type", "t": "a TOAST table",
}

func CreateTables(ctx context.Context, conn *Conn) error {
	return EnsureTables(ctx, conn, true)
}

func EnsureTables(ctx context.Context, conn *Conn, create bool) error {
	err := inTransaction(ctx, conn, false, func(p pinned) error {
		present, err := sessionTablesPresent(ctx, p)
		if err != nil {
			return err
		}
		var missing []string
		for i, name := range sessionTables {
			if !present[i] {
				missing = append(missing, "public."+name)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		if !create {
			return fmt.Errorf("%s turns table creation off; the database owner must create %s",
				CreateTableVariable, strings.Join(missing, " and "))
		}
		for i, statement := range createTables {
			if !present[i] {
				if _, err := p.exec(ctx, statement); err != nil {
					return err
				}
			}
		}
		_, err = sessionTablesPresent(ctx, p)
		return err
	})
	if err != nil {
		return fmt.Errorf("prepare Oh My Pi's session tables: %w", err)
	}
	return nil
}

func sessionTablesPresent(ctx context.Context, p pinned) ([len(sessionTables)]bool, error) {
	var present [len(sessionTables)]bool
	rows, err := p.query(ctx, sessionTableKinds)
	if err != nil {
		return present, err
	}
	defer rows.Close()
	var refused []string
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return present, err
		}
		if kind == "r" {
			for i, table := range sessionTables {
				if name == table {
					present[i] = true
				}
			}
			continue
		}
		what, ok := relationKinds[kind]
		if !ok {
			what = fmt.Sprintf("a relation of kind %q", kind)
		}
		refused = append(refused, fmt.Sprintf("public.%s is %s, not a table", name, what))
	}
	if err := rows.Err(); err != nil {
		return present, err
	}
	if len(refused) > 0 {
		return present, fmt.Errorf("%s: another login made it in place of Oh My Pi's table, and Legion reads and writes no such "+
			"relation", strings.Join(refused, "; "))
	}
	return present, nil
}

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

type Conn struct {
	c              *pg.SessionStoreConn
	closed         bool
	openingVersion openingVersion
	reopened       int
	evidenceSocket *evidenceSocket
}

func (c *Conn) Close(ctx context.Context) error {
	c.closed = true
	if c.evidenceSocket != nil {
		closeEvidenceTransport(c.evidenceSocket.transport)
	}
	return c.c.Close(ctx)
}

func (c *Conn) IsClosed() bool { return c.closed || c.c.IsClosed() }

func (c *Conn) Reopened() int { return c.reopened }

func Connect(ctx context.Context, dsnFile string) (*Conn, error) {
	dsn, err := ReadDSN(dsnFile)
	if err != nil {
		return nil, err
	}
	return ConnectURL(ctx, dsn)
}

type sessionClosePolicy uint8

const abortEvidenceSocket sessionClosePolicy = 1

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

// FindByID finds the newest file whose session header names id. It asks the id table first, and reads by
// name where there is no such table or the table leads to no such file. unlisted reports the second case.
// Where the table leads to more than one such file, it logs the path and the file time of each and the one it
// picked. That check runs after the pick, so its failure is logged and changes no answer.
func FindByID(ctx context.Context, conn *Conn, id string) (path string, found, unlisted bool, err error) {
	if id == "" || strings.ContainsAny(id, "/\x00") {
		return "", false, false, fmt.Errorf("look up session %q by its id: the id is not a single path element", id)
	}
	key, keyed := rowKey(id)
	if !keyed {
		return "", false, false, nil
	}
	suffix := "_" + id + ".jsonl"
	var listed []storedFile
	var parts bool
	err = inTransaction(ctx, conn, true, func(p pinned) error {
		path, unlisted, listed = "", false, nil
		there, err := tablesThere(ctx, p)
		if err != nil || !there.files {
			return err
		}
		parts = there.parts
		if there.ids {
			if listed, err = fromFirstNaming(ctx, p, key, parts, byIDTable, key); err != nil {
				return err
			}
			if len(listed) > 0 {
				path = listed[0].Path
				return nil
			}
		}
		named, err := fromFirstNaming(ctx, p, key, parts, byName, utf8.RuneCountInString(suffix), suffix)
		if err != nil || len(named) == 0 {
			return err
		}
		path, unlisted = named[0].Path, there.ids
		return nil
	})
	if err != nil {
		return "", false, false, fmt.Errorf("look up session %s by its id: %w", id, err)
	}
	if len(listed) > 1 {
		logCopies(ctx, conn, id, key, parts, listed)
	}
	return path, path != "", unlisted, nil
}

type storedFile struct {
	Path    string `json:"path"`
	MtimeMS int64  `json:"mtime_ms"`
}

func (f storedFile) String() string {
	return fmt.Sprintf("{path:%q mtime_ms:%d}", f.Path, f.MtimeMS)
}

func fromFirstNaming(ctx context.Context, p pinned, key string, parts bool, candidates string, arguments ...any) ([]storedFile, error) {
	rows, err := p.query(ctx, candidates, arguments...)
	if err != nil {
		return nil, err
	}
	files, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedFile])
	if err != nil {
		return nil, err
	}
	for i, file := range files {
		named, err := headerNames(ctx, p, file.Path, key, parts)
		if err != nil {
			return nil, err
		}
		if named {
			return files[i:], nil
		}
	}
	return nil, nil
}

func headerNames(ctx context.Context, p pinned, path, key string, parts bool) (bool, error) {
	head, err := readHead(ctx, p, path, headBytes, parts)
	if err != nil {
		return false, err
	}
	named, ok := headerID(head)
	return ok && named == key && IsSessionFile(path), nil
}

func logCopies(ctx context.Context, conn *Conn, id, key string, parts bool, files []storedFile) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	copies := files[:1:1]
	err := inTransaction(ctx, conn, true, func(p pinned) error {
		copies = files[:1:1]
		for _, file := range files[1:] {
			named, err := headerNames(ctx, p, file.Path, key, parts)
			if err != nil {
				return fmt.Errorf("read the header of %s: %w", file.Path, err)
			}
			if named {
				copies = append(copies, file)
			}
		}
		return nil
	})
	line := []any{"session", id, "sessionFile", files[0].Path, "copies", copies}
	switch {
	case err != nil:
		slog.Warn("session store: the newest file whose header names the session was picked, and the headers of the other "+
			"files the id table names for it could not all be read", append(line, "error", err)...)
	case len(copies) > 1:
		slog.Warn("session store: the headers of several files name the session, and the newest was picked", line...)
	}
}

// IsSessionFile reports whether path is the absolute path of a file <name>.jsonl. Oh My Pi can take a row's
// path of another form for a session id.
func IsSessionFile(path string) bool {
	_, name := filepath.Split(path)
	stem, ok := strings.CutSuffix(name, ".jsonl")
	return ok && stem != "" && filepath.IsAbs(path)
}

const byIDTable = "SELECT i.path, f.mtime_ms FROM public.omp_session_files_ids i JOIN public.omp_session_files f USING (path) " +
	"WHERE i.session_id = $1 ORDER BY f.mtime_ms DESC, f.path"

const byName = "SELECT path, mtime_ms FROM public.omp_session_files WHERE right(path, $1) = $2 ORDER BY mtime_ms DESC, path ASC"

const headOf = "SELECT piece FROM (" +
	"SELECT 0 AS kind, 0::bigint AS start_offset, substr(content, 1, $2) AS piece FROM public.omp_session_files WHERE path = $1 " +
	"UNION ALL SELECT 1, start_offset, substr(content, 1, $2) FROM public.omp_session_files_parts WHERE path = $1 AND start_offset < $2" +
	") pieces ORDER BY kind, start_offset"

const headOfRow = "SELECT substr(content, 1, $2) FROM public.omp_session_files WHERE path = $1"

func readHead(ctx context.Context, p pinned, path string, bound int, parts bool) ([]byte, error) {
	statement := headOf
	if !parts {
		statement = headOfRow
	}
	rows, err := p.query(ctx, statement, path, bound)
	if err != nil {
		return nil, err
	}
	pieces, err := column(rows)
	if err != nil {
		return nil, err
	}
	var first []byte
	for _, piece := range pieces {
		first = append(first, piece[:min(len(piece), bound-len(first))]...)
	}
	return first, nil
}

type tableSet struct{ files, parts, ids, refs bool }

const tablesThereQuery = "SELECT pg_catalog.to_regclass('public.omp_session_files') IS NOT NULL, " +
	"pg_catalog.to_regclass('public.omp_session_files_parts') IS NOT NULL, " +
	"pg_catalog.to_regclass('public.omp_session_files_ids') IS NOT NULL, " +
	"pg_catalog.to_regclass('public.omp_session_files_refs') IS NOT NULL AND pg_catalog.to_regclass('public.omp_session_files_blobs') IS NOT NULL"

func tablesThere(ctx context.Context, p pinned) (there tableSet, err error) {
	err = p.queryRow(ctx, tablesThereQuery).Scan(&there.files, &there.parts, &there.ids, &there.refs)
	return there, err
}

func column(rows pgx.Rows) ([]string, error) {
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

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

type Outcome string

const (
	Copied    Outcome = "copied"
	Identical Outcome = "identical"
)

type Summary struct {
	Bytes  int
	SHA256 string
}

func (s Summary) String() string { return fmt.Sprintf("%d bytes, sha256 %s", s.Bytes, s.SHA256) }

func Summarize(content []byte) Summary {
	sum := sha256.Sum256(content)
	return Summary{Bytes: len(content), SHA256: hex.EncodeToString(sum[:])}
}

type ConflictError struct {
	Path         string
	Held, Copied Summary
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("the session table already holds %s with other content (%s; the file is %s): it is left as it is",
		e.Path, e.Held, e.Copied)
}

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
		if _, err = p.exec(ctx, "DELETE FROM public.omp_session_files_parts WHERE path = $1", path); err != nil {
			return err
		}
		return keys(ctx, p, path, content, 0, true)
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

const Absent int64 = -1

const partBytes = 1024 * 1024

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

func Append(ctx context.Context, conn *Conn, path string, saved int64, content []byte, mtime time.Time) error {
	if saved == Absent {
		return fmt.Errorf("write session %s: the table holds no row to append to", path)
	}
	return write(ctx, conn, path, saved, func(p pinned) error {
		return appendContent(ctx, p, path, saved, content, mtime)
	})
}

func Replace(ctx context.Context, conn *Conn, path string, saved int64, content []byte, mtime time.Time) error {
	return write(ctx, conn, path, saved, func(p pinned) error {
		return replaceContent(ctx, p, path, content, mtime)
	})
}

func insertParts(ctx context.Context, p pinned, path string, start int64, content []byte) error {
	for len(content) > 0 {
		end := min(partBytes, len(content))
		for back := 1; back < utf8.UTFMax && end < len(content) && !utf8.RuneStart(content[end]); back++ {
			end--
		}
		if _, err := p.exec(ctx, "INSERT INTO public.omp_session_files_parts (path, start_offset, content) VALUES ($1, $2, $3)",
			path, start, string(content[:end])); err != nil {
			return err
		}
		start, content = start+int64(end), content[end:]
	}
	return nil
}

func appendContent(ctx context.Context, p pinned, path string, saved int64, content []byte, mtime time.Time) error {
	if err := insertParts(ctx, p, path, saved, content); err != nil {
		return err
	}
	if _, err := p.exec(ctx, "UPDATE public.omp_session_files SET byte_len = $2, mtime_ms = $3 WHERE path = $1",
		path, saved+int64(len(content)), mtime.UnixMilli()); err != nil {
		return err
	}
	return keys(ctx, p, path, content, saved, false)
}

func replaceContent(ctx context.Context, p pinned, path string, content []byte, mtime time.Time) error {
	if _, err := p.exec(ctx, "UPDATE public.omp_session_files SET content = '', byte_len = $2, mtime_ms = $3 WHERE path = $1",
		path, len(content), mtime.UnixMilli()); err != nil {
		return err
	}
	if _, err := p.exec(ctx, "DELETE FROM public.omp_session_files_parts WHERE path = $1", path); err != nil {
		return err
	}
	if err := insertParts(ctx, p, path, 0, content); err != nil {
		return err
	}
	return keys(ctx, p, path, content, 0, true)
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

func keys(ctx context.Context, p pinned, path string, content []byte, at int64, whole bool) error {
	named := namedBlobs(content)
	inHead := at <= headBytes
	if !inHead && len(named) == 0 {
		return nil
	}
	there, err := tablesThere(ctx, p)
	if err != nil {
		return err
	}
	if there.ids && inHead {
		if err := idRow(ctx, p, path, content, at); err != nil {
			return err
		}
	}
	if there.refs {
		return references(ctx, p, path, named, whole)
	}
	return nil
}

const newlinesBefore = "SELECT coalesce(sum(octet_length(content) - octet_length(replace(content, chr(10), ''))), 0)::bigint FROM (" +
	"SELECT content FROM public.omp_session_files WHERE path = $1 " +
	"UNION ALL SELECT content FROM public.omp_session_files_parts WHERE path = $1 AND start_offset < $2) pieces"

func idRow(ctx context.Context, p pinned, path string, content []byte, at int64) error {
	head := content[:min(len(content), headBytes)]
	if at > 0 {
		var newlines int64
		if err := p.queryRow(ctx, newlinesBefore, path, at).Scan(&newlines); err != nil || newlines >= 2 {
			return err
		}
		before, err := readHead(ctx, p, path, int(at), true)
		if err != nil {
			return err
		}
		if _, complete := headerLine(before); complete {
			return nil
		}
		head = append(before, head...)
		head = head[:min(len(head), headBytes)]
		if _, complete := headerLine(head); !complete {
			return nil
		}
	}
	id, ok := headerID(head)
	if !ok {
		_, err := p.exec(ctx, "DELETE FROM public.omp_session_files_ids WHERE path = $1", path)
		return err
	}
	_, err := p.exec(ctx, "INSERT INTO public.omp_session_files_ids AS i (path, session_id) VALUES ($1, $2) "+
		"ON CONFLICT (path) DO UPDATE SET session_id = excluded.session_id WHERE i.session_id IS DISTINCT FROM excluded.session_id",
		path, id)
	return err
}

var blobReference = regexp.MustCompile(`blob:sha256:([0-9a-f]{64})`)

func namedBlobs(content []byte) []string {
	if !bytes.Contains(content, []byte("blob:sha256:")) {
		return nil
	}
	var named []string
	for _, match := range blobReference.FindAllSubmatch(content, -1) {
		named = append(named, string(match[1]))
	}
	slices.Sort(named)
	return slices.Compact(named)
}

func references(ctx context.Context, p pinned, path string, named []string, whole bool) error {
	var held []string
	if whole {
		rows, err := p.query(ctx, "SELECT sha256 FROM public.omp_session_files_refs WHERE path = $1 ORDER BY sha256", path)
		if err != nil {
			return err
		}
		if held, err = column(rows); err != nil {
			return err
		}
	}
	lock := append(slices.Clone(named), held...)
	slices.Sort(lock)
	lock = slices.Compact(lock)
	if len(lock) == 0 {
		return nil
	}
	rows, err := p.query(ctx, "SELECT sha256 FROM public.omp_session_files_blobs WHERE sha256 = ANY($1) ORDER BY sha256 FOR SHARE", lock)
	if err != nil {
		return err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, hash := range held {
		if _, kept := slices.BinarySearch(named, hash); kept {
			continue
		}
		if _, err := p.exec(ctx, "DELETE FROM public.omp_session_files_refs WHERE path = $1 AND sha256 = $2", path, hash); err != nil {
			return err
		}
	}
	if len(named) == 0 {
		return nil
	}
	_, err = p.exec(ctx, "INSERT INTO public.omp_session_files_refs (path, sha256) SELECT $1::text, hash FROM unnest($2::text[]) AS hash "+
		"ON CONFLICT (path, sha256) DO NOTHING", path, named)
	return err
}
