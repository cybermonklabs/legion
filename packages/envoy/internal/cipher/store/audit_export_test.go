package store

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// appendCommitted appends credential's token login in a transaction of its own and commits it.
func appendCommitted(t *testing.T, s *Store, credential string) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := AppendAudit(ctx, tx, loginEvent(credential)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// exportCursorRow is generation's progress row as the table holds it.
func exportCursorRow(t *testing.T, s *Store, generation uuid.UUID) string {
	t.Helper()
	var phase, xact, lastID, object string
	if err := s.Pool.QueryRow(context.Background(), `select phase, coalesce(xact_id::text, '-'), last_id::text, coalesce(confirmed_object, '-') || ':' || coalesce(confirmed_object_generation::text, '-')
		from audit_export_cursor where source_generation = $1`, generation).Scan(&phase, &xact, &lastID, &object); err != nil {
		t.Fatal(err)
	}
	return phase + ":" + xact + ":" + lastID + ":" + object
}

// TestAnAuditExportCompareAndSetLoserChangesNothing: two exporters advance one generation from
// the same committed cursor. The first moves it, with the object it confirmed; the second, which
// names the old cursor, loses, answers false and changes nothing, and an advance from the cursor
// that now stands wins. No other generation's progress row moves.
func TestAnAuditExportCompareAndSetLoserChangesNothing(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	pool, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sealed := readGenerations(t, s).Active
	fresh := uuid.New()
	if _, err := RotateAuditGeneration(ctx, s, fresh); err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{"one", "two"} {
		appendCommitted(t, s, credential)
	}
	generation := audit.SourceGeneration(fresh)
	found := testwait.Until(t, "both rows below the snapshot's xmin", func() (AuditExportDiscovery, bool) {
		found, err := DiscoverAuditExport(ctx, pool, generation, 10, nil)
		return found, err == nil && len(found.Candidates) == 2
	})
	start, one, two := found.Cursor, found.Candidates[0].Cursor, found.Candidates[1].Cursor
	if start != audit.GenerationStart(generation) {
		t.Fatalf("a fresh generation's cursor is %s; want its start", start.Position())
	}
	sealedBefore := exportCursorRow(t, s, sealed)

	if won, err := AdvanceAuditExport(ctx, pool, start, one, "audit/v1/first.ndjson", 7); err != nil || !won {
		t.Fatalf("the first advance: %v, %v; want it to win", won, err)
	}
	afterFirst := exportCursorRow(t, s, fresh)
	want := "xid:" + strconv.FormatUint(one.XactID, 10) + ":" + strconv.FormatInt(one.AuditID, 10) + ":audit/v1/first.ndjson:7"
	if afterFirst != want {
		t.Fatalf("after the first advance the progress row reads %s; want %s", afterFirst, want)
	}
	if won, err := AdvanceAuditExport(ctx, pool, start, two, "audit/v1/second.ndjson", 9); err != nil || won {
		t.Fatalf("an advance from the old cursor: %v, %v; want it to lose", won, err)
	}
	if got := exportCursorRow(t, s, fresh); got != afterFirst {
		t.Fatalf("the losing advance changed the progress row to %s", got)
	}
	reloaded, err := DiscoverAuditExport(ctx, pool, generation, 10, nil)
	if err != nil || reloaded.Cursor != one {
		t.Fatalf("the loser reloads %s, %v; want the winner's %s", reloaded.Cursor.Position(), err, one.Position())
	}
	if won, err := AdvanceAuditExport(ctx, pool, reloaded.Cursor, two, "audit/v1/second.ndjson", 9); err != nil || !won {
		t.Fatalf("an advance from the reloaded cursor: %v, %v; want it to win", won, err)
	}
	if got := exportCursorRow(t, s, sealed); got != sealedBefore {
		t.Fatalf("advancing one generation moved another's progress row from %s to %s", sealedBefore, got)
	}
}

// TestAnActiveCursorAheadOfTheDatabaseStopsOnlyWhileItIsActive: an active generation whose
// committed cursor names a transaction at or above the snapshot's xmax, as a restore without a
// rotation leaves it, is refused with ErrAuditExportCursorAhead; once a rotation seals that
// generation its cursor takes no horizon of this history, and discovery reads it without a
// refusal.
func TestAnActiveCursorAheadOfTheDatabaseStopsOnlyWhileItIsActive(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	pool, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	active := readGenerations(t, s).Active
	mustExec(t, s.Pool, `update audit_export_cursor set phase = 'xid', xact_id = (pg_current_xact_id()::text::bigint + 1000000)::text::xid8, last_id = 5 where source_generation = $1`, active)
	if _, err := DiscoverAuditExport(ctx, pool, audit.SourceGeneration(active), 10, nil); !errors.Is(err, ErrAuditExportCursorAhead) {
		t.Fatalf("an active cursor ahead of the database: %v; want ErrAuditExportCursorAhead", err)
	}
	if _, err := RotateAuditGeneration(ctx, s, uuid.New()); err != nil {
		t.Fatal(err)
	}
	found, err := DiscoverAuditExport(ctx, pool, audit.SourceGeneration(active), 10, nil)
	if err != nil || !found.Sealed || len(found.Candidates) != 0 {
		t.Fatalf("the sealed generation's discovery: sealed %t, %d candidates, %v; want it read without a refusal", found.Sealed, len(found.Candidates), err)
	}
}
