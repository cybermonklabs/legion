package daemon

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func readbackConsumerName(r *busRig) string {
	return "legion-go-" + r.cfg.Project + "-dispatch"
}

func readbackConsumer(t *testing.T, r *busRig) *jetstream.ConsumerInfo {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	consumer, err := stream.Consumer(t.Context(), readbackConsumerName(r))
	if err != nil {
		t.Fatalf("open the Dispatch consumer: %v", err)
	}
	return consumer.CachedInfo()
}

func readbackSettled(t *testing.T, r *busRig, seq uint64) bool {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	return testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool {
		consumer, err := stream.Consumer(t.Context(), readbackConsumerName(r))
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= seq
	})
}

func readbackReceipts(t *testing.T, r *busRig, id int64) int {
	t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`,
		intake.DispatchEventID(id)).Scan(&count); err != nil {
		t.Fatalf("count the receipts of dispatch-%d: %v", id, err)
	}
	return count
}

func readbackRequireReceipts(t *testing.T, r *busRig, id int64, want int) {
	t.Helper()
	if got := readbackReceipts(t, r, id); got != want {
		t.Errorf("dispatch-%d has %d receipts, want %d", id, got, want)
	}
}

func readbackExactRead(req *http.Request, key string, id int64) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+key+"/events" &&
		req.URL.Query().Get("ids") == fmt.Sprint(id) && !req.URL.Query().Has("after")
}

func readbackHistoryRead(req *http.Request, key string) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+key+"/events" && !req.URL.Query().Has("ids")
}

func readbackFillHistory(r *busRig, key string, from, through int64) {
	for seq := from; seq <= through; seq++ {
		r.store(r.issueUpdated(key, "in_progress", seq).with(map[string]any{"changed": []string{"title"}}))
	}
	r.board.feed(key, through)
}

func readbackPriorityUpdate(r *busRig, key string, seq int64, priority int) busEvent {
	return r.issueUpdated(key, "in_progress", seq).with(map[string]any{
		"changed": []string{"priority", "resolved_priority"}, "priority": priority, "resolved_priority": priority,
	})
}

func readbackRequireAbsentNotice(t *testing.T, r *busRig, offer busEvent) {
	t.Helper()
	subject := dispatchSubject(offer.Key, offer.Type)
	stream := r.publish(offer)
	settled := readbackSettled(t, r, stream)
	reads := r.board.idReadsOf(offer.ID)
	warnings := r.notStoredLines(subject, offer.ID)
	t.Logf("absent event=%d issue=%s claimed_seq=%d stream=%d settled=%t id_reads=%+v warnings=%+v", offer.ID, offer.Key, offer.Seq, stream, settled, reads, warnings)
	if len(reads) != 1 || reads[0].Issue != offer.Key {
		t.Errorf("the reads of event %d = %+v, want one, under %s", offer.ID, reads, offer.Key)
	}
	if !settled {
		t.Errorf("the notice of absent event %d at visible revision %d stayed unacknowledged at stream message %d", offer.ID, offer.Seq, stream)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings %q naming %s and dispatch-%d = %+v, want one", intake.DispatchEventNotStoredLine, subject, offer.ID, warnings)
	}
	warning := warnings[0]
	project, named := warning["project"]
	if warning["level"] != "WARN" || warning["subject"] != subject || warning["event_id"] != intake.DispatchEventID(offer.ID) ||
		fmt.Sprint(warning["seq"]) != fmt.Sprint(offer.Seq) || !named || project != "" || warning["dispatch_answer"] != "[]" {
		t.Errorf("the warning for absent event %d = %+v, want WARN with subject %s, event_id %s, seq %d, an empty project field and the read result []",
			offer.ID, warning, subject, intake.DispatchEventID(offer.ID), offer.Seq)
	}
	readbackRequireReceipts(t, r, offer.ID, 0)
}
