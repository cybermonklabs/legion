package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A try that finds no answer at all pauses the posts behind it, and one that finds its own post undecided pauses none. Neither
// ends, however long the wait. Controls: pause the lane for each kind, or for none.
func TestATryPausesThePostsBehindItOnlyWhereNoPostCanBeJudged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		undecided bool
	}{
		{"no post can be judged", false},
		{"this post alone cannot be judged", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "s-undecided"
			listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
				session: {title: "undecided", capabilities: []string{"steer"}},
			}, nil)
			rig := newIntentRig(t, "UND", listener, nil, testServerOptions{})
			first := intentsOf(t, rig.database, rig.directMessage(t, "The message that waits.", session, nil))[0]
			behind := intentsOf(t, rig.database, rig.directMessage(t, "The message behind it.", session, nil))[0]

			missing := sendOutcome{failure: unreadDeliverySight, unanswered: true, undecided: row.undecided}
			if !rig.served.intentShouldRetry(first, first.CreatedAt, missing, first.CreatedAt.Add(30*24*time.Hour)) {
				t.Fatal("after 30 days without an answer the message is given up, want it tried again")
			}
			ctx := store.OnRelayPool(store.WithSystemWork(t.Context()))
			outcome, err := rig.served.recordIntentRetry(ctx, first, missing, model.Fence{})
			if err != nil || outcome.Settled || !outcome.Retry || outcome.Undecided != row.undecided {
				t.Fatalf("the try is recorded as %+v, %v; want a retry with undecided %v", outcome, err, row.undecided)
			}
			for _, want := range []struct {
				name             string
				id               string
				waits, undecided bool
			}{
				{"the message that waits", first.ID, true, row.undecided},
				{"the message behind it", behind.ID, !row.undecided, false},
			} {
				var waits, undecided bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select unanswered_since is not null, coalesce(undecided, false) from delivery_intents where id = $1`, want.id,
				).Scan(&waits, &undecided); err != nil {
					t.Fatal(err)
				}
				if waits != want.waits || undecided != want.undecided {
					t.Errorf("%s: waits %v, undecided %v; want %v and %v", want.name, waits, undecided, want.waits, want.undecided)
				}
			}
		})
	}
}
