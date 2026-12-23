package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The maintenance pass's deletion of the recipients' rows no answers read lists
// (deleteUnlistedRecipients) keeps a published event's mark and its role's row until the event is
// older than the write recipients answer's replay window, contracts.IdempotencyKeyTTL, and an hour,
// and then deletes them. Of two published events that hold the same mark and row, the one created
// a margin inside that cutoff keeps both, and the one created a margin past it loses both. The pass
// reads its cutoff off the process's clock, so the test stages each event's time off that clock
// just before the call. The margin is longer than the call can take to start and shorter than the
// hour, so a cutoff that leaves out either term deletes the first event.
func TestTheMaintenancePassDeletesUnlistedRecipientsOnlyPastTheReplayWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const margin = 10 * time.Minute
	window := contracts.IdempotencyKeyTTL + time.Hour
	published := func(createdAt time.Time) int64 {
		t.Helper()
		var id int64
		if err := database.Pool.QueryRow(ctx, `
			insert into events (type, actor, payload, notify, created_at, published_at, seq)
			values ('comment.created', '{"kind":"user","id":"alice"}', '{}', false, $1::timestamptz, $1::timestamptz + interval '1 second', 0)
			returning id
		`, createdAt).Scan(&id); err != nil {
			t.Fatalf("write a published event created at %s: %v", createdAt, err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into event_recipients_written (event_id) values ($1)`, id); err != nil {
			t.Fatalf("write the mark of event %d: %v", id, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			values ($1, 'role', 'reviewer', 'route', 1, true, true, $2)
		`, id, createdAt); err != nil {
			t.Fatalf("write the role's row of event %d: %v", id, err)
		}
		return id
	}
	now := time.Now()
	// Oldest first, as a deployment's ids follow its events' creation: the pass reads no event above
	// the newest one created before its cutoff (store's newestEventBeforeSQL).
	past := published(now.Add(-window - margin))
	inside := published(now.Add(-window + margin))

	deleteUnlistedRecipients(ctx, database.Pool)

	for _, event := range []struct {
		what string
		id   int64
		kept bool
	}{
		{"the event created " + margin.String() + " inside the window", inside, true},
		{"the event created " + margin.String() + " past the window", past, false},
	} {
		var marks, rows int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from event_recipients_written where event_id = $1),
			       (select count(*) from event_recipients where event_id = $1)
		`, event.id).Scan(&marks, &rows); err != nil {
			t.Fatalf("read the mark and the rows of %s: %v", event.what, err)
		}
		switch {
		case event.kept && (marks != 1 || rows != 1):
			t.Errorf("%s holds %d marks and %d rows; want its mark and its role's row kept, which a replay of its write reads", event.what, marks, rows)
		case !event.kept && (marks != 0 || rows != 0):
			t.Errorf("%s holds %d marks and %d rows; want its mark and its role's row deleted, which no reader lists any more", event.what, marks, rows)
		}
	}
}
