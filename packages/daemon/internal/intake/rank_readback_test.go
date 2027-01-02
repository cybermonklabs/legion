package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestRankCuesAreReadBackBeforeTheyApply(t *testing.T) {
	t.Parallel()
	t.Run("stored_project_fields", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		delivered := editedEnvelope(t, envelope, func(event map[string]any) { event["seq"], event["id"] = 102, 9005 })
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		d := r.deliver(r.message(subject, delivered, 10, readBackStored))
		r.requireRankReads(t, []feedRead{{"ACME", 5}})
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:ACME:dispatch-5")
		r.requireNothingPrepared(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("project_gap", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		envelope = envelopeWithID(t, editedEnvelope(t, envelope, func(event map[string]any) { event["seq"] = 102 }), "dispatch-4")
		r.setProjectAnswer(readBackCapture(t, "log-gap.json"))
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, []feedRead{{"ACME", 4}})
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNotStoredLine(t, notStoredWant{subject: subject, eventID: "dispatch-4", read: true, seq: 102})
		lines := r.linesSaying(DispatchEventNotStoredLine)
		if len(lines) == 1 && (lines[0]["project"] != "ACME" || !strings.Contains(fmt.Sprint(lines[0]["dispatch_answer"]), "higher than 4")) {
			t.Errorf("gap diagnostic = %v, want subject project ACME and a higher first id, never an empty page", lines[0])
		}
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("project_beyond_horizon_redelivery", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		first := r.deliver(r.message(subject, envelope, 10, readBackStored))
		requireAsked(t, first, 0, 0, 1)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		if failure, found := r.openFailure(10); !found || failure.GivenUp() || !strings.Contains(failure.LastError, dispatch.ErrEventBeyondHorizon.Error()) {
			t.Errorf("failed future lookup = %+v (found %t), want an open beyond-horizon failure", failure, found)
		}
		again := r.deliver(first.deliveredAgain(2))
		requireAsked(t, again, 0, 0, 1)
		r.requireNotProcessed(t)
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		real := r.deliver(first.deliveredAgain(3))
		r.requireRankReads(t, []feedRead{{"ACME", 5}, {"ACME", 5}, {"ACME", 5}})
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:ACME:dispatch-5")
		if failure, found := r.openFailure(10); found {
			t.Errorf("successful redelivery left an open failure: %+v", failure)
		}
		requireAsked(t, real, 1, 0, 0)
	})

	t.Run("project_beyond_horizon_giveup", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		clock := clocktest.New(readBackNow)
		r.run.spec.Clock = clock
		r.run.spec.GiveUpDeliveries, r.run.spec.GiveUpAfter = 2, time.Second
		first := r.deliver(r.message(subject, envelope, 10, readBackStored))
		requireAsked(t, first, 0, 0, 1)
		clock.Advance(time.Second)
		last := r.deliver(first.deliveredAgain(2))
		requireAsked(t, last, 0, 1, 0)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		given, found := r.openFailure(10)
		if !found || !given.GivenUp() || given.GiveUpReason != record.GiveUpBound {
			t.Fatalf("future lookup give-up = %+v (found %t), want the existing bound", given, found)
		}
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		real := r.deliver(r.message(subject, envelope, 11, readBackStored))
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:ACME:dispatch-5")
		requireAsked(t, real, 1, 0, 0)
	})

	t.Run("a_duplicate_makes_no_read", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		decoded, err := decodeMessage(subject, "ACME", envelope)
		if err != nil || decoded.Fact == nil {
			t.Fatalf("decode duplicate cue = %+v, %v", decoded, err)
		}
		if _, err := ApplyFact(context.Background(), r.pool, decoded.Source, decoded.EventID, decoded.Fact); err != nil {
			t.Fatal(err)
		}
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, nil)
		r.requireNothingHandled(t)
		r.requireProcessedOnce(t, decoded.EventID)
		if len(r.linesSaying(droppedDuplicateLine)) != 1 {
			t.Errorf("duplicate did not log its marker: %s", r.logs.String())
		}
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("future_project_giveup_replay", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		given := r.givenUp(subject, envelope, 10)
		if replayed := r.replay(given.ID); replayed.Outcome != ReplayFailed || !strings.Contains(replayed.Error, dispatch.ErrEventBeyondHorizon.Error()) {
			t.Errorf("future project replay = %+v, want a beyond-horizon failure", replayed)
		}
		kept := replayedRecord(t, r.raw, given.ID)
		if !kept.ClosedAt.IsZero() || !strings.Contains(kept.LastError, dispatch.ErrEventBeyondHorizon.Error()) {
			t.Errorf("future project give-up = %+v, want it open with its failed read", kept)
		}
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		if replayed := r.replay(given.ID); replayed.Outcome != ReplayApplied {
			t.Errorf("stored project replay = %+v, want applied", replayed)
		}
		r.requireRankReads(t, []feedRead{{"ACME", 5}, {"ACME", 5}})
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:ACME:dispatch-5")
		if closed := replayedRecord(t, r.raw, given.ID); closed.ClosedHow != record.IntakeApplied {
			t.Errorf("stored project's replayed give-up = %+v, want closed as applied", closed)
		}
	})

	t.Run("rank_markers_are_not_wire_ids", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		envelope = envelopeWithID(t, envelope, "rank:ACME:dispatch-5")
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, nil)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNotStoredLine(t, notStoredWant{subject: subject, eventID: "rank:ACME:dispatch-5"})
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("stored_project_with_no_fact", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		r.setProjectAnswer(editedProjectAnswer(t, func(event map[string]any) { event["type"] = "project.created" }))
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, []feedRead{{"ACME", 5}})
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("failed_stored_rank_decode", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t)
		subject, envelope := capturedProjectEnvelope(t)
		r.setProjectAnswer(editedProjectAnswer(t, func(event map[string]any) { event["seq"] = "not a sequence" }))
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, []feedRead{{"ACME", 5}})
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		requireAsked(t, d, 0, 0, 1)
	})
}

