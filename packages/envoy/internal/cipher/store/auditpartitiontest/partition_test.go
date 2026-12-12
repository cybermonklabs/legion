package auditpartitiontest

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

// TestATupleChangeDisclosesNoRowContent: tupleChange, whose lines keptProblems and the retention
// scenario report and the runtime driver keeps as evidence, holds nothing of either row it
// compares. Both the row as it was and the row as it reads now hold caller text, and the line
// holds neither.
func TestATupleChangeDisclosesNoRowContent(t *testing.T) {
	t.Parallel()
	was := auditTuple{relation: 16401, ctid: "(0,3)", xmin: "812", row: `{"id":7,"detail":{"reason":"old-caller-text-sentinel"}}`}
	got := auditTuple{relation: 16500, ctid: "(2,1)", xmin: "913", row: `{"id":7,"detail":{"reason":"new-caller-text-sentinel"}}`}
	line := tupleChange(auditTupleKey{generation: "fixture-generation", at: time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC), id: 7}, got, was)
	for _, payload := range []string{was.row, got.row, "old-caller-text-sentinel", "new-caller-text-sentinel"} {
		if strings.Contains(line, payload) {
			t.Errorf("tupleChange answered %q, which holds %q of a compared row", line, payload)
		}
	}
}

// TestTupleSnapshotsKeepRepeatedNumericIDs compares real database snapshots around appends.
// No retained row is removed or changed to make an identity absent from an older snapshot.
func TestTupleSnapshotsKeepRepeatedNumericIDs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	databaseURL := expandedURL(t)
	st := openAuditStore(t, databaseURL)
	var initial uuid.UUID
	if err := st.Pool.QueryRow(ctx, `select active from audit_generation_registry`).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2001, 2, 3, 4, 5, 6, 123456000, time.UTC)
	// Insert a non-UTC representation of the same instant, and make time order differ from ID
	// order so the public evidence must retain its existing numeric-ID order.
	repeatedID := insertAuditAt(t, ctx, st.Pool, at.In(time.FixedZone("fixture", 14*60*60)), "fixture:repeated")
	uniqueID := insertAuditAt(t, ctx, st.Pool, at.Add(-time.Hour), "fixture:unique")
	original := Capture(t, ctx, st.Pool)
	source := ReadTuples(t, ctx, st.Pool)
	if len(source.rows) != 2 || !source.Equal(Tuples{original.before.tuples}) {
		t.Fatal("Capture and ReadTuples did not retain both original rows with their complete tuples")
	}
	sourceIdentities := original.Identities(t)
	if !slices.Equal(sourceIdentities, source.Identities(t)) || len(sourceIdentities) != 2 {
		t.Fatal("Snapshot and Tuples did not enumerate the same two original identities")
	}
	if sourceIdentities[0].ID != repeatedID || sourceIdentities[1].ID != uniqueID {
		t.Fatalf("original identity IDs are %d, %d, want %d, %d", sourceIdentities[0].ID, sourceIdentities[1].ID, repeatedID, uniqueID)
	}

	// The shared fixture path is relative to store, where its existing callers run.
	Apply(t, databaseURL, filepath.Join("..", conversionFile), "")
	all := ReadTuples(t, ctx, st.Pool)
	if !source.Equal(all) {
		t.Fatal("the isolated conversion changed an original row's bytes or physical coordinates")
	}
	fresh := uuid.New()
	for _, sample := range []struct {
		name   string
		at     time.Time
		rotate bool
	}{
		{"same generation, different time", at.Add(time.Microsecond), false},
		{"different generation and time", at.Add(2 * time.Microsecond), true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			held, err := st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(ctx)
			before := ReadTuples(t, ctx, held) // Establish the snapshot before the append.
			if !all.Equal(before) {
				t.Fatal("independent snapshots of the same retained rows are not equal")
			}
			if sample.rotate {
				if rotation, err := store.RotateAuditGeneration(ctx, st, fresh); err != nil || rotation.Result != store.Rotated {
					t.Fatalf("rotate the isolated audit generation: %+v, %v", rotation, err)
				}
			}
			if id := insertAuditAt(t, ctx, st.Pool, sample.at, "fixture:repeated", repeatedID); id != repeatedID {
				t.Fatalf("the repeated-ID fixture wrote ID %d, want %d", id, repeatedID)
			}
			current := ReadTuples(t, ctx, st.Pool)
			older := ReadTuples(t, ctx, held)
			if !before.Equal(older) {
				t.Fatal("the repeatable-read snapshot changed after another transaction appended")
			}
			if older.Equal(current) || current.Equal(older) {
				t.Fatal("snapshots compared equal despite one lacking a retained full identity")
			}
			if len(current.rows) != len(before.rows)+1 {
				t.Fatalf("the append left %d captured rows, want %d; a repeated numeric ID overwrote another identity", len(current.rows), len(before.rows)+1)
			}
			for key, tuple := range before.rows {
				if got := current.rows[key]; got != tuple {
					t.Error(tupleChange(key, got, tuple))
				}
			}
			if !current.Equal(ReadTuples(t, ctx, st.Pool)) {
				t.Fatal("independent full snapshots lost row bytes or physical coordinates")
			}
			requireKept(t, ctx, st.Pool, original.before)
			all = current
		})
	}

	want := []auditTupleKey{
		{generation: initial.String(), at: at, id: repeatedID},
		{generation: initial.String(), at: at.Add(time.Microsecond), id: repeatedID},
		{generation: fresh.String(), at: at.Add(2 * time.Microsecond), id: repeatedID},
		{generation: initial.String(), at: at.Add(-time.Hour), id: uniqueID},
	}
	identities := all.Identities(t)
	if len(all.rows) != len(want) || len(identities) != len(want) {
		t.Fatalf("the full snapshot and public evidence hold %d and %d rows, want %d", len(all.rows), len(identities), len(want))
	}
	for i, key := range want {
		tuple, ok := all.rows[key]
		if !ok {
			t.Fatalf("the full snapshot lacks identity %s/%s/%d", key.generation, key.at.Format(time.RFC3339Nano), key.id)
		}
		got := identities[i]
		if got.Generation != key.generation || got.ID != key.id || got.Relation != tuple.relation || got.CTID != tuple.ctid || got.Xmin != tuple.xmin {
			t.Errorf("public identity %d is %+v, want generation %s, ID %d and the captured physical coordinates", i, got, key.generation, key.id)
		}
	}
	if !slices.Equal(identities, ReadTuples(t, ctx, st.Pool).Identities(t)) {
		t.Fatal("independent snapshots enumerate public identities in different orders")
	}
}

