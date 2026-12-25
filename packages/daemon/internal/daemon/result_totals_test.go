package daemon

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const resultTotalsFailCommit = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"

var resultTotalsFactEvents = []string{"issue.created", "issue.updated", "issue.closed", "artifact.version",
	"result.recorded", "result.retracted", "issue.pull_request_attribution_changed"}

func TestADispatchTitleUpdateReadsNoAgentTotals(t *testing.T) {
	t.Parallel()
	held := &issueRowsHold{}
	r := newResultTotalsRig(t, held)
	since := r.newestSeq()
	planner := r.worker(claim.RolePlanner)
	planner.takeQuietly()
	clock := r.holdTheIssue(held, since)
	before := r.issueRow(r.key)

	const title = "A new title for the same work"
	var patched createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": title}, http.StatusOK, &patched)
	event, found, err := r.eventOf(r.key, func(event doneByChecksEvent) bool {
		return event.Type == "issue.updated" && event.Seq == patched.LastSeq
	})
	if err != nil || !found {
		t.Fatalf("find the title-only issue.updated for %s at sequence %d: found %t, error %v", r.key, patched.LastSeq, found, err)
	}

	eventID := event.factID()
	ctx := testwait.Context(t)
	var committed bool
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		applied, err := intake.Applied(ctx, r.st.Pool(), "dispatch", []string{eventID})
		if err != nil {
			t.Fatalf("read the processed mark for %s: %v", eventID, err)
		}
		committed = applied[eventID]
		_, armed := clock.armed(streamDrainBound)
		return committed || armed != 0
	}) {
		t.Fatalf("the title-only issue.updated %s neither committed nor armed a model totals read bound", eventID)
	}
	if !r.built.connected(planner.token) {
		t.Fatalf("the planner %s lost its worker-stream connection while applying %s", planner.token, eventID)
	}
	if live, armed := clock.armed(streamDrainBound); armed != 0 {
		t.Fatalf("title-only issue.updated %s attempted a model totals read with planner %s still connected (read bound armed: %t, fact committed: %t)", eventID, planner.token, live > 0, committed)
	}
	if got := r.issueRow(r.key); got.Title != title || got.LastDispatchSeq != event.Seq ||
		got.Phase != before.Phase || got.Generation != before.Generation || got.Status != before.Status || got.DispatchStatus != before.DispatchStatus {
		t.Fatalf("after %s, %s is titled %q at sequence %d, phase %s, generation %d, status %s, Dispatch status %s; want %q at sequence %d with phase %s, generation %d, status %s, Dispatch status %s",
			eventID, r.key, got.Title, got.LastDispatchSeq, got.Phase, got.Generation, got.Status, got.DispatchStatus, title, event.Seq, before.Phase, before.Generation, before.Status, before.DispatchStatus)
	}
}

