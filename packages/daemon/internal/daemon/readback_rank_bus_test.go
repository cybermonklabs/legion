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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Each row starts the whole daemon and lets its rank reader accept Dispatch's decision. The
// read set watches both a project and a foreign issue. Subsequent rank reads stay held, so the
// persisted read-to-unread transition cannot be hidden by a replacement decision. The future
// project's give-up uses hold_release_test.go's controlled consumers on the same durable and
// database, with real NATS deliveries and the real HTTP client, not a production timing switch.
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
		seq := r.publishProjectUpdate(id, r.projectUpdate(id, 50))
		marker := rankCueMarker(r, id)
		// The exemption control commits a marker instead of reading HTTP. Either that effect
		// or a second lookup ends the barrier, so the control fails on state, not a timeout.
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

	for _, hasAccessRow := range []bool{false, true} {
		name := "scoped visibility event invalidates rank"
		if !hasAccessRow {
			name = "without the access filter the visibility event leaves rank unchanged"
		}
		t.Run(name, func(t *testing.T) {
			r := newBusRig(t)
			r.cfg.ScopedNATSIntake = true
			r.board.rankInputs = dispatch.RankReadSet{
				Projects: map[string]int64{r.cfg.Project: 1, "OTHER": 1},
				Issues:   map[string]int64{"OTHER-1": 1},
			}
			r.boot()
			read := waitRankCueDecision(t, r, 0, time.Time{})
			release := r.board.holdRankReads()
			defer release()
			ctx := t.Context()
			const stream = "ENVOY_NOTIFICATIONS"
			stem := "legion-go-" + r.cfg.Project
			if !hasAccessRow {
				consumer, err := r.js.Consumer(ctx, stream, stem+"-project-access")
				if err != nil {
					t.Fatal(err)
				}
				cfg := consumer.CachedInfo().Config
				cfg.FilterSubject = "notifications.dispatch.project.NOTWATCHED.project.access_changed"
				if _, err := r.js.UpdateConsumer(ctx, stream, cfg); err != nil {
					t.Fatal(err)
				}
			}
			id := r.freshID()
			var event map[string]any
			if err := json.Unmarshal(r.projectUpdate(id, 2), &event); err != nil {
				t.Fatal(err)
			}
			event["type"] = "project.access_changed"
			event["payload"] = map[string]any{"project": r.cfg.Project, "change": "visibility", "visibility": "public", "rank_revision": 2}
			raw, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			r.board.storeEvent("", id, raw)
			r.board.setLogHorizon(id)
			subject := "notifications.dispatch.project." + r.cfg.Project + ".project.access_changed"
			r.publishEnvelope(subject, dispatchEnvelope(subject, id, raw))
			if hasAccessRow {
				r.waitProcessedAs("dispatch", rankCueMarker(r, id))
				state := r.rankState()
				if state.Unread == nil || !strings.Contains(state.Unread.Reason, "rank setting of "+r.cfg.Project+".") {
					t.Fatalf("visibility event did not invalidate the accepted rank: %+v", state)
				}
				return
			}
			// The other rank lane must still read a later bus event. A
			// stopped daemon cannot make this control report success.
			barrierSubject := "notifications.dispatch.project.ELSE.project.updated"
			barrier := r.publishEnvelope(barrierSubject, dispatchEnvelope(barrierSubject, id+1, raw))
			testwait.Eventually(t, "the public rank durable to acknowledge the unrelated project event", func() bool {
				consumer, err := r.js.Consumer(ctx, stream, stem+"-project")
				return err == nil && consumer.CachedInfo().AckFloor.Stream >= barrier
			})
			requireRankCueAbsent(t, r, id, read)
		})
	}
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

// The existing controlled-consumer give-up harness shortens only ConsumerSpec's test bounds.
// It takes over the stopped daemon's durable and failed delivery, retaining the actual bus,
// HTTP project-event reader and database failure journal. The whole daemon is restarted by
// the caller before the real event is stored and delivered.
func giveUpFutureRankCue(t *testing.T, r *busRig, seq uint64, id int64, read record.RankState) {
	t.Helper()
	r.d.stop()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := dispatch.New(r.board.url, api.DaemonAPIVersion(), transport)
	consumers, err := intake.OpenConsumers(t.Context(), r.js, r.st.Pool(), intake.ConsumerSpec{
		Project: r.cfg.Project, Repositories: []ghrepo.Repository{ghrepo.MustParse(liveRepo)},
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
