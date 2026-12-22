package daemon

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Each row starts the whole daemon and lets its rank reader accept Dispatch's decision. The
// read set watches both a project and a foreign issue. Subsequent rank reads stay held, so the
// persisted read-to-unread transition cannot be hidden by a replacement decision. The real
// HTTP log and JetStream settlement show whether the future project cue fails before applying.
func TestAForgedRankCueLeavesTheRealCueItsInvalidation(t *testing.T) {
	t.Parallel()
	t.Run("a forged future project update", func(t *testing.T) {
		r, read, release := newRankCueBus(t)
		id := r.freshID()
		r.board.setLogHorizon(id - 1)
		// A stored higher event is not readable yet either: the log must honor its horizon,
		// not simply return the next stored event and misclassify this future id as a gap.
		higher := r.issueUpdated("ELSE-1", "todo", 2)
		r.store(higher)
		settlements := subscribeDispatchSettlements(t, r.js, r.cfg.Project)
		seq := r.publishProjectUpdate(id, r.projectUpdate(id, 50))
		marker := rankCueMarker(r, id)
		// The exemption control commits a marker instead of reading HTTP. Check for either
		// effect so it fails on the forged state, not on a missing broker advisory.
		testwait.Eventually(t, "the future cue to read Dispatch or commit a forged marker", func() bool {
			return r.processedAs("dispatch", marker) || len(r.board.logReadsAfter(id-1)) > 0
		})
		requireRankCueAbsent(t, r, id, read)
		requireDroppedDispatchDelivery(t, settlements, r.st.Pool(), r.cfg.Project, seq)
		requireRankCueAbsent(t, r, id, read)
		pages := r.board.logReadsAfter(id - 1)
		if len(pages) != 1 || pages[0].Through != id-1 || pages[0].Limit != 1 || len(pages[0].IDs) != 0 {
			t.Fatalf("future project lookups = %+v, want one empty one-event page through %d", pages, id-1)
		}
		if lines := r.notStoredLines(projectCueSubject(r), id); len(lines) != 0 {
			t.Fatalf("an inconclusive empty log page was logged as not stored: %v", lines)
		}

		// Boot the whole daemon again, with the event still absent, and let its own reader
		// restore the accepted decision and in-memory foreign watch after the restart.
		beforeRestart := r.board.rankReadCount()
		release()
		r.restart(nil)
		read = waitRankCueDecision(t, r, beforeRestart, read.Decision.RequestedAt)
		r.board.holdRankReads()
		r.board.storeEvent("", id, r.projectUpdate(id, 2))
		r.board.setLogHorizon(higher.ID)
		requireRealRankCue(t, r, id, read,
			func() uint64 { return r.publishProjectUpdate(id, r.projectUpdate(id, 2)) },
			fmt.Sprintf("A Dispatch update may have changed the rank setting of %s.", r.cfg.Project))
	})

	t.Run("a gap id", func(t *testing.T) {
		r, read, _ := newRankCueBus(t)
		id := r.board.skipEventID()
		// The next event belongs to an unrelated issue, not the subject's project. A global
		// log must include it and prove this gap, rather than answer an empty project feed.
		higher := r.issueUpdated("ELSE-1", "todo", 2)
		var event map[string]any
		if err := json.Unmarshal(higher.raw(), &event); err != nil {
			t.Fatal(err)
		}
		r.board.storeNext(event)
		r.handled(r.publishProjectUpdate(id, r.projectUpdate(id, 50)))
		requireRankCueAbsent(t, r, id, read)
		r.assertOneNotStoredWarning(projectCueSubject(r), id)
		pages := r.board.logReadsAfter(id - 1)
		if len(pages) == 0 {
			t.Fatal("the gap was acknowledged without a global-log lookup")
		}
		for _, page := range pages {
			if page.Limit != 1 || len(page.IDs) != 1 || page.IDs[0] <= id || page.Through < page.IDs[0] {
				t.Fatalf("gap lookup = %+v, want the next stored event above %d within the safe horizon", page, id)
			}
		}
		line := r.notStoredLines(projectCueSubject(r), id)[0]
		if fmt.Sprint(line["seq"]) != "50" || !strings.Contains(fmt.Sprint(line["dispatch_answer"]), fmt.Sprintf("higher than %d", id)) {
			t.Fatalf("gap warning = %v, want claimed sequence 50 and the higher-id answer", line)
		}
	})

	t.Run("a forged future foreign issue event", func(t *testing.T) {
		r, read, _ := newRankCueBus(t)
		event := r.issueUpdated("OTHER-1", "todo", 50)
		r.handled(r.publishForeign(event))
		requireRankCueAbsent(t, r, event.ID, read)
		subject := foreignCueSubject(event)
		r.assertOneNotStoredWarning(subject, event.ID)
		if reads := r.board.idReadsOf(event.ID); len(reads) == 0 {
			t.Fatal("the foreign cue was acknowledged without reading its issue feed")
		} else {
			for _, read := range reads {
				if read.Issue != event.Key {
					t.Fatalf("foreign lookup = %+v, want the foreign issue's own feed", read)
				}
			}
		}
		line := r.notStoredLines(subject, event.ID)[0]
		if line["dispatch_answer"] != "[]" || fmt.Sprint(line["seq"]) != "50" {
			t.Fatalf("foreign warning = %v, want the empty issue feed and claimed sequence 50", line)
		}
		event.Seq = 2
		r.store(event)
		requireRealRankCue(t, r, event.ID, read, func() uint64 { return r.publishForeign(event) },
			"A newer Dispatch observation changed OTHER-1.")
	})
}

