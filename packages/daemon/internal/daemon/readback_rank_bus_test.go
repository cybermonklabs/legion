package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAForgedProjectCueTakesNothingFromTheRealOne(t *testing.T) {
	t.Parallel()
	t.Run("a forged future project update", func(t *testing.T) {
		r, read := newRankCueBus(t)
		id := r.freshID()
		r.board.setLogHorizon(id - 1)
		higher := r.issueUpdated("ELSE-1", "todo", 2)
		r.store(higher)
		seq := r.publishProjectUpdate(id, r.projectUpdate(id, 50))
		marker := rankCueMarker(r, id)
		testwait.Eventually(t, "the future cue to retry or commit a forged marker", func() bool {
			return r.processedAs("dispatch", marker) || len(r.board.logReadsAfter(id-1)) >= 2
		})
		requireRankCueAbsent(t, r, id, read)
		for _, page := range r.board.logReadsAfter(id - 1) {
			if page.Through != id-1 || page.Limit != 1 || len(page.IDs) != 0 {
				t.Fatalf("future project lookup = %+v, want an empty one-event page through %d", page, id-1)
			}
		}
		if lines := r.notStoredLines(projectCueSubject(r), id); len(lines) != 0 {
			t.Fatalf("an inconclusive empty log page was logged as not stored: %v", lines)
		}

		giveUpFutureRankCue(t, r, seq, id, read)
		beforeRestart := r.board.rankReadCount()
		r.restart(nil)
		read = waitForOrderInForce(t, r, beforeRestart)
		r.board.storeEvent("", id, r.projectUpdate(id, 2))
		r.board.setLogHorizon(higher.ID)
		requireRealRankCue(t, r, id, read, func() uint64 { return r.publishProjectUpdate(id, r.projectUpdate(id, 2)) })
	})

	t.Run("a gap id", func(t *testing.T) {
		r, read := newRankCueBus(t)
		id := r.board.skipEventID()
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
}

func rankCueMarker(r *busRig, id int64) string {
	return "rank:" + r.cfg.Project + ":" + intake.DispatchEventID(id)
}

func newRankCueBus(t *testing.T) (*busRig, record.RankState) {
	t.Helper()
	r := newBusRig(t)
	r.boot()
	return r, waitForOrderInForce(t, r, 0)
}

func waitForOrderInForce(t *testing.T, r *busRig, afterReads int) record.RankState {
	t.Helper()
	return testwait.Until(t, "the daemon to have Dispatch's order in force", func() (record.RankState, bool) {
		state := r.rankState()
		return state, r.board.rankReadCount() > afterReads && state.Decision != nil && state.Unread == nil
	})
}

func requireRankCueAbsent(t *testing.T, r *busRig, id int64, read record.RankState) {
	t.Helper()
	var problems []string
	if r.processedAs("dispatch", rankCueMarker(r, id)) || r.processed(id) {
		problems = append(problems, fmt.Sprintf("wrote a processed marker (rank:%s:dispatch-%d or dispatch-%d)", r.cfg.Project, id, id))
	}
	if state := r.rankState(); !reflect.DeepEqual(state, read) {
		problems = append(problems, fmt.Sprintf("changed the order (%+v, unread %+v)", state.Decision, state.Unread))
	}
	if len(problems) > 0 {
		t.Fatalf("forged cue dispatch-%d %s; want no processed marker and the same order in force", id, strings.Join(problems, " and "))
	}
}

func requireRealRankCue(t *testing.T, r *busRig, id int64, read record.RankState, publish func() uint64) {
	t.Helper()
	r.handled(publish())
	r.waitProcessedAs("dispatch", rankCueMarker(r, id))
	r.handled(publish())
	if state := r.rankState(); !reflect.DeepEqual(state, read) {
		t.Fatalf("the cue dispatch-%d, which gives no order, changed the order: %+v, unread %+v; want %+v", id, state.Decision, state.Unread, read.Decision)
	}
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, rankCueMarker(r, id)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || r.processed(id) {
		t.Fatalf("real cue dispatch-%d left %d scoped applications or an unscoped marker, want exactly one scoped application", id, count)
	}
}

func giveUpFutureRankCue(t *testing.T, r *busRig, seq uint64, id int64, read record.RankState) {
	t.Helper()
	r.d.stop()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := dispatch.New(r.board.url, api.DaemonAPIVersion(), transport)
	consumers, err := intake.OpenConsumers(t.Context(), r.js, r.st.Pool(), intake.ConsumerSpec{
		Project: r.cfg.Project,
		AckWait: time.Second, Logger: slog.New(slog.NewJSONHandler(r.logs, nil)),
		NakDelay: 10 * time.Millisecond, NakDelayCap: 40 * time.Millisecond,
		GiveUpDeliveries: 3, GiveUpAfter: 300 * time.Millisecond,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run) }()
	defer func() {
		cancel()
		if err := testwait.Receive(t, "the controlled consumers to stop", done); err != nil {
			t.Errorf("controlled consumers: %v", err)
		}
	}()
	r.handled(seq)
	requireRankCueAbsent(t, r, id, read)
	var reason, lastError string
	var deliveries int
	if err := r.st.Pool().QueryRow(t.Context(), `select coalesce(give_up_reason, ''), last_error, deliveries from intake_failures
		where consumer = $1 and stream_seq = $2 and given_up_at is not null`,
		"legion-go-"+r.cfg.Project+"-dispatch", int64(seq)).Scan(&reason, &lastError, &deliveries); err != nil {
		t.Fatalf("read the future cue's give-up after its acknowledgement floor moved: %v", err)
	}
	if reason != string(record.GiveUpBound) || deliveries < 3 || !strings.Contains(lastError, dispatch.ErrEventBeyondHorizon.Error()) {
		t.Fatalf("future cue's give-up = %q after %d deliveries, %q; want bound, at least 3 deliveries and the inconclusive HTTP read", reason, deliveries, lastError)
	}
}
