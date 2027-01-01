package agenthistory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
)

func TestBackfillRecordsAnOMPSessionOhMyPiItselfWroteToTheTable(t *testing.T) {
	st, dsn := migratedStore(t)
	ctx := context.Background()
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	path := "/home/legion/.omp/agent/sessions/--work--/ses-tester.jsonl"
	tester := token(t, "LEGION-7", claim.RoleTester)
	content := ompSession("ses-tester", "", "", string(tester))
	if err := ompsessions.Replace(ctx, conn, path, ompsessions.Absent, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(ctx, "UPDATE omp_session_files SET title = $1, title_source = 'auto' WHERE path = $2",
		"Legion tester · LEGION-7", path); err != nil {
		t.Fatal(err)
	}

	log := &logs{}
	b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
	if err := b.Table(ctx, conn); err != nil {
		t.Fatal(err)
	}
	got, found, err := st.AgentConversation(ctx, "ses-tester")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("the tester's session Oh My Pi wrote to the table was not recorded; the backfill said: %v", log.lines())
	}
	if got.Token != tester || got.Location != path || !got.StartedAt.Equal(headerTime) {
		t.Errorf("recorded %+v, want the tester's conversation at %s started at %v", got, path, headerTime)
	}
}

func TestBackfillEndsWithTheErrorOfAHeadItCannotRead(t *testing.T) {
	t.Parallel()
	st, dsn := migratedStore(t)
	ctx := context.Background()
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	const path = "/home/legion/.omp/agent/sessions/--work--/ses-tester.jsonl"
	content := ompSession("ses-tester", "Legion tester · LEGION-7", "", string(token(t, "LEGION-7", claim.RoleTester)))
	if _, err := ompsessions.Import(ctx, conn, path, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(ctx, "ALTER TABLE omp_session_files_parts DROP COLUMN start_offset CASCADE"); err != nil {
		t.Fatal(err)
	}
	log := &logs{}
	b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
	if err := b.Table(ctx, conn); err == nil || !strings.Contains(err.Error(), "read the head of session "+path+": ") {
		t.Errorf("the backfill of a table whose heads cannot be read = %v; want the error of the head of %s; it said: %v", err, path, log.lines())
	}
}
