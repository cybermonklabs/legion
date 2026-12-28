package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"
)

// Each head check of the daemon's store must take exactly the heads commitid.Valid takes.
// Each check, as the store holds it (pg_get_constraintdef), is copied onto a temporary table of
// the columns it reads, and a row of each probe head is inserted there: lower-case hex of every
// length from 0 to headProbeDigits, and for each of the two empty trees, written out here, that
// id in upper case, with a `g` or a `-` in place of its last digit and with a trailing newline.
// No probe is read from commitid's table, so a length the table drops or gains is probed all the
// same. A row is taken exactly where commitid.Valid takes its head, so a check that drifts from
// the Go value, in either direction, fails.
func TestEachStoredHeadCheckTakesExactlyTheCommitIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const headProbeDigits = 130
	var heads []string
	for n := 0; n <= headProbeDigits; n++ {
		heads = append(heads, strings.Repeat("a", n))
	}
	for _, id := range []string{
		"4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		"6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321",
	} {
		last := len(id) - 1
		heads = append(heads, id, strings.ToUpper(id), id[:last]+"g", id[:last]+"-", id+"\n")
	}
	conn := openWayBackConn(t, store).conn
	for _, tc := range []struct {
		table, check, columns, insert string
	}{
		{table: "defects", check: "defects_check", columns: "kind text, head text", insert: "insert into copied (kind, head) values ('defect', $1)"},
		{table: "review_assignments", check: "review_assignments_head_check", columns: "head text", insert: "insert into copied (head) values ($1)"},
		{table: "submitted_reviews", check: "submitted_reviews_head_check", columns: "head text", insert: "insert into copied (head) values ($1)"},
	} {
		t.Run(tc.check, func(t *testing.T) {
			var definition string
			if err := conn.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
				where conrelid = $1::regclass and conname = $2`, tc.table, tc.check).Scan(&definition); err != nil {
				t.Fatalf("read %s of %s: %v", tc.check, tc.table, err)
			}
			if _, err := conn.Exec(ctx, "create temporary table copied ("+tc.columns+", constraint copied_check "+definition+")"); err != nil {
				t.Fatalf("copy %s (%s) onto a temporary table: %v", tc.check, definition, err)
			}
			defer func() {
				if _, err := conn.Exec(ctx, "drop table copied"); err != nil {
					t.Fatalf("drop the temporary table: %v", err)
				}
			}()
			for _, head := range heads {
				_, err := conn.Exec(ctx, tc.insert, head)
				if taken, valid := err == nil, commitid.Valid(head); taken != valid || !taken && !refusedBy(err, "23514", "copied_check") {
					t.Errorf("%s (%s) on the head %q: %v; want it taken exactly where commitid.Valid takes it (%t)", tc.check, definition, head, err, valid)
				}
			}
		})
	}
}
