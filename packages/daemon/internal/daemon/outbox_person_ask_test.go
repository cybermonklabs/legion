package daemon

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnOldPersonAskFinishesWithoutADispatchWrite(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		t.Errorf("the old row sent %s %s to Dispatch", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	now := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	runner.dispatch = dispatch.New(server.URL, dispatch.BearerTransport("fixture-token", nil))
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-17", record.PersonAsk{
		Question: "Is this a defect to fix?", Options: []string{"Fix in a new issue", "Not a defect"}, Urgency: "med", Episode: "closed-check-failed:1",
	}, now.Add(-time.Minute)))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := outboxRows(t, runner.pool); rows != 0 || calls.Load() != 0 || len(listener.attemptedTopics()) != 0 {
		t.Fatalf("%d queued rows, %d Dispatch requests and %v topics; want no rows or sends", rows, calls.Load(), listener.attemptedTopics())
	}
}
