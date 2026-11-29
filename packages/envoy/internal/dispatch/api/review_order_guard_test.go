//go:build !race

// The guard is static, as lock_level_test.go's is and for the reason given there: it reads the
// module's source, so the race detector adds nothing to it.

package api

import (
	"testing"
)

// TestEveryReviewReadOrdersByReviewOrder enforces, over the whole module, what
// docs/review_order_plan_test.go enforces over the three reads it explains: a statement that
// reads artifact_reviews and orders its rows orders them by model.ReviewOrder, the order the
// reviews' events committed. artifact_reviews.created_at is its transaction's start and its id is
// random, so `created_at desc, id desc` returns a review that committed first ahead of one that
// committed after it - an approval committed while a version write was open ahead of the
// approval that write's own carry made, for one - and a reader of the newest review then reads
// the wrong verdict. Migration 0120 added event_seq and ReviewOrder for that, and this test
// exists because the plan test could not catch a read written outside the docs package, as
// api.newestReviewAsApproval first was.
//
// The scan is requireEveryReviewReadOrdersByReviewOrder (review_order_scan_test.go), which says
// what it reaches. c-carried-from's TestACarriedReviewNamesTheVersionItCarriesFrom runs it too,
// since that check's run starts no test of this file.
func TestEveryReviewReadOrdersByReviewOrder(t *testing.T) {
	t.Parallel()
	requireEveryReviewReadOrdersByReviewOrder(t)
}

// The guard reads the order of a statement written as the repository writes one - several raw
// string lines spliced with the ReviewOrder constant - and refuses the order migration 0120
// replaced, whether the clause sits in the same literal as the table or in another, and an order
// that keeps ReviewOrder's leading term alone.
func TestTheReviewOrderGuardReadsBothOrders(t *testing.T) {
	t.Parallel()
	right := "select id from artifact_reviews where artifact_id = $1 order by " +
		"event_seq desc nulls last, created_at desc, artifact_reviews.id desc limit 1"
	wrong := "select id from artifact_reviews where artifact_id = $1 order by created_at desc, id desc limit 1"
	for _, test := range []struct {
		name      string
		statement string
		refused   bool
	}{
		{name: "ReviewOrder", statement: right},
		{name: "the order 0120 replaced", statement: wrong, refused: true},
		{
			name:      "ReviewOrder's leading term alone",
			statement: "select id from artifact_reviews where artifact_id = $1 order by event_seq desc nulls last, id desc limit 1",
			refused:   true,
		},
		{name: "a read that orders nothing", statement: "select 1 from artifact_reviews where artifact_id = $1"},
		{name: "another table's order", statement: "select id from artifact_versions order by created_at desc"},
		{
			name: "the order 0120 replaced, reached through a join",
			statement: "select r.id from asks a join artifact_reviews r on r.artifact_id = a.artifact_id " +
				"order by r.created_at desc, r.id desc limit 1",
			refused: true,
		},
		{
			name: "a join that picks no newest row",
			statement: "select count(*) from asks a join artifact_reviews r on r.artifact_id = a.artifact_id " +
				"where a.id = $1",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ordered, byReviewOrder := reviewReadOrder(test.statement)
			if refused := ordered && !byReviewOrder; refused != test.refused {
				t.Fatalf("refused = %t, want %t for %q", refused, test.refused, test.statement)
			}
		})
	}
}