type rankReadBack struct {
	*readBack
	projectAnswer []byte
	mu            sync.Mutex
	projectReads  []feedRead
	requests      []string
}

func newRankReadBack(t *testing.T) *rankReadBack {
	t.Helper()
	r := &rankReadBack{readBack: newReadBackOn(t, migratedPool(t)), projectAnswer: readBackCapture(t, "log-beyond-horizon.json")}
	r.run.spec.Project = "ACME"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/v2/events" {
			t.Errorf("unexpected Dispatch read %s", request.URL)
			http.NotFound(w, request)
			return
		}
		r.mu.Lock()
		r.requests = append(r.requests, request.Method+" "+request.URL.RequestURI())
		answer := fmt.Appendf(nil, `{"items":%s,"total":null,"limit":1,"offset":0}`, r.projectAnswer)
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, dispatchtest.Contract, server.Client().Transport)
	r.run.spec.ReadDispatchProjectEvent = func(ctx context.Context, project string, id int64) (json.RawMessage, bool, error) {
		r.mu.Lock()
		r.projectReads = append(r.projectReads, feedRead{project, id})
		r.mu.Unlock()
		return client.ProjectEvent(ctx, project, id)
	}
	return r
}

func (r *rankReadBack) setProjectAnswer(answer []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.projectAnswer = answer
}

func editedProjectAnswer(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()
	var events []json.RawMessage
	if err := json.Unmarshal(readBackCapture(t, "project-updated.log.json"), &events); err != nil || len(events) != 1 {
		t.Fatalf("read captured project log: %v, %d events", err, len(events))
	}
	event := editedJSON(t, events[0], edit)
	answer, err := json.Marshal([]json.RawMessage{event})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func (r *rankReadBack) requireRankReads(t *testing.T, projects []feedRead) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !reflect.DeepEqual(r.projectReads, projects) {
		t.Errorf("rank reads = %v, want %v", r.projectReads, projects)
	}
	var want []string
	for _, read := range projects {
		want = append(want, fmt.Sprintf("GET /api/v2/events?after=%d&limit=1", read.id-1))
	}
	if !reflect.DeepEqual(r.requests, want) {
		t.Errorf("Dispatch requests = %v, want %v", r.requests, want)
	}
}

func readBackCapture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(readBackDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func capturedProjectEnvelope(t *testing.T) (string, []byte) {
	t.Helper()
	envelope := readBackCapture(t, "project-updated.envelope.json")
	var head envoyEnvelope
	if err := json.Unmarshal(envelope, &head); err != nil {
		t.Fatal(err)
	}
	return head.Topic, envelope
}

func ownProjectEnvelope(t *testing.T, project string) (string, []byte) {
	t.Helper()
	_, envelope := capturedProjectEnvelope(t)
	return projectEventSubject(project, "project.updated"), editedEnvelope(t, envelope, func(event map[string]any) {
		event["project"], object(t, event, "payload")["key"] = project, project
	})
}
