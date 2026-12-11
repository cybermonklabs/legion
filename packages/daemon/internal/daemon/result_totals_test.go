// A Dispatch result notification (intake.DispatchResultChanged) reads no totals of its issue's
// agents before it applies. Its handler starts and ends no step, so no read of it is used
// (workflow.Engine.ReadFact). The read of the checks it asks for applies as a fact of its own
// (intake.CloseChecksRead), and that fact still reads them. So a shim that answers no read holds
// neither the notification nor the Dispatch consumer behind it for the read's bound.
//
// Each walk boots the whole daemon over the real Dispatch (doneByChecksRig), on an issue whose
// project's production check is the tester's, and records a result through Dispatch's own route.
// Before the result, the walk brings the issue to rest (atRest), holds every outbox row of the
// issue (issueRowsHold), puts the reads of agents' calls on a held clock (heldClock) and has every
// agent of the walk answer no read (stepClaimant.holdReads). A read of any of them then waits on a
// bound that only the walk fires. The result's fact must apply while no bound has fired and none
// has been armed. Then the walk lets the read of the checks run alone: its fact must arm a bound
// and apply nothing until the walk fires it. Once fired, the read applies, and the daemon logs the
// read of each held agent as giving no totals at the bound. The walk runs on an issue in verifying
// whose production check closed not run, where the result opens one more look, and on an issue on
// its next change, where the check of its earlier run, closed not run, stays closed.
package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// resultTotalsFailCommit is a commit of main after doneByChecksLaterCommit, which holds the
// issue's merge: the commit of the fail the walk on a next change records.
const resultTotalsFailCommit = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"

// resultTotalsFactEvents is each type of an issue's Dispatch event that the daemon applies as a
// fact of the issue (intake's decodeDispatchEvent): the issue's own events, a version of one of
// its documents, its results, and a pull request's move to or from it.
var resultTotalsFactEvents = []string{"issue.created", "issue.updated", "issue.closed", "artifact.version",
	"result.recorded", "result.retracted", "issue.pull_request_attribution_changed"}

// A result notification reads no agent's totals. In verifying, a pass of the check after the merge,
// recorded once the production check closed not run, opens one more look of that check without a
// read. On a next change, a fail of that check opens nothing and reads nothing. In both, the read
// of the checks that the result asks for still reads the issue's agents, and waits for its bound.
func TestAResultNotificationReadsNoAgentTotals(t *testing.T) {
	t.Parallel()
	// The tester's look 1 is marked the check's last look, and its pending closes the check not
	// run, the issue staying in verifying. The pass at the merge then opens look 2 of the check,
	// woken by the result (workflow's lookAfterNotRun).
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
	// The tester's look 1 stays open with no report, and a fail of the check after the merge starts
	// the next change, which closes the check of the first run not run. The planner takes the
	// change's first task. A second fail then reads no agent, and the closed check stays closed.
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

// newResultTotalsRig is the rig of one issue, ACME-1, with doneByChecksVerification as its
// Verification document, in a project whose production check is the tester's. The daemon's outbox
// holds the rows held holds (overrides.holdOutbox).
func newResultTotalsRig(t *testing.T, held *issueRowsHold) *doneByChecksRig {
	t.Helper()
	return newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester, tune: func(o *overrides) { o.holdOutbox = held.holds },
		issues: []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead}}})
}

// toItsFirstLook walks the walk's issue to its merge, which the merger completes, and to the read
// after it, which names the merge: the issue stands in verifying. Look 1 of its production check is
// told to the tester, whose turn works it (lookOf). It answers the tester, the check's opening and
// the look id of look 1.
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

// lastLook marks the open look of the walk's issue's production check opened at opened as the
// check's last look (production_checks.last), as the check's bound marks the look it starts
// (workflow's checkBound). A pending report of the last look closes the check not run, and the
// issue stays in verifying (workflow's endLookPending). The project's bound is fourteen days, so the
// walk marks the look rather than wait for the bound.
func (r *doneByChecksRig) lastLook(opened time.Time) {
	t := r.t
	t.Helper()
	tag, err := r.st.Pool().Exec(t.Context(), "update production_checks set last = true where issue = $1 and opened_at = $2", r.key, opened)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark the look of %s's production check opened at %s its last look: %d rows, %v", r.key, opened.UTC().Format(time.RFC3339Nano), tag.RowsAffected(), err)
	}
	t.Logf("look 1 of %s's production check is marked the check's last look", r.key)
}

