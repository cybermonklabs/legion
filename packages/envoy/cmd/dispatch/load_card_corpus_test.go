package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// writeLoadPlan writes steps as the plan load-card-corpus reads, one JSON object a line.
func writeLoadPlan(t *testing.T, steps []any) string {
	t.Helper()
	var plan bytes.Buffer
	encoder := json.NewEncoder(&plan)
	for _, step := range steps {
		if err := encoder.Encode(step); err != nil {
			t.Fatalf("encode a plan step: %v", err)
		}
	}
	path := filepath.Join(t.TempDir(), "load-plan.jsonl")
	if err := os.WriteFile(path, plan.Bytes(), 0o600); err != nil {
		t.Fatalf("write the plan: %v", err)
	}
	return path
}

// loadPlanDocument is the plan's statements that make document id under issue <project>-1: its
// project, its issue and its row.
func loadPlanDocument(project, id string) []any {
	return []any{
		map[string]string{"sql": `insert into projects (key, name, default_assignee) values ('` + project + `', 'Card', 'card-questions@example.test')`},
		map[string]string{"sql": `insert into issues (key, project_key, number, title, created_by, rank)
			values ('` + project + `-1', '` + project + `', 1, 'The pager', '{"kind":"user","id":"alice"}', 'U')`},
		map[string]string{"sql": `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('` + id + `', '` + project + `-1', '` + project + `', 'spec-md', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')`},
	}
}

