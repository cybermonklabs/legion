package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A listener's failed-forward event can reach the exception subscriber before its HTTP success
// reaches the outbox executor. That success must not turn a queued retry, or a terminal failure,
// into a delivery in the durable records endpoint.
func TestAFailedForwardBeforeThePublishAnswerCannotBecomeADelivery(t *testing.T) {
	t.Parallel()
	for _, final := range []bool{false, true} {
		t.Run(fmt.Sprintf("final_copy_%t", final), func(t *testing.T) {
			ctx := context.Background()
			var rig *noReaderReholdRig
			var reported atomic.Bool
			var failure []byte
			reportResult := make(chan error, 1)
			target := 0
			if final {
				target = len(noticeReholdDelays)
			}
			architect := architectTopic(t, "LEGION-1")
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
					_, _ = w.Write([]byte(`{"holder":"ses_arch","holder_state":"live"}`))
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
					http.Error(w, "unexpected listener route", http.StatusNotFound)
					return
				}
				var body struct {
					Topic   string `json:"topic"`
					Payload string `json:"payload"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				var notice record.Notice
				if err := json.Unmarshal([]byte(body.Payload), &notice); err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				if body.Topic == architect && notice.Kind == record.WorkspaceNoReaderNotice && notice.Resends == target && reported.CompareAndSwap(false, true) {
					// The listener has answered 200, but its body has not reached the executor.
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					reportResult <- rig.runner.rehold(ctx, failure)
				}
				_, _ = w.Write([]byte(`{"event_id":"tester-publish","holder":"ses_arch","holder_state":"live"}`))
			}))
			defer listener.Close()
			rig = newNoReaderReholdRig(t, false, notify.New(listener.URL, ""))
			failure = rig.report(t, "evt-before-http-answer", target)
			if final {
				enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, "LEGION-1", rig.copyOf(target), rig.clock))
			}
			if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the real HTTP publish: %v", err)
			}
			if !reported.Load() {
				t.Fatal("the listener never emitted its failed-forward report")
			}
			if err := testwait.Receive(t, "the failed-forward report's rehold", reportResult); err != nil {
				t.Fatalf("process the failed-forward report: %v", err)
			}

			records := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
				Pool: rig.pool, Project: "legion", DispatchProject: "LEGION", OperatorToken: testOperatorToken, Log: quietLogger(),
			}).Handler)
			defer records.Close()
			response, err := operatorGet(ctx, records.Client(), records.URL+"/legion/v1/issues/pod-release-records?issue=LEGION-1")
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("records HTTP status %d", response.StatusCode)
			}
			var view api.PodReleaseRecordsView
			if err := json.NewDecoder(response.Body).Decode(&view); err != nil {
				t.Fatal(err)
			}
			if len(view.Observations) != 1 {
				t.Fatalf("records contain %d observations, want one", len(view.Observations))
			}
			got := view.Observations[0].ArchitectNotice
			if got.DeliveredAt != nil || got.Outcome == store.NoReaderDelivered {
				t.Fatalf("failed forward became a delivery after its HTTP answer: %+v", got)
			}
			if final {
				if got.Queued || !strings.Contains(got.Outcome, "not delivered:") {
					t.Fatalf("last failed copy must end undelivered, got %+v", got)
				}
			} else if !got.Queued || got.Outcome != "" {
				t.Fatalf("failed publish must wait for its copy with no delivered outcome, got %+v", got)
			}
		})
	}
}