// newestSeq is the sequence of the newest event of the walk's issue's Dispatch log, 0 for none.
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

// holdTheIssue brings the walk's issue to rest after Dispatch's event since (atRest). It then holds
// every outbox row of the issue (held), puts each read of an agent's calls on a held clock
// (holdReadClock) and has every agent of the walk answer no read of its calls
// (stepClaimant.holdReads). A read of any of them then waits on a bound that only the walk fires.
// It answers that clock. At the test's end, before the daemon stops, the reads go back to the wall
// clock and are answered again, the rows run, and each bound still armed on the held clock fires,
// so no read stays waiting.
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

// atRest waits for the walk's issue to be at rest on two reads in a row (restless), then for every
// agent of the walk to be out of each turn of its own (stepClaimant.awaitAlone). Each of these could
// read the issue's agents' calls once the walk holds them. A fact of a Dispatch event would also
// hold the Dispatch consumer, and the result's fact behind it, until that read's bound.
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

// restless says why the walk's issue is not at rest, nil where it is. At rest, the issue's outbox
// holds no row due by now, and the daemon has applied every event of the issue's Dispatch log after
// sequence since that it applies as a fact (resultTotalsFactEvents). The echo of each write the
// daemon made to the issue is among those events. The outbox is read first, so each Dispatch write
// of a row that has run stands in the log read after it.
func (r *doneByChecksRig) restless(since int64) error {
	ctx := r.t.Context()
	rows, err := r.st.Pool().Query(ctx, "select kind, attempts, last_error from outbox where issue = $1 and next_at <= now() order by id", r.key)
	if err != nil {
		return fmt.Errorf("read the outbox of %s: %w", r.key, err)
	}
	var due []string
	for rows.Next() {
		var kind, lastError string
		var attempts int
		if err := rows.Scan(&kind, &attempts, &lastError); err != nil {
			rows.Close()
			return fmt.Errorf("read a row of the outbox of %s: %w", r.key, err)
		}
		due = append(due, fmt.Sprintf("%s (attempts %d, last error %q)", kind, attempts, lastError))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the outbox of %s: %w", r.key, err)
	}
	if len(due) > 0 {
		return fmt.Errorf("its outbox holds %d rows due by now: %s", len(due), strings.Join(due, "; "))
	}
	unapplied := map[string]doneByChecksEvent{}
	if _, _, err := r.eventOf(r.key, func(event doneByChecksEvent) bool {
		if event.Seq > since && slices.Contains(resultTotalsFactEvents, event.Type) {
			unapplied[fmt.Sprintf("dispatch-%d", event.ID)] = event
		}
		return false
	}); err != nil {
		return fmt.Errorf("read the events of %s: %w", r.key, err)
	}
	applied, err := r.st.Pool().Query(ctx, "select event_id from processed_events where source = 'dispatch' and event_id = any($1)",
		slices.Collect(maps.Keys(unapplied)))
	if err != nil {
		return fmt.Errorf("read the processed events of %s: %w", r.key, err)
	}
	for applied.Next() {
		var id string
		if err := applied.Scan(&id); err != nil {
			applied.Close()
			return fmt.Errorf("read a processed event of %s: %w", r.key, err)
		}
		delete(unapplied, id)
	}
	applied.Close()
	if err := applied.Err(); err != nil {
		return fmt.Errorf("read the processed events of %s: %w", r.key, err)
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

// resultWithoutARead waits for the daemon to apply the DispatchResultChanged fact of result while
// every agent of the walk answers no read of its calls (holdTheIssue), and answers the time of the
// fact's processed_events row (awaitResultFact). The walk holds every other outbox row of the
// issue, so a bound armed on clock before the fact applied is the fact's own read: it fails at
// once, naming the bound. Once the fact has applied, no bound may have been armed on clock since
// the hold, whether armed still or not, and none has fired, since only the walk fires one.
func (r *doneByChecksRig) resultWithoutARead(clock *heldClock, result string) time.Time {
	t := r.t
	t.Helper()
	var applied bool
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		applied = r.resultApplied(result)
		return applied || readBoundsArmed(clock) > 0
	}) {
		t.Fatalf("the DispatchResultChanged fact of result %s did not apply within %s, and no bound of a read of %s's agents' calls was armed on the held clock",
			result, stepRecordsWait, r.key)
	}
	if !applied {
		t.Fatalf("%d bounds of a read of the agents' calls stand armed on the held clock, none fired, and the DispatchResultChanged fact of result %s has not applied: the fact reads the calls of %s's agents, which answer no read, and waits for that bound",
			readBoundsArmed(clock), result, r.key)
	}
	at := r.awaitResultFact(result)
	if live, total := clock.armed(streamDrainBound); total != 0 {
		t.Fatalf("%d bounds of a read of the agents' calls were armed on the held clock by the time the DispatchResultChanged fact of result %s applied, %d of them armed still; want none: the fact read the calls of %s's agents",
			total, result, live, r.key)
	}
	t.Logf("the DispatchResultChanged fact of result %s applied with no bound of a read of the agents' calls armed on the held clock", result)
	return at
}