// TestTemporaryNumericGiSTUsesAllFourDefinitions holds the semantic matcher to
// PostgreSQL's column/expression output, including its quoted bigint spelling.
// The database inventory separately requires the gist access method and visits
// the parent and every pg_inherits child.
func TestTemporaryNumericGiSTUsesAllFourDefinitions(t *testing.T) {
	t.Parallel()
	for _, sample := range []struct {
		name string
		keys []string
		want bool
	}{
		{"reviewed expressions", []string{"at", "id", "(id >> 32)", "(id & 4294967295::bigint)"}, true},
		{"deparsed bigint", []string{"at", "id", "((id >> 32))", "((id & '4294967295'::bigint))"}, true},
		{"missing expressions", []string{"at", "id"}, false},
		{"wrong column order", []string{"id", "at", "(id >> 32)", "(id & 4294967295::bigint)"}, false},
		{"wrong high component", []string{"at", "id", "(id >> 31)", "(id & 4294967295::bigint)"}, false},
		{"wrong low component", []string{"at", "id", "(id >> 32)", "(id & 4294967294::bigint)"}, false},
		{"wrong low operator", []string{"at", "id", "(id >> 32)", "(id | 4294967295::bigint)"}, false},
		{"different source expression", []string{"at", "id", "(request_id >> 32)", "(id & 4294967295::bigint)"}, false},
		{"extra key", []string{"at", "id", "(id >> 32)", "(id & 4294967295::bigint)", "source_generation"}, false},
		{"different expression grouping", []string{"at", "id", "(id >> (32 + 1))", "(id & 4294967295::bigint)"}, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if got := temporaryNumericGiST(sample.keys); got != sample.want {
				t.Errorf("temporary numeric GiST meaning for %q: got %t, want %t", sample.keys, got, sample.want)
			}
		})
	}
}
