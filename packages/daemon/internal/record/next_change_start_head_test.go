package record

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A head that FillNextChangeStartHead writes on the merge an issue's next change starts its branch
// from (Issue.NextChangeStart) stands through a later PutIssue of a copy of the issue read before
// the fill. The fill runs on the supervise lane of a role's start (the daemon's startMergedHead),
// outside the fact lock every PutIssue of a fact holds, so a fact that read the issue before the
// fill commits its copy after it. On main the head was the merge snapshot's (FillMergeHead), which
// PutIssue names in neither half, so such a copy never wrote it away.
//
// The fault it catches: a PutIssue that writes next_change_start_head whole from the copy, under
// which the stale copy writes the filled head back to none, so each later start reads GitHub again
// and, once the start's own rows end, the record names the merged head nowhere (store.MergedHeads).
func TestAFilledNextChangeStartHeadStandsThroughAWriteOfAnEarlierCopy(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	filledHead := strings.Repeat("c", 40)

	issue := issueFixture("ACME-7")
	issue.Parent = nil
	issue.NextChange = issue.Generation
	issue.NextChangeStart = Merge{Number: 41, Base: "main"}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutIssue(ctx, tx, issue)) })

	earlier := readIssue(t, st, records, issue.Key)
	inTx(t, st, func(tx pgx.Tx) {
		written, err := records.FillNextChangeStartHead(ctx, tx, issue.Key, 41, filledHead)
		if err != nil || !written {
			t.Fatalf("premise: FillNextChangeStartHead(#41) = %t, %v, want true, nil", written, err)
		}
	})
	if got := readIssue(t, st, records, issue.Key).NextChangeStart.Head; got != filledHead {
		t.Fatalf("premise: after the fill the start merge's head = %q, want %s", got, filledHead)
	}

	earlier.Title = "A fact that read the issue before the fill"
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutIssue(ctx, tx, *earlier)) })
	got := readIssue(t, st, records, issue.Key)
	if got.Title != earlier.Title {
		t.Fatalf("premise: the later write of the earlier copy left the title %q, want %q", got.Title, earlier.Title)
	}
	if got.NextChangeStart.Head != filledHead || got.NextChangeStart.Number != 41 || got.NextChangeStart.Base != "main" {
		t.Fatalf("after a PutIssue of a copy read before the fill the start merge = %+v, want #41 onto main at the filled head %s",
			got.NextChangeStart, filledHead)
	}
}
