package ompsessions

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestListReadsOnlyThePathAndTitleColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, admin := repairDatabase(t, "legion_ompsessions_list")
	written := podFolder + "/2026-11-20T08-00-00-000Z_written.jsonl"
	unsourced := podFolder + "/2026-11-21T08-00-00-000Z_unsourced.jsonl"
	for _, seed := range []struct {
		sql       string
		arguments []any
	}{
		{"INSERT INTO public.omp_session_files (path, content, mtime_ms, title, title_source, byte_len) VALUES ($1, '', $2, $3, 'auto', $4)",
			[]any{written, podSessionWritten, "Legion tester · INFRA-204", len(describedSession)}},
		{"INSERT INTO public.omp_session_files_parts (path, start_offset, content) VALUES ($1, 0, $2)", []any{written, describedSession}},
		{"INSERT INTO public.omp_session_files (path, content, mtime_ms, title, byte_len) VALUES ($1, $2, $3, $4, $5)",
			[]any{unsourced, podSession, podSessionWritten, "Legion reviewer · INFRA-205", len(podSession)}},
	} {
		if _, err := admin.Exec(ctx, seed.sql, seed.arguments...); err != nil {
			t.Fatal(err)
		}
	}
	_, roleURL := testLogin(t, admin, dsn, "legion_ompsessions_list_columns", "GRANT SELECT (path, title, title_source) ON public.omp_session_files TO %s")
	conn, err := ConnectURL(ctx, roleURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	listed, err := List(ctx, conn)
	if err != nil {
		t.Fatalf("List as a login that may read only path, title and title_source = %v; want every session", err)
	}
	want := []Listed{
		{Path: podSessionFile},
		{Path: written, Title: "Legion tester · INFRA-204", TitleSource: "auto", Titled: true},
		{Path: unsourced, Title: "Legion reviewer · INFRA-205", Titled: true},
	}
	if !slices.Equal(listed, want) {
		t.Errorf("List = %+v; want %+v", listed, want)
	}
}

func TestListOfADatabaseWithoutTheTableIsEmpty(t *testing.T) {
	t.Parallel()
	conn, _ := connect(t)
	if listed, err := List(context.Background(), conn); err != nil || listed != nil {
		t.Errorf("List before any table = %+v, %v; want no session and no error", listed, err)
	}
}

func TestDescribeHeadReadsTheTitleAndHeaderOfASessionByItsPath(t *testing.T) {
	t.Parallel()
	conn, dsn := connect(t)
	ctx := context.Background()
	const path = "/s/omp.jsonl"
	if _, found, err := DescribeHead(ctx, conn, path); err != nil || found {
		t.Fatalf("DescribeHead before any table = found %t, %v; want no session and no error", found, err)
	}
	if err := CreateTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if err := Replace(ctx, conn, path, Absent, []byte(describedSession), time.Now()); err != nil {
		t.Fatal(err)
	}
	var contentLen, parts int
	if err := connectFor(t, dsn).QueryRow(ctx, "SELECT length(content), (SELECT count(*) FROM omp_session_files_parts WHERE path = $1) FROM omp_session_files WHERE path = $1",
		path).Scan(&contentLen, &parts); err != nil {
		t.Fatal(err)
	}
	if contentLen != 0 || parts == 0 {
		t.Fatalf("Replace left %d characters in the row's content and %d parts; want none and the session in parts", contentLen, parts)
	}
	got, found, err := DescribeHead(ctx, conn, path)
	want := Description{Title: "Legion tester · INFRA-204", TitleSource: "auto", ID: "0001", Timestamp: "2026-10-26T00:00:00.000Z",
		Cwd: "/work", ParentSession: "/sessions/parent.jsonl"}
	if err != nil || !found || got != want {
		t.Errorf("DescribeHead of a row Oh My Pi wrote = %+v, found %t, %v; want %+v", got, found, err, want)
	}
	if _, found, err := DescribeHead(ctx, conn, "/s/other.jsonl"); err != nil || found {
		t.Errorf("DescribeHead of a path the table does not hold = found %t, %v; want no session and no error", found, err)
	}
}