// resultApplied says whether the daemon has applied Dispatch's result.recorded of result on the
// walk's issue: whether its processed_events row stands (awaitResultFact).
func (r *doneByChecksRig) resultApplied(result string) bool {
	t := r.t
	t.Helper()
	event, held, err := r.eventOf(r.key, func(event doneByChecksEvent) bool {
		var payload struct {
			ResultID string `json:"result_id"`
		}
		return event.Type == "result.recorded" && json.Unmarshal(event.Payload, &payload) == nil && payload.ResultID == result
	})
	if err != nil || !held {
		return false
	}
	var rows int
	if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from processed_events where source = 'dispatch' and event_id = $1",
		fmt.Sprintf("dispatch-%d", event.ID)).Scan(&rows); err != nil {
		t.Fatalf("read the processed event dispatch-%d of %s: %v", event.ID, r.key, err)
	}
	return rows > 0
}

// checksReadAtTheBound lets the read of the walk's issue's checks run that the DispatchResultChanged
// fact of result asked for (record.OutboxKindCloseRead): held lets that kind through, and every other
// row of the issue stays held. The read's CloseChecksRead fact must arm a bound of a read of the
// agents' calls on clock, and must not apply while that bound stands. The walk then fires the
// bound. The read must apply after after, naming result among the results that decide
// doneByChecksCheck (awaitCloseRead). The daemon must log the read of each of agents as giving no
// totals for "no answer within the bound", having waited exactly that bound.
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

// namesResult is a read in which result is among the results that decide check.
func namesResult(check, result string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held || !slices.Contains(block.PassStands.Results, result) {
			return fmt.Errorf("%s answers %+v, want %s among the results that decide it", check, block.PassStands, result)
		}
		return nil
	}
}

// issueRowsHold holds every outbox row of one issue (overrides.holdOutbox), except the kinds it
// lets through, until it is released. It holds nothing until hold names the issue.
type issueRowsHold struct {
	mu      sync.Mutex
	issue   string
	through map[record.OutboxKind]bool
}

// hold holds every row of issue from now on.
func (h *issueRowsHold) hold(issue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issue, h.through = issue, map[record.OutboxKind]bool{}
}

// letThrough lets each row of kind of the held issue run from now on.
func (h *issueRowsHold) letThrough(kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.through != nil {
		h.through[kind] = true
	}
}

// release lets every row run from now on.
func (h *issueRowsHold) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issue, h.through = "", nil
}

// holds says whether row stays unrun for now.
func (h *issueRowsHold) holds(row record.OutboxRow) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.issue != "" && row.Issue == h.issue && !h.through[row.Kind]
}
