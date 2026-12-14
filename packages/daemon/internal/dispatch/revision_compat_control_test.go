package dispatch

import (
    "context"
    "net/http"
    "net/http/httptest"
    "testing"
)

func TestLegacyClientAcceptsRankRevisions(t *testing.T) {
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
        w.Header().Set("Content-Type", "application/json")
        _, _ = w.Write([]byte(`{"project":"LEGION","rank_order":"priority_first","bands":[{"band":"P1","returned":[],"starting":["LEGION-1"]}],"first":"LEGION-1","holders":[],"read_set":{"issues":{"LEGION-1":3},"projects":{"LEGION":1}},"rank_revisions":{"issues":{"LEGION-1":1},"projects":{"LEGION":0}},"hidden_inputs":false,"read_at":"2026-12-01T14:00:00Z"}`))
    }))
    defer server.Close()
    answer, err := New(server.URL, BearerTransport("token", nil)).DeliveryRank(context.Background(), "LEGION", nil, []string{"LEGION-1"}, nil, []string{"LEGION-1"})
    if err != nil || answer.Decision == nil || answer.Decision.First != "LEGION-1" || answer.Decision.ReadSet.Issues["LEGION-1"] != 3 {
        t.Fatalf("legacy client answer = %+v, %v", answer, err)
    }
}
