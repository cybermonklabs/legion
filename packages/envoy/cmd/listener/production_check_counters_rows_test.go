package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// growCounterRecords grows both records by the union of several registrations, not by sending
// a request larger than the route accepts. The wildcard keeps the consumer's filter small.
func growCounterRecords(t *testing.T, r *termWeightRig, id string) []string {
	t.Helper()
	topics := kvchunktest.Topics("merged_counter", 300)
	for start := 1; start < len(topics); start += 100 {
		batch := append([]string{topics[0]}, topics[start:min(start+100, len(topics))]...)
		body := consumerRegistration(id, "counter", batch...)
		if len(body) >= apiBodyLimit {
			t.Fatalf("growth request is %d bytes, want below the route's %d-byte limit", len(body), apiBodyLimit)
		}
		r.request(t, http.MethodPost, "/v1/interests/subscribe", body)
	}
	for _, kv := range []nats.KeyValue{r.interests, r.knownRows} {
		kvchunktest.HeadLayout(t, kv, id)
	}
	return topics
}

func counterRegister(t *testing.T, r *termWeightRig, id string, topics []string) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(id, "counter", topics...))))
	return answer
}

func counterOtherPrincipal(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	record, found := r.known.Get(id)
	if !found {
		t.Fatal("the known store's copy has no full record before the principal change")
	}
	record.Principal = "earlier@example.com"
	admission, err := r.known.AdmitRegistration(testwait.Context(t), id, record.Principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil); err != nil {
		t.Fatal(err)
	}
}

func counterRecordWants(term string, w *counterWindow) map[string]int64 {
	return map[string]int64{`RecordWrites{term="` + term + `"}`: w.sent(1, 2)}
}

func counterClaim(t *testing.T, r *termWeightRig, id, role string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, id, role))
}

func counterPrune(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	r.deps.consumers.admissions.admit(id, []string{"COUNTER"})
	r.deps.repositories = &edgeRepositories{
		now: r.stamp.Now, logger: logging.NewWithWriter("test", io.Discard),
		answers:   map[string]repositoryAnswer{"COUNTER": {readAt: r.stamp.Now()}},
		unremoved: map[string]bool{},
	}
	pruneEdgeInterests(testwait.Context(t), r.deps, "test-machine")
}

func counterAdminDelete(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+id, nil))
	if answer.Code != http.StatusNoContent {
		t.Fatalf("administrative interest delete = %d %s, want 204", answer.Code, answer.Body.String())
	}
}