// load-card-corpus writes each version a plan names through the accessor (versions.Insert), at
// the plan's number and time, with the schema version its own text needs (pmdoc.DocumentSince of
// the tree it parses to), as the server's own writers record it.
//
//nolint:paralleltest // the command installs pmdoc's process-wide block schema from the store.
func TestLoadCardCorpusWritesEachVersionThroughTheAccessorInOneTransaction(t *testing.T) {
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	ctx := context.Background()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()

	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	plain := "# Pager\n\nThe night watch hands the pager over.\n"
	required := "# Pager\n\n:::requirement{#r1}\nThe pager is handed over at 06:00.\n:::\n"
	first := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	second := first.Add(90 * time.Minute)
	steps := append(loadPlanDocument("CARD", document),
		map[string]any{"version": map[string]any{"artifact_id": document, "number": 3, "markdown": plain, "created_at": first.Format(time.RFC3339Nano)}},
		map[string]any{"version": map[string]any{"artifact_id": document, "number": 7, "markdown": required, "created_at": second.Format(time.RFC3339Nano)}},
	)
	var out, errOut bytes.Buffer
	if code := loadCardCorpus(ctx, []string{writeLoadPlan(t, steps)}, databaseURL, &out, &errOut); code != 0 {
		t.Fatalf("load-card-corpus exited %d, want 0:\n%s%s", code, out.String(), errOut.String())
	}

	want := map[int]int{}
	for number, text := range map[int]string{3: plain, 7: required} {
		tree, err := pmdoc.ParseRendering(text)
		if err != nil {
			t.Fatalf("parse version %d's text: %v", number, err)
		}
		want[number] = pmdoc.DocumentSince(tree)
	}
	if want[3] == want[7] {
		t.Fatalf("both versions' texts need schema version %d, so the check below cannot tell a version's own schema version from another's", want[3])
	}
	rows, err := database.Pool.Query(ctx, `
		select v.number, v.created_at, artifact_version_text(v.artifact_id, v.number), f.schema_version
		  from artifact_versions v
		  left join artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1
		 order by v.number`, document)
	if err != nil {
		t.Fatalf("read the loaded versions: %v", err)
	}
	defer rows.Close()
	type loaded struct {
		number        int
		createdAt     time.Time
		text          *string
		schemaVersion *int
	}
	var got []loaded
	for rows.Next() {
		var row loaded
		if err := rows.Scan(&row.number, &row.createdAt, &row.text, &row.schemaVersion); err != nil {
			t.Fatalf("scan a loaded version: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the loaded versions: %v", err)
	}
	expected := []struct {
		number    int
		createdAt time.Time
		text      string
	}{{3, first, plain}, {7, second, required}}
	if len(got) != len(expected) {
		t.Fatalf("the document holds %d versions, want %d", len(got), len(expected))
	}
	for index, row := range got {
		w := expected[index]
		if row.number != w.number || !row.createdAt.Equal(w.createdAt) {
			t.Errorf("version %d was written at %s, want version %d at %s", row.number, row.createdAt, w.number, w.createdAt)
		}
		if row.text == nil || *row.text != w.text {
			t.Errorf("version %d reads back through artifact_version_text as %s, want %q", row.number, quotedOrNull(row.text), w.text)
		}
		if row.schemaVersion == nil || *row.schemaVersion != want[w.number] {
			shown := "none"
			if row.schemaVersion != nil {
				shown = strconv.Itoa(*row.schemaVersion)
			}
			t.Errorf("version %d's form row records schema version %s, want %d, what its own text needs", row.number, shown, want[w.number])
		}
	}
}

// load-card-corpus runs each statement of the plan as one insert, update or delete inside the
// plan's transaction, once Postgres has explained it, and only its version steps write a version.
// A step Postgres will not explain (COPY, transaction control, TRUNCATE, ANALYZE, more than one
// command, a relation it cannot find) is refused before it runs, and a sequence it names keeps its
// value; a step of another kind, a statement that writes a version table and a load whose session
// counts no writes are refused after; in each, nothing of the plan is written. A commit whose
// answer is an error, and a step whose reply is lost, exit 3, since the database may then hold
// part of the plan; and a statement that only names a version table in a string literal, as a
// production document's text may, loads.
//
//nolint:paralleltest // the command installs pmdoc's process-wide block schema from the store.
func TestLoadCardCorpusRefusesAStatementThatIsNotOneCommandOfThePlansTransaction(t *testing.T) {
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	ctx := context.Background()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	// A plan step of DDL is refused, so the deferred constraint the commit-error row's insert breaks
	// at commit is the database's before the plan runs.
	if _, err := database.Pool.Exec(ctx, `create table load_deferred (x int unique deferrable initially deferred)`); err != nil {
		t.Fatalf("make the table whose constraint is checked at commit: %v", err)
	}
	text := "# Pager\n\nThe night watch hands the pager over.\n"
	sql := func(statement string) any { return map[string]string{"sql": statement} }
	// plan is the statements that make the row's document and its project, then more.
	plan := func(project, document string, more ...any) []any {
		return append(loadPlanDocument(project, document), more...)
	}
	version := func(document string, number int) any {
		return map[string]any{"version": map[string]any{"artifact_id": document, "number": number, "markdown": text,
			"created_at": "2026-12-19T10:00:00Z"}}
	}
	const lost = `insert into projects (key, name, default_assignee) values ('LSTB', 'Lost', 'a@example.test')`
	for _, row := range []struct {
		name, project, document string
		// steps is the row's plan, built from its project and document alone.
		steps func(project, document string) []any
		// loseReplyTo sends the load through a proxy that drops the reply to this statement.
		loseReplyTo string
		// trackCountsOff turns track_counts off for the load's session.
		trackCountsOff bool
		// sequence names a sequence whose value the load must leave as it found it.
		sequence string
		code     int
		says     []string
		// kept is how many of the plan's projects, documents and versions the database holds after it.
		kept [3]int
	}{
		{
			name: "a statement whose relation does not exist", project: "ERR", document: "2f4a6c8e-1b3d-4f5a-9c7e-0d2f4a6c8e1b",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`insert into no_such_table values (1)`)) },
			code:  1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: relation "no_such_table" does not exist`, "nothing of the plan is written"},
		},
		{
			name: "two commands in one step", project: "TWO", document: "1a3e5c7d-0b2f-4d6a-8c1e-3f5a7b9d1e20",
			steps: func(p, d string) []any {
				return plan(p, d, sql(`insert into projects (key, name, default_assignee) values ('TWOB', 'Two', 'a@example.test'); `+
					`insert into projects (key, name, default_assignee) values ('TWOC', 'Two', 'a@example.test')`))
			},
			code: 1, says: []string{"step 4, a statement: its explain failed, so it did not run: ERROR: cannot insert multiple commands into a prepared statement"},
		},
		{
			// The store's transaction refuses a text that holds transaction control before sending it,
			// so neither the EXPLAIN nor the step runs, and the commit commits nothing.
			name: "an insert and a commit in one step", project: "ICM", document: "4b6d8f0a-3c5e-4a7b-9d0f-2a4c6e8b0d3f",
			steps: func(p, d string) []any {
				return plan(p, d, version(d, 1), sql(`insert into projects (key, name, default_assignee) values ('ICMB', 'Two', 'a@example.test'); commit`))
			},
			code: 1, says: []string{`step 5, a statement: its explain failed, so it did not run: store: transaction control "commit" must use the transaction API`, "nothing of the plan is written"},
		},
		{
			name: "a commit step", project: "CMT", document: "2b4f6d8e-1c3a-4e7b-9d2f-4a6b8c0e2f31",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`commit`), version(d, 2)) },
			code:  1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "commit"`, "nothing of the plan is written"},
		},
		{
			name: "a commit and chain step", project: "CHN", document: "8b0f2d4e-7c9a-4e3b-9d8f-0a2b4c6e8f97",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`commit and chain`), version(d, 2)) },
			code:  1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "commit"`},
		},
		{
			name: "a rollback and chain step", project: "RCH", document: "1e3c5a7b-0f2d-4b6e-9a1c-3d5e7f9b1c20",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`rollback and chain`), version(d, 2)) },
			code:  1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "rollback"`},
		},
		{
			name: "a rollback step", project: "RBK", document: "9c1a3e5f-8d0b-4f4c-8e9a-1b3c5d7f9a08",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`rollback`)) },
			code:  1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "rollback"`},
		},
		{
			name: "a savepoint step", project: "SVP", document: "3c5a7e9f-2d4b-4f8c-8e3a-5b7c9d1f3a42",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`savepoint after_the_document`)) },
			code:  1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "savepoint"`},
		},
		{
			// The truncate would take the version's form row and reset the transaction's count of the
			// table, so the forged row the next step inserts would read as the version's own.
			name: "a truncate step", project: "TRN", document: "0d2b4f6a-9e1c-4a5d-8f0b-2c4d6e8a0b19",
			steps: func(p, d string) []any {
				return plan(p, d, version(d, 1), sql(`truncate artifact_version_forms`),
					sql(`insert into artifact_version_forms (version_id, schema_version)
						select id, 99 from artifact_versions where artifact_id = '`+d+`'`))
			},
			code: 1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "truncate"`},
		},
		{
			// A COPY from the client waits for copy data, which the loader never sends.
			name: "a copy from stdin step", project: "CPY", document: "5c7e9a1b-4d6f-4b8c-8a0e-3c5e7a9b1d4f",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`copy load_deferred from stdin`)) },
			code:  1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "copy"`},
		},
		{
			// Prefixed with a bare `explain `, this step would be EXPLAIN ANALYZE, which runs the setval,
			// and no rollback undoes a sequence's move.
			name: "an analyze step", project: "ANL", document: "8e0a2c4d-7f9b-4d1e-9c3a-6e8f0a2c4d7b",
			steps: func(p, d string) []any {
				return plan(p, d, version(d, 1), sql(`analyze select setval('merge_window_queue_requests', 42)`))
			},
			sequence: "merge_window_queue_requests",
			code:     1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: syntax error at or near "analyze"`},
		},
		{
			name: "a select step", project: "SEL", document: "6d8f0b2c-5e7a-4c9d-9b1f-4d6f8b0c2e5a",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1), sql(`select 1`)) },
			code:  1, says: []string{"step 5, a statement: SELECT 1 is not an insert, an update or a delete; nothing of the plan is written"},
		},
		{
			// Sent unprepared with no parameter, the step's $1 reaches Postgres, which refuses the Bind
			// that supplies none. A mode that prepares or describes the step first would have pgx
			// refuse it on the client instead, an error that is not the server's answer (exit 3).
			name: "a step that holds a parameter", project: "PRM", document: "a8b97415-308d-4b04-a4d8-22cef09aa118",
			steps: func(p, d string) []any {
				return plan(p, d, version(d, 1), sql(`insert into projects (key, name, default_assignee) values ($1, 'Parameter', 'a@example.test')`))
			},
			code: 1, says: []string{`step 5, a statement: its explain failed, so it did not run: ERROR: bind message supplies 0 parameters, but prepared statement "" requires 1`, "nothing of the plan is written"},
		},
		{
			name: "an insert step whose reply is lost", project: "LST", document: "3a5c7e9b-2d4f-4a6c-8e1b-3d5f7a9c1e2d",
			steps:       func(p, d string) []any { return plan(p, d, version(d, 1), sql(lost)) },
			loseReplyTo: lost,
			code:        3, says: []string{"step 5, a statement: ", "the database may hold part or all of the plan"},
		},
		{
			name: "a statement that inserts a version", project: "VER", document: "4d6b8f0a-3e5c-4a9d-9f4b-6c8d0e2a4b53",
			steps: func(p, d string) []any {
				return plan(p, d, sql(`insert into artifact_versions (artifact_id, number, markdown) values ('`+d+`', 1, 'Whole, with no form row')`))
			},
			code: 1, says: []string{"artifact_versions was written outside Insert: the transaction's counts there are 1 inserted, 0 updated and 0 deleted, where 0 versions written through Insert make 0 inserts and nothing else"},
		},
		{
			name: "a statement that updates a form row", project: "FRM", document: "5e7c9a1b-4f6d-4b0e-8a5c-7d9e1f3b5c64",
			steps: func(p, d string) []any {
				return plan(p, d, version(d, 1), sql(`update artifact_version_forms set schema_version = schema_version + 1
					where version_id in (select id from artifact_versions where artifact_id = '`+d+`')`))
			},
			code: 1, says: []string{"artifact_version_forms was written outside Insert: the transaction's counts there are 1 inserted, 1 updated and 0 deleted, where 1 versions written through Insert make 1 inserts and nothing else"},
		},
		{
			name: "a load whose session counts no writes", project: "TRC", document: "7e9a1c3d-6f8b-4d0e-8c2a-5e7a9c1d3f6b",
			steps: func(p, d string) []any {
				return plan(p, d, sql(`insert into artifact_versions (artifact_id, number, markdown) values ('`+d+`', 1, 'Whole, with no form row')`))
			},
			trackCountsOff: true,
			code:           1, says: []string{"the version tables' writes cannot be checked: track_counts is off"},
		},
		{
			name: "a commit whose answer is an error", project: "DFR", document: "6f8d0b2c-5a7e-4c1f-9b6d-8e0f2a4c6d75",
			steps: func(p, d string) []any { return plan(p, d, sql(`insert into load_deferred values (1), (1)`)) },
			code:  3, says: []string{"commit the load: ERROR: duplicate key value violates unique constraint"},
		},
		{
			name: "a version table named only in a string literal", project: "LIT", document: "7a9e1c3d-6b8f-4d2a-8c7e-9f1a3b5d7e86",
			steps: func(p, d string) []any {
				return plan(p, d, sql(`update issues set title = 'Where artifact_versions and artifact_version_forms keep each version' where key = '`+p+`-1'`),
					version(d, 1))
			},
			code: 0, says: []string{"load-card-corpus: statements=4 versions=1, in one transaction"},
			kept: [3]int{1, 1, 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			loadURL := databaseURL
			if row.loseReplyTo != "" {
				loadURL = loseReplyTo(t, databaseURL, row.loseReplyTo)
			}
			if row.trackCountsOff {
				var superuser bool
				if err := database.Pool.QueryRow(ctx, "select rolsuper from pg_roles where rolname = current_user").Scan(&superuser); err != nil {
					t.Fatalf("read whether the test's login is a superuser: %v", err)
				}
				if !superuser {
					testdb.SkipOutsideCI(t, "the test's login is no superuser, and only a superuser may turn track_counts off")
				}
				target, err := url.Parse(loadURL)
				if err != nil {
					t.Fatalf("parse the test database's URL: %v", err)
				}
				query := target.Query()
				// No space after -c: pgx reads the + that Encode writes for a space as a +.
				query.Set("options", "-ctrack_counts=off")
				target.RawQuery = query.Encode()
				loadURL = target.String()
			}
			sequenceValue := func() string {
				var value string
				if err := database.Pool.QueryRow(ctx, `select coalesce(pg_sequence_last_value($1::regclass)::text, 'never called')`, row.sequence).Scan(&value); err != nil {
					t.Fatalf("read the sequence %s: %v", row.sequence, err)
				}
				return value
			}
			var sequenceBefore string
			if row.sequence != "" {
				sequenceBefore = sequenceValue()
			}
			// A step that hangs fails the row at this deadline rather than holding the test.
			rowCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			var out, errOut bytes.Buffer
			code := loadCardCorpus(rowCtx, []string{writeLoadPlan(t, row.steps(row.project, row.document))}, loadURL, &out, &errOut)
			said := out.String() + errOut.String()
			if code != row.code {
				t.Errorf("load-card-corpus exited %d, want %d:\n%s", code, row.code, said)
			}
			for _, words := range row.says {
				if !strings.Contains(said, words) {
					t.Errorf("load-card-corpus exited %d without saying %q:\n%s", code, words, said)
				}
			}
			var kept [3]int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from projects where key = $1),
				       (select count(*) from artifacts where id = $2),
				       (select count(*) from artifact_versions where artifact_id = $2)`, row.project, row.document).Scan(&kept[0], &kept[1], &kept[2]); err != nil {
				t.Fatalf("read what the plan left: %v", err)
			}
			if kept != row.kept {
				t.Errorf("the plan left %v of its projects, documents and versions, want %v", kept, row.kept)
			}
			if row.sequence != "" {
				if after := sequenceValue(); after != sequenceBefore {
					t.Errorf("the sequence %s moved from %s to %s", row.sequence, sequenceBefore, after)
				}
			}
		})
	}
}

