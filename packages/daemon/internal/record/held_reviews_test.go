package record

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A review the hold of an issue for its plan's unrecorded needs keeps is kept once for its issue's
// generation, its key and its entry, and taken once, in the order the reviews were kept: the same
// review kept again writes nothing, another entry of the same key is a review of its own, and a
// take answers the generation's reviews alone and deletes them, so a second take answers none,
// while the review of another generation stays kept. The control is the first keep of each
// review, which answers it written, and the first take, which answers each review of the
// generation: a keep that wrote nothing, or a take that read nothing, fails on them.
func TestAHeldReviewIsKeptOnceAndTakenOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	kept := func(generation uint64, key string, entry int64, review string) HeldReview {
		return HeldReview{Issue: "LEGION-1", Generation: generation, Key: key, Entry: entry, Review: []byte(review), KeptAt: at}
	}
	first, second, otherEntry := kept(1, "review:2", 0, `{"ID":2}`), kept(1, "review:1", 0, `{"ID":1}`), kept(1, "review:1", 3, `{"ID":1,"Entry":3}`)
	earlier := kept(0, "review:0", 0, `{"ID":0}`)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, NewStore(), issueFixture("LEGION-1")))
		for _, review := range []HeldReview{first, second, otherEntry, earlier} {
			written, err := KeepHeldReview(ctx, tx, review)
			must(t, err)
			if !written {
				t.Fatalf("the first keep of %s at entry %d of generation %d wrote nothing, want it written", review.Key, review.Entry, review.Generation)
			}
		}
		again := second
		again.Review = []byte(`{"ID":1,"Body":"again"}`)
		written, err := KeepHeldReview(ctx, tx, again)
		must(t, err)
		if written {
			t.Fatalf("the keep of %s at entry 0 again wrote a review, want it kept once", again.Key)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		taken, err := TakeHeldReviews(ctx, tx, "LEGION-1", 1)
		must(t, err)
		var keys []string
		for _, review := range taken {
			keys = append(keys, review.Key+" "+string(review.Review))
			if review.Issue != "LEGION-1" || review.Generation != 1 || !review.KeptAt.Equal(at) {
				t.Errorf("the take answered %+v, want a review of LEGION-1 at generation 1 kept at %s", review, at)
			}
		}
		if want := []string{`review:2 {"ID": 2}`, `review:1 {"ID": 1}`, `review:1 {"ID": 1, "Entry": 3}`}; !slices.Equal(keys, want) {
			t.Fatalf("the take of generation 1 answered %q, want %q: each review of the generation once, in the order kept", keys, want)
		}
		if again, err := TakeHeldReviews(ctx, tx, "LEGION-1", 1); err != nil || len(again) != 0 {
			t.Fatalf("a second take of generation 1 answered %+v, %v; want none: the first took each", again, err)
		}
		left, err := TakeHeldReviews(ctx, tx, "LEGION-1", 0)
		must(t, err)
		if len(left) != 1 || left[0].Key != earlier.Key {
			t.Fatalf("the take of generation 0 answered %+v, want its one review, which the take of generation 1 left", left)
		}
	})
}
