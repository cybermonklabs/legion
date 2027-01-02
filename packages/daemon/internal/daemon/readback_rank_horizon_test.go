package daemon

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadbackRankFutureUpdateGivesUpWithoutReceiptThenItsGenuineEventInvalidatesOnce(t *testing.T) {
	t.Parallel()
	r, read, _ := newRankCueBus(t, boundRankCueRetries)
	id := r.freshID()
	r.board.setLogHorizon(id - 1)
	higher := r.issueUpdated("ELSE-1", "todo", 2)
	r.store(higher)
	seq := r.publishProjectUpdate(id, r.projectUpdate(id, 50))
	testwait.Eventually(t, "the daemon to read the event log for the future project update again", func() bool {
		return r.processedAs("dispatch", rankCueMarker(r, id)) || len(r.board.logReadsAfter(id-1)) >= 2
	})
	requireRankCueAbsent(t, r, id, read)

	r.handled(seq)
	requireRankCueAbsent(t, r, id, read)
	deliveries := requireRankCueGivenUp(t, r, seq)
	pages := r.board.logReadsAfter(id - 1)
	if len(pages) < deliveries {
		t.Fatalf("the daemon read the event log %d times for the future project update it gave up after %d deliveries, want a read at each delivery", len(pages), deliveries)
	}
	for _, page := range pages {
		if page.Through != id-1 || page.Limit != 1 || len(page.IDs) != 0 {
			t.Fatalf("future project lookup = %+v, want an empty one-event page through the safe horizon %d", page, id-1)
		}
	}
	if lines := r.notStoredLines(projectCueSubject(r), id); len(lines) != 0 {
		t.Fatalf("the future project update above the safe horizon was logged as not stored: %v", lines)
	}

	r.board.storeEvent("", id, r.projectUpdate(id, 2))
	r.board.setLogHorizon(higher.ID)
	requireRealRankCue(t, r, id, read,
		func() uint64 { return r.publishProjectUpdate(id, r.projectUpdate(id, 2)) },
		fmt.Sprintf("A Dispatch update may have changed the rank setting of %s.", r.cfg.Project))
}

func TestReadbackRankGapAndAbsentForeignEventWarnAndLeaveTheDecisionValid(t *testing.T) {
	t.Parallel()
	r, read, _ := newRankCueBus(t)
	warnOfRankGapAndAbsentForeignEvent(t, r, read)
	if state := r.rankState(); state.Decision == nil || state.Unread != nil || !reflect.DeepEqual(state, read) {
		t.Fatalf("rank state after the gap and the forged foreign event = %+v (unread %+v), want the held decision still valid", state.Decision, state.Unread)
	}
}

func TestReadbackRankGenuineForeignEventUnderTheAbsentIDInvalidatesOnce(t *testing.T) {
	t.Parallel()
	r, read, _ := newRankCueBus(t)
	foreign := warnOfRankGapAndAbsentForeignEvent(t, r, read)
	foreign.Seq = 2
	r.store(foreign)
	requireRealRankCue(t, r, foreign.ID, read, func() uint64 { return r.publishForeign(foreign) },
		"A newer Dispatch observation changed OTHER-1.")
}

func boundRankCueRetries(o *overrides) {
	o.editIntakeSpec = func(spec *intake.ConsumerSpec) {
		spec.NakDelay, spec.NakDelayCap = 10*time.Millisecond, 40*time.Millisecond
		spec.GiveUpDeliveries, spec.GiveUpAfter = 3, 300*time.Millisecond
	}
}

func warnOfRankGapAndAbsentForeignEvent(t *testing.T, r *busRig, read record.RankState) busEvent {
	t.Helper()
	gap := r.board.skipEventID()
	var next map[string]any
	if err := json.Unmarshal(r.issueUpdated("ELSE-1", "todo", 2).raw(), &next); err != nil {
		t.Fatal(err)
	}
	r.board.storeNext(next)
	gapSeq := r.publishProjectUpdate(gap, r.projectUpdate(gap, 50))
	r.handled(gapSeq)
	requireRankCueAcknowledged(t, r, gapSeq)
	requireRankCueAbsent(t, r, gap, read)
	line := r.assertOneNotStoredWarning(projectCueSubject(r), gap)
	if line["project"] != r.cfg.Project || fmt.Sprint(line["seq"]) != "50" ||
		!strings.Contains(fmt.Sprint(line["dispatch_answer"]), fmt.Sprintf("higher than %d", gap)) {
		t.Fatalf("gap warning = %v, want project %s, claimed sequence 50 and the higher-id answer", line, r.cfg.Project)
	}
	pages := r.board.logReadsAfter(gap - 1)
	if len(pages) == 0 {
		t.Fatal("the gap was acknowledged without a read of the event log")
	}
	for _, page := range pages {
		if page.Limit != 1 || len(page.IDs) != 1 || page.IDs[0] <= gap || page.Through < page.IDs[0] {
			t.Fatalf("gap lookup = %+v, want the next stored event above %d within the safe horizon", page, gap)
		}
	}

	r.store(r.issueUpdated("OTHER-1", "todo", 1))
	foreign := r.issueUpdated("OTHER-1", "todo", 50)
	foreignSeq := r.publishForeign(foreign)
	r.handled(foreignSeq)
	requireRankCueAcknowledged(t, r, foreignSeq)
	requireRankCueAbsent(t, r, foreign.ID, read)
	line = r.assertOneNotStoredWarning(foreignCueSubject(foreign), foreign.ID)
	if line["issue"] != foreign.Key || line["dispatch_answer"] != "[]" || fmt.Sprint(line["seq"]) != "50" {
		t.Fatalf("foreign warning = %v, want issue %s, the empty issue feed and claimed sequence 50", line, foreign.Key)
	}
	reads := r.board.idReadsOf(foreign.ID)
	if len(reads) == 0 {
		t.Fatal("the absent foreign event was acknowledged without a read of its issue's events")
	}
	for _, got := range reads {
		if got.Issue != foreign.Key {
			t.Fatalf("foreign lookup = %+v, want the foreign issue's own events", got)
		}
	}
	return foreign
}

func requireRankCueAcknowledged(t *testing.T, r *busRig, seq uint64) {
	t.Helper()
	var failures int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from intake_failures where consumer = $1 and stream_seq = $2`,
		"legion-go-"+r.cfg.Project+"-dispatch", int64(seq)).Scan(&failures); err != nil {
		t.Fatal(err)
	}
	if failures != 0 {
		t.Fatalf("stream message %d left %d failure records, want it acknowledged, which clears them, and not given up", seq, failures)
	}
}
