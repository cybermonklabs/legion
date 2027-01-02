package daemon

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var resultTotalsFactEvents = []string{"issue.created", "issue.updated", "issue.closed", "artifact.version",
	"result.recorded", "result.retracted", "issue.pull_request_attribution_changed"}

func (r *doneByChecksRig) newestSeq() int64 {
	r.t.Helper()
	var newest int64
	if _, _, err := r.eventOf(r.key, func(event doneByChecksEvent) bool {
		newest = event.Seq
		return false
	}); err != nil {
		r.t.Fatalf("read the events of %s: %v", r.key, err)
	}
	return newest
}

func (r *doneByChecksRig) restless(since int64) error {
	ctx := r.t.Context()
	rows, err := r.st.Pool().Query(ctx, "select kind, attempts, last_error from outbox where issue = $1 and next_at <= now() order by id", r.key)
	if err != nil {
		return fmt.Errorf("read the outbox of %s: %w", r.key, err)
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var kind, lastError string
		var attempts int
		err := row.Scan(&kind, &attempts, &lastError)
		return fmt.Sprintf("%s (attempts %d, last error %q)", kind, attempts, lastError), err
	})
	if err != nil {
		return fmt.Errorf("read the outbox of %s: %w", r.key, err)
	}
	if len(due) > 0 {
		return fmt.Errorf("its outbox holds %d rows due by now: %s", len(due), strings.Join(due, "; "))
	}
	unapplied := map[string]doneByChecksEvent{}
	if _, _, err := r.eventOf(r.key, func(event doneByChecksEvent) bool {
		if event.Seq > since && slices.Contains(resultTotalsFactEvents, event.Type) {
			unapplied[event.factID()] = event
		}
		return false
	}); err != nil {
		return fmt.Errorf("read the events of %s: %w", r.key, err)
	}
	applied, err := intake.Applied(ctx, r.st.Pool(), "dispatch", slices.Collect(maps.Keys(unapplied)))
	if err != nil {
		return fmt.Errorf("read the processed events of %s: %w", r.key, err)
	}
	for id := range applied {
		delete(unapplied, id)
	}
	if len(unapplied) > 0 {
		var named []string
		for id, event := range unapplied {
			named = append(named, fmt.Sprintf("%s %s at seq %d", id, event.Type, event.Seq))
		}
		slices.Sort(named)
		return fmt.Errorf("the daemon has applied no fact of %d events of its Dispatch log: %s", len(named), strings.Join(named, "; "))
	}
	return nil
}

func (r *doneByChecksRig) resultWithoutARead(clock *heldClock, result string) time.Time {
	t := r.t
	t.Helper()
	var event doneByChecksEvent
	var at time.Time
	var why error
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		if event.ID == 0 {
			found, held, err := r.eventOf(r.key, resultRecorded(result))
			if err != nil || !held {
				why = fmt.Errorf("Dispatch's log of %s holds no result.recorded of %s yet: %v", r.key, result, err)
				return readBoundsArmed(clock) > 0
			}
			event = found
		}
		if err := r.st.Pool().QueryRow(t.Context(), "select processed_at from processed_events where source = 'dispatch' and event_id = $1",
			event.factID()).Scan(&at); err != nil {
			why = fmt.Errorf("no processed_events row of %s (seq %d): %v", event.factID(), event.Seq, err)
			return readBoundsArmed(clock) > 0
		}
		return true
	}) {
		t.Fatalf("the DispatchResultChanged fact of result %s did not apply within %s, and no bound of a read of %s's agents' calls was armed on the held clock: %v",
			result, stepRecordsWait, r.key, why)
	}
	if at.IsZero() {
		t.Fatalf("%d bounds of a read of the agents' calls stand armed on the held clock, none fired, and the DispatchResultChanged fact of result %s has not applied (%v): the fact reads the calls of %s's agents, which answer no read, and waits for that bound",
			readBoundsArmed(clock), result, why, r.key)
	}
	if live, total := clock.armed(streamDrainBound); total != 0 {
		t.Fatalf("%d bounds of a read of the agents' calls were armed on the held clock by the time the DispatchResultChanged fact of result %s applied, %d of them armed still; want none: the fact read the calls of %s's agents",
			total, result, live, r.key)
	}
	t.Logf("the DispatchResultChanged fact of result %s applied (processed_events row %s, processed_at %s) with no bound of a read of the agents' calls armed on the held clock",
		result, event.factID(), at.UTC().Format(time.RFC3339Nano))
	return at
}