// loseReplyTo starts a proxy to the Postgres server databaseURL names and answers the URL that
// reaches the server through it. The proxy passes each connection through, but once a client sends
// statement in a Parse message, as load-card-corpus sends a plan's statement, it drops what the
// server sends from then on and, once the server is ready for the next query, so the statement has
// run, closes the client's connection: the statement takes effect in the server, and its reply is
// lost.
func loseReplyTo(t *testing.T, databaseURL, statement string) string {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil || target.Host == "" {
		t.Fatalf("the test database's URL names no host to proxy: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go passLosingReply(client, target.Host, statement)
		}
	}()
	proxied := *target
	proxied.Host = listener.Addr().String()
	query := proxied.Query()
	// The proxy reads the protocol's messages, which TLS would hide.
	query.Set("sslmode", "disable")
	proxied.RawQuery = query.Encode()
	return proxied.String()
}

// passLosingReply carries one connection of loseReplyTo's proxy between client and the server at
// address.
func passLosingReply(client net.Conn, address, statement string) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", address)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	var losing atomic.Bool
	answered := make(chan struct{})
	go func() {
		// Closing the client once the server's side ends lets a client waiting for the server to
		// hang up, as pgconn's cancel request does for up to 15 s, see it at once.
		defer func() {
			_ = client.Close()
			close(answered)
		}()
		reader := bufio.NewReader(server)
		for {
			message, err := readPostgresMessage(reader, true)
			if err != nil {
				return
			}
			if losing.Load() {
				if message[0] == 'Z' {
					return
				}
				continue
			}
			if _, err := client.Write(message); err != nil {
				return
			}
		}
	}()
	reader := bufio.NewReader(client)
	startup, err := readPostgresMessage(reader, false)
	if err != nil {
		return
	}
	if _, err := server.Write(startup); err != nil {
		return
	}
	for {
		message, err := readPostgresMessage(reader, true)
		if err != nil {
			return
		}
		if message[0] == 'P' {
			// A Parse message's body is the statement's name and its text, each ended by a zero byte.
			parts := bytes.SplitN(message[5:], []byte{0}, 3)
			if len(parts) == 3 && string(parts[1]) == statement {
				losing.Store(true)
			}
		}
		if _, err := server.Write(message); err != nil {
			return
		}
		if losing.Load() && message[0] == 'S' {
			<-answered
			return
		}
	}
}

// readPostgresMessage reads one message of the Postgres protocol: a type byte, where typed, then a
// length that counts itself, then the body. Only the startup message has no type byte.
func readPostgresMessage(reader *bufio.Reader, typed bool) ([]byte, error) {
	head := 4
	if typed {
		head = 5
	}
	message := make([]byte, head)
	if _, err := io.ReadFull(reader, message); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(message[head-4:])
	if length < 4 {
		return nil, fmt.Errorf("a message whose length is %d", length)
	}
	body := make([]byte, length-4)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}
	return append(message, body...), nil
}

func quotedOrNull(text *string) string {
	if text == nil {
		return "null"
	}
	return strconv.Quote(*text)
}
