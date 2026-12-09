package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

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
	if err := AppendAudit(ctx, tx, nil, loginEvent(credential)); err != nil {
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

// TestAnActiveCursorMustNameItsAnchorRow: an active generation's start cursor, and a cursor that
// names one of its committed rows, discover without a refusal. A cursor below the snapshot's xmax
// that names no row of the generation, in the xid phase or the legacy phase, answers
// ErrAuditExportAnchorMissing and no candidate, though committed rows of the generation follow it.
// Once a rotation seals the generation, the same cursor discovers those rows without a refusal, as
// a restored history's sealed cursor may name a row it no longer holds.
func TestAnActiveCursorMustNameItsAnchorRow(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	pool, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	active := readGenerations(t, s).Active
	generation := audit.SourceGeneration(active)
	for _, credential := range []string{"anchor-one", "anchor-two"} {
		appendCommitted(t, s, credential)
	}
	found := testwait.Until(t, "both rows below the snapshot's xmin", func() (AuditExportDiscovery, bool) {
		found, err := DiscoverAuditExport(ctx, pool, generation, 10, nil)
		return found, err == nil && len(found.Candidates) == 2
	})
	if found.Cursor != audit.GenerationStart(generation) {
		t.Fatalf("a fresh generation's cursor is %s; want its start", found.Cursor.Position())
	}
	one, two := found.Candidates[0].Cursor, found.Candidates[1].Cursor
	if won, err := AdvanceAuditExport(ctx, pool, found.Cursor, one, "audit/v1/one.ndjson", 3); err != nil || !won {
		t.Fatalf("advance to the first row: %v, %v", won, err)
	}
	anchored, err := DiscoverAuditExport(ctx, pool, generation, 10, nil)
	if err != nil || anchored.Cursor != one || len(anchored.Candidates) != 1 || anchored.Candidates[0].Cursor != two {
		t.Fatalf("a cursor that names its row: cursor %s, %d candidates, %v; want the second row after it", anchored.Cursor.Position(), len(anchored.Candidates), err)
	}

	oneXact := strconv.FormatUint(one.XactID, 10)
	for _, missing := range []struct {
		name  string
		phase string
		xact  *string
		id    int64
	}{
		{"an xid cursor of a committed transaction with no such row", "xid", &oneXact, one.AuditID + 1_000_000},
		{"a legacy cursor with no such row", "legacy", nil, one.AuditID + 1_000_000},
	} {
		mustExec(t, s.Pool, `update audit_export_cursor set phase = $2, xact_id = $3::text::xid8, last_id = $4 where source_generation = $1`,
			active, missing.phase, missing.xact, missing.id)
		found, err := DiscoverAuditExport(ctx, pool, generation, 10, nil)
		if !errors.Is(err, ErrAuditExportAnchorMissing) || errors.Is(err, ErrAuditExportCursorAhead) || len(found.Candidates) != 0 {
			t.Fatalf("%s: %d candidates, %v; want ErrAuditExportAnchorMissing and none", missing.name, len(found.Candidates), err)
		}
	}

	if _, err := RotateAuditGeneration(ctx, s, uuid.New()); err != nil {
		t.Fatal(err)
	}
	sealed, err := DiscoverAuditExport(ctx, pool, generation, 10, nil)
	if err != nil || !sealed.Sealed || len(sealed.Candidates) != 2 {
		t.Fatalf("the sealed generation's discovery: sealed %t, %d candidates, %v; want both rows without a refusal", sealed.Sealed, len(sealed.Candidates), err)
	}
}

// copyAuditRows writes each row into its generation with the transaction id and audit id its
// cursor names, as a move's restore writes the rows it copies from another history, whose
// transaction counter is not this database's. It is one of audit_writer_test.go's listed
// fixtures, the store's form of auditexport/export_test.go's copyRows: nothing but a restore
// writes those columns, and AppendAudit takes this database's own transaction id.
func copyAuditRows(t *testing.T, s *Store, rows []audit.Cursor) {
	t.Helper()
	for _, row := range rows {
		detail := `{"credential_id":"copied-` + strconv.FormatInt(row.AuditID, 10) + `"}`
		mustExec(t, s.Pool, `insert into audit (id, at, kind, actor, detail, facts, xact_id, source_generation)
			values ($1, $2, 'grant.used', 'launcher:copied', $3::jsonb, '{}'::jsonb, $4::text::xid8, $5)`,
			row.AuditID, time.Now().UTC(), detail, strconv.FormatUint(row.XactID, 10), uuid.UUID(row.Generation))
	}
}

// cursorsOf is each candidate's cursor, in the candidates' order.
func cursorsOf(candidates []AuditExportCandidate) []audit.Cursor {
	cursors := make([]audit.Cursor, len(candidates))
	for i, c := range candidates {
		cursors[i] = c.Cursor
	}
	return cursors
}

// positions is each cursor's position text, for a failure message.
func positions(cursors []audit.Cursor) []string {
	texts := make([]string, len(cursors))
	for i, c := range cursors {
		texts[i] = c.Position()
	}
	return texts
}

// TestTheXidPhaseOrdersTransactionIDsAsNumbers: rows copied from another history into a
// generation a rotation then seals, so that no horizon of this database's counter applies, hold
// transaction ids on both sides of each decimal width (9 and 10, 99 and 100, 999 and 1000, 19
// digits and 20), with audit ids that run against them and are written in neither order.
// Discovery three rows at a time, each page confirmed through its last row before the next, and
// ReadAuditExportRange two rows at a time from the generation's start through its last row, each
// read every row once, in (xact_id, id) order as xid8 compares the ids, which is
// audit.Cursor.Compare's order; and a range from inside transaction 9's rows through inside
// transaction 100's holds exactly the rows between them. Ordered by the ids' decimal text, the
// first page is transaction 10's and 100's rows, and the next page's bound passes over 7's, 9's,
// 11's and 99's.
func TestTheXidPhaseOrdersTransactionIDsAsNumbers(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	pool, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	copied := uuid.New()
	if _, err := RotateAuditGeneration(ctx, s, copied); err != nil {
		t.Fatal(err)
	}
	generation := audit.SourceGeneration(copied)
	row := func(xact uint64, id int64) audit.Cursor {
		return audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: xact, AuditID: id}
	}
	// Transactions 9 and 100 hold two rows each, so the id breaks a tie inside each.
	rows := []audit.Cursor{
		row(100, 900_000_011), row(10, 900_000_001), row(9_999_999_999_999_999_999, 900_000_007), row(9, 900_000_010),
		row(999, 900_000_009), row(7, 900_000_012), row(10_000_000_000_000_000_000, 900_000_005), row(99, 900_000_006),
		row(1000, 900_000_004), row(9, 900_000_003), row(11, 900_000_008), row(100, 900_000_002),
	}
	copyAuditRows(t, s, rows)
	if _, err := RotateAuditGeneration(ctx, s, uuid.New()); err != nil {
		t.Fatal(err)
	}
	want := slices.SortedFunc(slices.Values(rows), audit.Cursor.Compare)

	const page = 3
	var discovered []audit.Cursor
	cursor := audit.GenerationStart(generation)
	for round := range len(rows) + 1 {
		found, err := DiscoverAuditExport(ctx, pool, generation, page, nil)
		if err != nil || !found.Sealed || found.Cursor != cursor || len(found.Candidates) > page {
			t.Fatalf("discovery %d: sealed %t, cursor %s, %d candidates, %v; want the sealed generation read after %s, at most %d rows",
				round, found.Sealed, found.Cursor.Position(), len(found.Candidates), err, cursor.Position(), page)
		}
		if len(found.Candidates) == 0 {
			break
		}
		discovered = append(discovered, cursorsOf(found.Candidates)...)
		last := found.Candidates[len(found.Candidates)-1].Cursor
		if won, err := AdvanceAuditExport(ctx, pool, cursor, last, "audit/v1/page-"+strconv.Itoa(round)+".ndjson", int64(round+1)); err != nil || !won {
			t.Fatalf("confirm discovery %d through %s: %v, %v; want it to win", round, last.Position(), won, err)
		}
		cursor = last
	}
	if !slices.Equal(discovered, want) {
		t.Fatalf("discovery %d rows at a time read %q; want %q", page, positions(discovered), positions(want))
	}

	through := want[len(want)-1]
	var ranged []audit.Cursor
	for from := audit.GenerationStart(generation); from != through && len(ranged) < len(rows); {
		found, err := ReadAuditExportRange(ctx, pool, generation, from, through, 2, nil)
		if err != nil || !found.Sealed || len(found.Candidates) == 0 || len(found.Candidates) > 2 {
			t.Fatalf("the range after %s through %s: sealed %t, %d rows, %v; want the sealed generation's next one or two",
				from.Position(), through.Position(), found.Sealed, len(found.Candidates), err)
		}
		ranged = append(ranged, cursorsOf(found.Candidates)...)
		from = found.Candidates[len(found.Candidates)-1].Cursor
	}
	if !slices.Equal(ranged, want) {
		t.Fatalf("the range two rows at a time read %q; want %q", positions(ranged), positions(want))
	}

	from, to := row(9, 900_000_010), row(100, 900_000_002)
	inside, err := ReadAuditExportRange(ctx, pool, generation, from, to, len(rows), nil)
	between := []audit.Cursor{row(10, 900_000_001), row(11, 900_000_008), row(99, 900_000_006), to}
	if err != nil || !slices.Equal(cursorsOf(inside.Candidates), between) {
		t.Fatalf("the range after %s through %s read %q, %v; want %q", from.Position(), to.Position(), positions(cursorsOf(inside.Candidates)), err, positions(between))
	}
}
