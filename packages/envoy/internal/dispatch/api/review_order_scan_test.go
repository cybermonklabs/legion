// The scan that holds every read of artifact_reviews to model.ReviewOrder, with the patterns it
// reads a statement by. It carries no build tag and declares no test of its own, as
// module_source_test.go does and for the same reason: its callers are on both sides of the tag.
// TestEveryReviewReadOrdersByReviewOrder (review_order_guard_test.go), the text-check job's, carries
// `//go:build !race`. TestACarriedReviewNamesTheVersionItCarriesFrom (carried_from_check_test.go)
// carries none and runs the same scan, because c-carried-from's run starts it and no test of the
// guard's file. In the race build the scan costs that test the module walk the item-writer census
// already takes (sharedModuleSources, once per test binary) and one pass over the statements.

package api

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// reviewTable names artifact_reviews as a statement may write it: bare, schema-qualified, quoted,
// or both.
const reviewTable = `(?:"?public"?\.)?(?:"artifact_reviews"|artifact_reviews\b)`

var (
	ordersRows = regexp.MustCompile(`\border by\b`)
	// readsReviewTable matches the table after a from or a join, since a statement reaches it
	// either way and a join's newest-row pick is as ordinary a shape as a plain read's.
	readsReviewTable = regexp.MustCompile(`\b(?:from|join)\s+` + reviewTable)
)

// The scan reads an order by clause and nothing else, so one edge is outside it: a newest-row
// pick written with no order by at all, such as
// `where created_at = (select max(created_at) from artifact_reviews where artifact_id = $1)`,
// reads the table without ordering its rows and is not refused. Reading that shape needs a
// predicate of another kind, a larger change than this scan; a reviewer catches it.

// reviewOrderReads are the files of the two reads c-carried-from names, each of which the scan
// must find ordering artifact_reviews by model.ReviewOrder and admit: the reviews route's
// newest-review read (latestReviewsStatement) and the backfill's pass over the table
// (graphcensus's reviewCarryPageOrder). A scan that found no read of the table at all would refuse
// nothing and pass as well.
var reviewOrderReads = []string{
	"internal/dispatch/api/reviews.go",
	"internal/dispatch/graphcensus/census_review_carries.go",
}

// reviewReadOrder reads statement, as sqlStatements writes it: ordered is whether it reads
// artifact_reviews and orders rows, and byReviewOrder whether it then orders them by
// model.ReviewOrder whole. The whole order, not its leading term (model.ReviewEventOrder) alone: a
// read that keeps event_seq and drops or reorders the terms after it ranks two unsequenced reviews,
// or two of one sequence, otherwise than every other read of the table does.
func reviewReadOrder(statement string) (ordered, byReviewOrder bool) {
	ordered = readsReviewTable.MatchString(statement) && ordersRows.MatchString(statement)
	return ordered, ordered && strings.Contains(statement, model.ReviewOrder)
}

// requireEveryReviewReadOrdersByReviewOrder fails t unless every statement of the module's non-test
// source that reads artifact_reviews and orders its rows orders them by model.ReviewOrder, and
// unless it admits that order: each file of reviewOrderReads holds a read of the table the scan
// found ordered by model.ReviewOrder.
//
// Its reach is the statement as the module scan can assemble it (TestNoForUpdateOnOwnerTables):
// string literals and chains of literals and package-level constants, in every non-test Go file
// of the module. A statement that orders no rows is outside it, as are the migrations, which are
// SQL files the scan does not read, and test sources, which hold the previous release's
// statements on purpose.
func requireEveryReviewReadOrdersByReviewOrder(t *testing.T) {
	t.Helper()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	var offences []string
	seen := map[string]struct{}{}
	admitted := map[string]bool{}
	for _, source := range sources {
		path := filepath.ToSlash(source.path)
		for _, statement := range sqlStatements(source.file, constants) {
			ordered, byReviewOrder := reviewReadOrder(statement)
			if !ordered {
				continue
			}
			if byReviewOrder {
				for _, read := range reviewOrderReads {
					if strings.HasSuffix(path, "/"+read) {
						admitted[read] = true
					}
				}
				continue
			}
			offence := path + ": " + statement
			if _, repeat := seen[offence]; repeat {
				continue
			}
			seen[offence] = struct{}{}
			offences = append(offences, offence)
		}
	}
	for _, read := range reviewOrderReads {
		if !admitted[read] {
			t.Errorf("the scan admitted no read of artifact_reviews ordered by model.ReviewOrder in %s, want the read there "+
				"admitted: the scan must find the reads c-carried-from names and admit their order", read)
		}
	}
	if len(offences) > 0 {
		t.Fatalf("a read of artifact_reviews orders its rows otherwise than model.ReviewOrder:\n\t%s\n"+
			"Order by model.ReviewOrder, which reads artifact_reviews_by_artifact_event_seq: "+
			"created_at is the writing transaction's start and id is random, so the two alone "+
			"rank a review that committed later below one that committed first.",
			strings.Join(offences, "\n\t"))
	}
}
