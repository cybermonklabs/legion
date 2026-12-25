package daemon

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const resultTotalsFailCommit = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"

var resultTotalsFactEvents = []string{"issue.created", "issue.updated", "issue.closed", "artifact.version",
	"result.recorded", "result.retracted", "issue.pull_request_attribution_changed"}

func (r *doneByChecksRig) lastLook(opened time.Time) {
	t := r.t
	t.Helper()
	tag, err := r.st.Pool().Exec(t.Context(), "update production_checks set last = true where issue = $1 and opened_at = $2", r.key, opened)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark the look of %s's production check opened at %s its last look: %d rows, %v", r.key, opened.UTC().Format(time.RFC3339Nano), tag.RowsAffected(), err)
	}
	t.Logf("look 1 of %s's production check is marked the check's last look", r.key)
}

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

func (r *doneByChecksRig) holdTheIssue(held *issueRowsHold, since int64) *heldClock {
	t := r.t
	t.Helper()
	r.atRest(since)
	held.hold(r.key)
	clock := holdReadClock(r.stepRecordsRig)
	for _, c := range r.claims {
		c.holdReads.Store(true)
	}
	t.Cleanup(func() {
		r.readClock.use(supervise.RealClock{})
		for _, c := range r.claims {
			c.holdReads.Store(false)
		}
		held.release()
		clock.fire(streamDrainBound)
	})
	t.Logf("%s is at rest: its outbox rows are held, and %d agents answer no read of their calls", r.key, len(r.claims))
	return clock
}

func (r *doneByChecksRig) atRest(since int64) {
	t := r.t
	t.Helper()
	var why error
	calm := 0
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		if why = r.restless(since); why != nil {
			calm = 0
			return false
		}
		calm++
		return calm == 2
	}) {
		t.Fatalf("%s came to no rest within %s: %v", r.key, stepRecordsWait, why)
	}
	for _, c := range r.claims {
		c.awaitAlone(c.workedAlone())
	}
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

func (r *doneByChecksRig) checksReadAtTheBound(clock *heldClock, held *issueRowsHold, after time.Time, result string, agents ...*stepClaimant) {
	t := r.t
	t.Helper()
	if rows := r.unfinishedRows(record.OutboxKindCloseRead); rows == 0 {
		t.Fatalf("the outbox holds no read of %s's checks once the DispatchResultChanged fact of result %s applied, want the read it asked for", r.key, result)
	}
	held.letThrough(record.OutboxKindCloseRead)
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return readBoundsArmed(clock) > 0 }) {
		t.Fatalf("the read of %s's checks armed no bound of a read of its agents' calls on the held clock within %s, though they answer no read", r.key, stepRecordsWait)
	}
	var read int
	if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from close_reads where issue = $1 and read_at > $2", r.key, after).Scan(&read); err != nil {
		t.Fatalf("read the close read of %s: %v", r.key, err)
	}
	if read != 0 {
		t.Fatalf("the read of %s's checks applied while the bound of its read of the agents' calls stood armed, want it to wait for the bound", r.key)
	}
	clock.advance(streamDrainBound)
	if fired := clock.fire(streamDrainBound); fired == 0 {
		t.Fatalf("no bound of a read of the agents' calls was armed when the walk fired it")
	}
	r.awaitCloseRead(r.key, "the read that result "+result+" asked for", after, namesResult(doneByChecksCheck, result))
	for _, c := range agents {
		if empty := r.waitEmptyRead(c.token, "no answer within the bound"); empty.Waited != streamDrainBound {
			t.Fatalf("the read of %s for the checks' read waited %s on the held clock, want exactly the bound, %s", c.token, empty.Waited, streamDrainBound)
		}
	}
}

func namesResult(check, result string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held || !slices.Contains(block.PassStands.Results, result) {
			return fmt.Errorf("%s answers %+v, want %s among the results that decide it", check, block.PassStands, result)
		}
		return nil
	}
}

type issueRowsHold struct {
	mu      sync.Mutex
	issue   string
	through map[record.OutboxKind]bool
}

func (h *issueRowsHold) hold(issue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issue, h.through = issue, map[record.OutboxKind]bool{}
}

func (h *issueRowsHold) letThrough(kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.through != nil {
		h.through[kind] = true
	}
}

func (h *issueRowsHold) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issue, h.through = "", nil
}

func (h *issueRowsHold) holds(row record.OutboxRow) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.issue != "" && row.Issue == h.issue && !h.through[row.Kind]
}