func rankCueMarker(r *busRig, id int64) string {
	return "rank:" + r.cfg.Project + ":" + intake.DispatchEventID(id)
}

func newRankCueBus(t *testing.T) (*busRig, record.RankState, func()) {
	t.Helper()
	r := newBusRig(t)
	r.board.rankInputs = dispatch.RankReadSet{
		Projects: map[string]int64{r.cfg.Project: 1, "OTHER": 1},
		Issues:   map[string]int64{"OTHER-1": 1},
	}
	r.boot()
	read := waitRankCueDecision(t, r, 0, time.Time{})
	return r, read, r.board.holdRankReads()
}

func waitRankCueDecision(t *testing.T, r *busRig, afterReads int, prevRequestedAt time.Time) record.RankState {
	t.Helper()
	return testwait.Until(t, "the daemon's rank reader to accept the watched decision", func() (record.RankState, bool) {
		state := r.rankState()
		ready := r.board.rankReadCount() > afterReads && state.Decision != nil && state.Unread == nil &&
			!state.Decision.RequestedAt.Equal(prevRequestedAt) &&
			state.Decision.ReadSet.Projects[r.cfg.Project] == 1 && state.Decision.ReadSet.Projects["OTHER"] == 1 &&
			state.Decision.ReadSet.Issues["OTHER-1"] == 1
		return state, ready
	})
}

func requireRankCueAbsent(t *testing.T, r *busRig, id int64, read record.RankState) {
	t.Helper()
	var problems []string
	if r.processedAs("dispatch", rankCueMarker(r, id)) || r.processed(id) {
		problems = append(problems, fmt.Sprintf("wrote a processed marker (rank:%s:dispatch-%d or dispatch-%d)", r.cfg.Project, id, id))
	}
	if state := r.rankState(); !reflect.DeepEqual(state, read) {
		problems = append(problems, fmt.Sprintf("changed the accepted rank decision (unread=%+v)", state.Unread))
	}
	if len(problems) > 0 {
		t.Fatalf("forged cue dispatch-%d %s; want no processed marker and the same decision still read", id, strings.Join(problems, " and "))
	}
}

func requireRealRankCue(t *testing.T, r *busRig, id int64, read record.RankState, publish func() uint64, reason string) {
	t.Helper()
	r.handled(publish())
	r.waitProcessedAs("dispatch", rankCueMarker(r, id))
	state := r.rankState()
	if !reflect.DeepEqual(state.Decision, read.Decision) || state.Unread == nil || state.Unread.Reason != reason {
		t.Fatalf("real cue dispatch-%d left rank unread %+v; want the held decision invalidated by %q", id, state.Unread, reason)
	}
	// Deliver it again: the scoped marker must leave the accepted decision and its first
	// invalidation unchanged. Count persisted applications, never HTTP calls or callbacks.
	r.handled(publish())
	if again := r.rankState(); !reflect.DeepEqual(again, state) {
		t.Fatalf("duplicate cue dispatch-%d changed the rank state: %+v, want %+v", id, again, state)
	}
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, rankCueMarker(r, id)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || r.processed(id) {
		t.Fatalf("real cue dispatch-%d left %d scoped applications or an unscoped marker, want exactly one scoped application", id, count)
	}
}
