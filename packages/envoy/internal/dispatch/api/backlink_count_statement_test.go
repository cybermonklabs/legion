package api

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The count answers what main's statement at 16d6d3e2 answers. Over a seed that fills every arm,
// the store's tuples among them - stated once, stated twice, retracted, retracted and stated again,
// carried by no block_refs row, from a block that is gone and from one only its author sees - and
// for a person who sees that block and a person who does not, the issue's count and each of its
// open asks' counts, over one address and over all of them, are that statement's. Main's statement
// itself counts the issue differently for the two readers, so the readers do see different
// sources. The control, this build's statement with its block-tuples arm read twice, must answer
// otherwise for the issue and for the cited ask, or the seed would not tell a count that reads
// that arm once from one that reads it wrong.
func TestBacklinkCountEqualsTodaysStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	issues := writeLinkSeedIssues(t, tx, "SEED")
	seed := writeLinkSeed(t, tx, issues)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	mainIssueCounts := map[string]int{}
	atMain := refs.WithCountStatement(ctx, refstest.Main16d6d3e2Statement(t))
	twice := refs.WithCountStatement(ctx, refstest.BlockTuplesTwice(t))
	for _, reader := range []model.Actor{seed.Author, seed.Reader} {
		for _, count := range []struct {
			kind     string
			ids      []string
			excluded []string
			// blockTupleSource says a block-tuples arm counts a source of the count, so the
			// control, which reads that arm twice, must count otherwise. The citing ask is cited
			// by nothing.
			blockTupleSource bool
		}{
			{kind: "issue", ids: []string{issues.Issue}, blockTupleSource: true},
			{kind: "ask", ids: []string{issues.CitedAsk, issues.CitingAsk}, excluded: refs.AskBacklinkExclusions, blockTupleSource: true},
			{kind: "ask", ids: []string{issues.CitedAsk}, excluded: refs.AskBacklinkExclusions, blockTupleSource: true},
			{kind: "ask", ids: []string{issues.CitingAsk}, excluded: refs.AskBacklinkExclusions},
		} {
			subject := fmt.Sprintf("%s's count of %s %v", reader.ID, count.kind, count.ids)
			counted := func(ctx context.Context) map[string]int {
				t.Helper()
				counts, err := refs.BacklinkCounts(ctx, database.Pool, reader, count.kind, count.ids, count.excluded)
				if err != nil {
					t.Fatalf("%s: %v", subject, err)
				}
				return counts
			}
			got, oracle, control := counted(ctx), counted(atMain), counted(twice)
			if !maps.Equal(got, oracle) {
				t.Errorf("%s = %v; main's statement at 16d6d3e2 counts %v", subject, got, oracle)
			}
			if count.kind == "issue" {
				mainIssueCounts[reader.ID] = oracle[issues.Issue]
			}
			if count.blockTupleSource && maps.Equal(control, oracle) {
				t.Errorf("%s with the block-tuples arm read twice = %v, main's count at 16d6d3e2, so the seed fills no block-tuples arm the comparison can tell", subject, control)
			}
		}
	}
	if mainIssueCounts[seed.Author.ID] == mainIssueCounts[seed.Reader.ID] {
		t.Errorf("main's statement at 16d6d3e2 counts the issue %d for its author and for the other reader alike, so the seed shows no source one of them may not see",
			mainIssueCounts[seed.Author.ID])
	}
	t.Logf("main's statement at 16d6d3e2 counts the issue %d for its author and %d for the other reader",
		mainIssueCounts[seed.Author.ID], mainIssueCounts[seed.Reader.ID])
}
