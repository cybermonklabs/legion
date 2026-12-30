package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestANativeSelfHoldWithNoProvenStopEventIsBoundedByItsCursor: writeChild holds itself with no
// recorded event (stop_seq 0), and its record applied its own log through 4, the cursor read before
// the todo is applied. Where its log shows no own stop event, its own stop came at or before the
// cursor, so its own todo at 5 clears the hold. Where its log shows its own move to backlog at 6,
// after the cursor and after the todo, here the daemon's own write that the record has not read yet,
// the todo at 5 is older than the stop: it leaves the hold and opens writeChild's next run under it.
func TestANativeSelfHoldWithNoProvenStopEventIsBoundedByItsCursor(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	todo := nativeStatusMove(writeChild, 5, person, "todo", fields())
	selfHeld := func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.MarkStopped(ctx, tx, []string{writeChild}, writeChild)
		return err
	}
	for _, tc := range []struct {
		name    string
		log     []json.RawMessage
		resumes bool
	}{
		{name: "no own stop event in its log", log: []json.RawMessage{todo}, resumes: true},
		{name: "its own backlog after its cursor and after the todo", log: []json.RawMessage{todo,
			nativeStatusMove(writeChild, 6, daemon, "backlog", fields())}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldChildRig(t, tc.log, 4, selfHeld)
			r.held("as the hold stood before stop_seq", writeChild, 0)
			r.event("todo", 5)
			if tc.resumes {
				r.resumed("after its todo, which is later than its cursor and than every own stop event in its log", 5)
				return
			}
			r.heldInRunOf(5, "after its todo, which is older than its own stop event after its cursor", writeChild, 0)
		})
	}
}
