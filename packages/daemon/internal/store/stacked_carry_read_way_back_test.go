package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// stackedCarryReadWayBackSQL is the procedure's executable artifact, shared with operators.
const stackedCarryReadWayBackSQL = "stacked_carry_read_way_back.sql"

// The way back of the release that reads whether a stacked change reached the default branch
// deletes each queued stacked_carry_read row of the project that rolls back, the kind the release
// before decodes in no lane, and no other row. The rows here are this release's
// (record.NewOutboxRow): a stacked carry read and a notice of LEGION, and the same of OTHER, whose
// daemon stays on this release. After the procedure LEGION holds no stacked carry read and keeps its
// notice, and OTHER's rows stand as queued. A second run changes nothing.
func TestTheStackedCarryReadWayBackDeletesOnlyItsProjectsReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	read := record.StackedCarryRead{Repo: "acme/widgets", Branch: "legion/LEGION-2", Base: "legion/LEGION-1.b", After: at.Add(-time.Hour),
		Commit: "1111111111111111111111111111111111111111", Number: 45, Head: "2222222222222222222222222222222222222222"}
	notice := record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: "architect", Reason: "The change is on legion/LEGION-1.b."}
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, q := range []struct {
		issue   string
		payload record.OutboxPayload
	}{
		{"LEGION-2", read}, {"LEGION-2", notice}, {"OTHER-7", read}, {"OTHER-7", notice},
	} {
		row, err := record.NewOutboxRow(q.issue, q.payload, at)
		if err != nil {
			t.Fatalf("queue the %T of %s: %v", q.payload, q.issue, err)
		}
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '')`, string(row.Kind), row.Issue, row.Payload, row.NextAt); err != nil {
			t.Fatalf("insert the %T of %s: %v", q.payload, q.issue, err)
		}
	}
	rows := func() []string {
		t.Helper()
		read, err := store.Pool().Query(ctx, `select issue || ' ' || kind from outbox order by id`)
		if err != nil {
			t.Fatalf("read the outbox: %v", err)
		}
		got, err := pgx.CollectRows(read, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the outbox: %v", err)
		}
		return got
	}
	queued := []string{"LEGION-2 stacked_carry_read", "LEGION-2 notice", "OTHER-7 stacked_carry_read", "OTHER-7 notice"}
	if got := rows(); !reflect.DeepEqual(got, queued) {
		t.Fatalf("the outbox before the way back = %v, want %v: nothing to compare", got, queued)
	}

	// psql sends each completed statement on one connection and closes it on error. Sending the
	// whole file in one simple-protocol request would give it an implicit transaction.
	sql := procedureSQL(t, stackedCarryReadWayBackSQL, "LEGION")
	runWayBack := func() error {
		conn := otherSession(t, store, "stacked carry read way back")
		defer func() {
			closeCtx, cancel := testwait.TeardownContext(t)
			defer cancel()
			_ = conn.Close(closeCtx)
		}()
		for statement := range strings.SplitAfterSeq(sql, ";\n") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := conn.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
		}
		return nil
	}
	want := []string{"LEGION-2 notice", "OTHER-7 stacked_carry_read", "OTHER-7 notice"}
	for run := 1; run <= 2; run++ {
		if err := runWayBack(); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := rows(); !reflect.DeepEqual(got, want) {
			t.Errorf("run %d: the outbox after the way back for LEGION = %v, want %v", run, got, want)
		}
	}
}
