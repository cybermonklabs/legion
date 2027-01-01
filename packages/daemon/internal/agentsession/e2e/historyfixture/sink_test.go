package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var ignored = map[string]map[string]bool{
	"sessions": {"id": true, "root_id": true, "created_at": true, "lease_expires_at": true, "quarantined_at": true},
	"events":   {"session_id": true, "at": true},
}

// A history stored with --copy is the one the log's writes store: every row of every table that
// names the session, column by column, with only ids and timestamps left out. The history holds
// checkpoints, raw provider output and output chunks.
func TestCopyStoresWhatTheLogsWritesStore(t *testing.T) {
	ctx := testwait.Context(t)
	dsnFile := filepath.Join(t.TempDir(), "dsn")
	dsn := testdb.PlainDatabase(t, "historyfixture")
	if err := os.WriteFile(dsnFile, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	history := func(copy bool) uuid.UUID {
		t.Helper()
		sid, err := run(ctx, options{dsnFile: dsnFile, owner: "person:owner@example.com", agent: "worker",
			target: 900 << 10, every: 300 << 10, seed: 7, copy: copy})
		if err != nil {
			t.Fatalf("write the history (copy %v): %v", copy, err)
		}
		return sid
	}
	written, copied := history(false), history(true)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var tables []string
	rows, err := conn.Query(ctx, `select table_name from information_schema.columns
		where table_schema = 'public' and column_name = 'session_id' order by table_name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tables) < 2 {
		t.Fatalf("found the session tables %v, want at least events and output_chunks", tables)
	}
	counts := map[string]int{}
	for _, table := range append([]string{"sessions"}, tables...) {
		key := "session_id"
		if table == "sessions" {
			key = "id"
		}
		a, b := stored(t, conn, table, key, written), stored(t, conn, table, key, copied)
		counts[table] = len(a)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: the log's writes stored %d rows and the copy %d; first difference: %s", table, len(a), len(b), firstDifference(a, b))
		}
	}
	var kinds map[string]int
	if err := conn.QueryRow(ctx, `select jsonb_object_agg(kind, n) from (select kind, count(*) as n from events
		where session_id = $1 group by kind) k`, written).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	var raws int
	if err := conn.QueryRow(ctx, `select count(*) from events where session_id = $1 and raw is not null`, written).Scan(&raws); err != nil {
		t.Fatal(err)
	}
	if kinds["checkpoint"] < 2 || kinds["tool_result"] < 2 || raws == 0 || counts["output_chunks"] == 0 {
		t.Fatalf("the compared history holds %v events, %d with raw output, and %d output chunks: want checkpoints, results, raw output and chunks", kinds, raws, counts["output_chunks"])
	}
	t.Logf("compared %v rows: events %v, %d with raw output", counts, kinds, raws)
}

func stored(t *testing.T, conn *pgx.Conn, table, key string, sid uuid.UUID) []map[string]any {
	t.Helper()
	ctx := testwait.Context(t)
	var executor, incarnation string
	if err := conn.QueryRow(ctx, `select coalesce(body ->> 'executor_id', ''), coalesce(body ->> 'executor_incarnation', '')
		from events where session_id = $1 and kind = 'tool_started' order by seq limit 1`, sid).Scan(&executor, &incarnation); err != nil {
		t.Fatalf("read %s's fixture executor: %v", sid, err)
	}
	if executor == "" || incarnation == "" {
		t.Fatalf("%s's first tool_started names no executor and incarnation", sid)
	}
	rows, err := conn.Query(ctx, `select to_jsonb(t)::text from `+pgx.Identifier{table}.Sanitize()+` t where `+
		pgx.Identifier{key}.Sanitize()+` = $1 order by t`, sid)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		text = strings.NewReplacer(executor, "<executor>", incarnation, "<incarnation>", sid.String(), "<session>").Replace(text)
		var row map[string]any
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			t.Fatal(err)
		}
		for column := range ignored[table] {
			delete(row, column)
		}
		delete(row, "session_id")
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func firstDifference(a, b []map[string]any) string {
	for i := range min(len(a), len(b)) {
		for column, value := range a[i] {
			if !reflect.DeepEqual(value, b[i][column]) {
				return describe(i, column, value, b[i][column])
			}
		}
		for column, value := range b[i] {
			if _, ok := a[i][column]; !ok {
				return describe(i, column, nil, value)
			}
		}
	}
	return "one has more rows"
}

func describe(row int, column string, written, copied any) string {
	short := func(v any) string {
		text, _ := json.Marshal(v)
		if len(text) > 200 {
			return string(text[:200]) + "…"
		}
		return string(text)
	}
	return "row " + strconv.Itoa(row) + ", column " + column + ": written " + short(written) + ", copied " + short(copied)
}

func TestCopyRejectsExpiredLease(t *testing.T) {
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "expiredcopy")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	sid := uuid.New()
	if _, err := conn.Exec(ctx, `create table sessions(id uuid primary key, lease_epoch bigint, lease_expires_at timestamptz, head_seq bigint, checkpoint_seq bigint); create table copied(seq bigint)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `insert into sessions values($1, 7, clock_timestamp()+interval '1 hour', 3, 2)`, sid); err != nil {
		t.Fatal(err)
	}
	var w writer
	s, err := newCopySink(ctx, dsn, sid, w.owner, 7, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if _, err := s.tx.Exec(ctx, `insert into copied values(4); update sessions set lease_expires_at=clock_timestamp()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	s.head, s.checkpoint = 4, 4
	if err := s.commit(); err == nil || !strings.Contains(err.Error(), "lost lease") {
		t.Fatalf("commit = %v", err)
	}
	if err := s.tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var head, checkpoint, rows int
	if err := conn.QueryRow(ctx, `select head_seq, checkpoint_seq, (select count(*) from copied) from sessions where id=$1`, sid).Scan(&head, &checkpoint, &rows); err != nil {
		t.Fatal(err)
	}
	if head != 3 || checkpoint != 2 || rows != 0 {
		t.Fatalf("head=%d checkpoint=%d copied=%d", head, checkpoint, rows)
	}
}