func TestAResultNotificationReadsNoAgentTotals(t *testing.T) {
	t.Parallel()
	t.Run("an issue in verifying whose production check closed not run", func(t *testing.T) {
		t.Parallel()
		held := &issueRowsHold{}
		r := newResultTotalsRig(t, held)
		since := r.newestSeq()
		tester, opened, lookID := r.toItsFirstLook()
		r.lastLook(opened)
		r.reportLook(tester, opened, 1, lookID, "pending", nil)
		tester.endTurn()
		if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); check.Open() || check.Outcome != record.CheckNotRun || check.Looks != 1 {
			t.Fatalf("%s's production check after the pending of its last look is %+v, want look 1 closed not_run", r.key, check)
		}
		r.awaitIssue(r.key, "the not_run close", inVerifying)

		clock := r.holdTheIssue(held, since)
		result := r.record("pass", doneByChecksMergeCommit)
		resultAt := r.resultWithoutARead(clock, result)
		if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); !check.Open() || !check.LookOpen || check.Looks != 2 || !check.Last ||
			check.LastWakeKind != "result" || check.RelookSeq == 0 || !check.OpenedAt.Equal(opened) {
			t.Fatalf("%s's production check once the result applied is %+v, want the check opened at %s open again at look 2, its last, woken by the result",
				r.key, check, opened.UTC().Format(time.RFC3339Nano))
		}
		r.checksReadAtTheBound(clock, held, resultAt, result, r.worker(claim.RoleArchitect))
	})
	t.Run("an issue on its next change", func(t *testing.T) {
		t.Parallel()
		held := &issueRowsHold{}
		r := newResultTotalsRig(t, held)
		since := r.newestSeq()
		tester, _, _ := r.toItsFirstLook()
		tester.endTurn()
		later := r.standIn.commitOnMain(doneByChecksLaterCommit)
		failed := r.awaitResultFact(r.record("fail", later))
		r.awaitCloseRead(r.key, "the fail at "+later, failed, func(read doneByChecksRead) error {
			if block, found := read.check(doneByChecksCheck); !found || block.PassStands.Reason != dispatch.PassStandsReasonFail {
				return fmt.Errorf("%s answers %+v, want no for reason fail", doneByChecksCheck, block.PassStands)
			}
			return nil
		})
		r.awaitIssue(r.key, "the fail: the next change's start", func(issue api.Issue) error {
			if issue.Generation != 2 {
				return fmt.Errorf("it stands at generation %d in %s, want generation 2", issue.Generation, issue.Phase)
			}
			return nil
		})
		earlier := readProductionCheck(t, r.st.Pool(), r.records, r.key)
		if earlier.Open() || earlier.Outcome != record.CheckNotRun || earlier.Generation != 1 {
			t.Fatalf("%s's production check once its next change started is %+v, want generation 1's closed not_run", r.key, earlier)
		}
		planner := r.worker(claim.RolePlanner)
		r.taskOf(planner)
		if row := r.issueRow(r.key); !record.OnNextChange(row) {
			t.Fatalf("%s stands at generation %d with next change %d once the planner took its task, want it on its next change", r.key, row.Generation, row.NextChange)
		}

		commit := r.standIn.commitOnMain(resultTotalsFailCommit)
		clock := r.holdTheIssue(held, since)
		result := r.record("fail", commit)
		resultAt := r.resultWithoutARead(clock, result)
		if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); check.Open() || check.LookOpen || check.Outcome != record.CheckNotRun ||
			!check.OpenedAt.Equal(earlier.OpenedAt) || check.Looks != earlier.Looks || check.RelookSeq != earlier.RelookSeq {
			t.Fatalf("%s's production check once the result applied on its next change is %+v, want it as it was, %+v: closed not_run, no look opened", r.key, check, earlier)
		}
		if row := r.issueRow(r.key); !record.OnNextChange(row) || row.Generation != 2 {
			t.Fatalf("%s stands at generation %d with next change %d once the result applied, want its next change, generation 2", r.key, row.Generation, row.NextChange)
		}
		r.checksReadAtTheBound(clock, held, resultAt, result, r.worker(claim.RoleArchitect), planner)
	})
}

func newResultTotalsRig(t *testing.T, held *issueRowsHold) *doneByChecksRig {
	t.Helper()
	return newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester, tune: func(o *overrides) { o.holdOutbox = held.holds },
		issues: []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead}}})
}

func (r *doneByChecksRig) toItsFirstLook() (*stepClaimant, time.Time, string) {
	t := r.t
	t.Helper()
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merged, status, body := r.mergeAndComplete(doneByChecksPull, doneByChecksMergeCommit)
	if status != http.StatusOK {
		t.Fatalf("the merger's completion of %s after its merge = %d %s, want 200", r.key, status, body)
	}
	r.awaitCloseRead(r.key, "the merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	r.awaitIssue(r.key, "the merge", inVerifying)
	tester := r.worker(claim.RoleTester)
	opened, lookID, _ := r.lookOf(tester, 1, stepRecordsWait)
	return tester, opened, lookID
}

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
