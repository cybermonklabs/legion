package ompsessions

import (
	"context"
	"testing"
	"time"
)

func TestTitlesReadsTheHeaderOfAnOhMyPiWrittenRow(t *testing.T) {
	t.Parallel()
	conn, dsn := connect(t)
	fixture := connectFor(t, dsn)
	ctx := context.Background()
	if err := CreateTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if err := Replace(ctx, conn, "/s/omp.jsonl", Absent, []byte(describedSession), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec(ctx, "UPDATE omp_session_files SET title = 'Legion tester · INFRA-204', title_source = 'auto' WHERE path = '/s/omp.jsonl'"); err != nil {
		t.Fatal(err)
	}
	var contentLen, byteLen int64
	if err := fixture.QueryRow(ctx, "SELECT length(content), byte_len FROM omp_session_files WHERE path = '/s/omp.jsonl'").Scan(&contentLen, &byteLen); err != nil {
		t.Fatal(err)
	}
	if want := int64(len(describedSession)); contentLen != 0 || byteLen != want {
		t.Fatalf("row: length(content)=%d byte_len=%d, want 0 and %d", contentLen, byteLen, want)
	}
	titled, err := Titles(ctx, conn)
	if err != nil || len(titled) != 1 {
		t.Fatalf("Titles = %v, %v", titled, err)
	}
	got := titled[0]
	if got.ID != "0001" || got.Timestamp != "2026-10-26T00:00:00.000Z" || got.ParentSession != "/sessions/parent.jsonl" {
		t.Errorf("Titles of a row Oh My Pi wrote = %+v; want the header's id 0001, its timestamp and its parentSession", got)
	}
}
