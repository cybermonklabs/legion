package daemon

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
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
	if at.IsZero() {
		t.Fatalf(" bounds of a read of the agents' calls stand armed on the held clock, none fired, and the DispatchResultChanged fact of result %s has not applied (%v): the fact reads the calls of %s's agents, which answer no read, and waits for that bound",
			result, why, r.key)
	}
	t.Logf("the DispatchResultChanged fact of result %s applied (processed_events row %s, processed_at %s) with no bound of a read of the agents' calls armed on the held clock",
		result, event.factID(), at.UTC().Format(time.RFC3339Nano))
	return at
}
