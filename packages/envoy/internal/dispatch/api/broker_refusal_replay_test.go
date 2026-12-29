package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func TestAKeptBrokerRefusalReplaysItsProblemAndRewritesAnOlderBrokersWords(t *testing.T) {
	t.Parallel()
	broker := newRefusingBroker(t)
	broker.refuse(http.StatusConflict, `{"code":"GRANT_MOVING","error":"`+plantedUpstreamText+`","answer_id":"answer-replay"}`, "")
	handler, database, _ := newTestServer(t, testServerOptions{agentSecretsURL: broker.server.URL})
	const path = "/api/v2/credential-grants/grant1"
	const key = "a-kept-broker-refusal"
	first := keyedRequest(t, handler, http.MethodDelete, path, nil, "alice", key)
	const message = "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again"
	if first.Code != http.StatusConflict || first.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("first refusal = %d %s %s, want a 409 problem", first.Code, first.Header().Get("Content-Type"), first.Body)
	}
	var problem struct {
		dispatchwire.Problem
		AnswerID string `json:"answer_id"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &problem); err != nil || problem.Code != "GRANT_MOVING" ||
		problem.Error != message || problem.Detail != message || problem.AnswerID != "answer-replay" || strings.Contains(first.Body.String(), brokerCanary) {
		t.Fatalf("first refusal = %s, want GRANT_MOVING in Dispatch's words with answer_id: %v", first.Body, err)
	}
	repeat := keyedRequest(t, handler, http.MethodDelete, path, nil, "alice", key)
	if repeat.Code != first.Code || repeat.Header().Get("Content-Type") != first.Header().Get("Content-Type") || repeat.Body.String() != first.Body.String() || !replayed(repeat) {
		t.Fatalf("repeat = %d %s %s, want the first problem byte for byte with replay indicated", repeat.Code, repeat.Header().Get("Content-Type"), repeat.Body)
	}
	seedExec(t, database, "an earlier build's kept broker refusal", `
		update request_keys set response = $3, headers = $4::jsonb
		where login = $1 and idempotency_key = $2`, "alice", key,
		[]byte(`{"code":"GRANT_MOVING","error":"`+plantedUpstreamText+`","answer_id":"answer-replay"}`),
		`{"Content-Type":["application/json"],"Content-Length":["1"]}`)
	older := keyedRequest(t, handler, http.MethodDelete, path, nil, "alice", key)
	if older.Code != first.Code || older.Header().Get("Content-Type") != first.Header().Get("Content-Type") || older.Body.String() != first.Body.String() || !replayed(older) {
		t.Fatalf("an older build's refusal = %d %s %s, want the live problem %s", older.Code, older.Header().Get("Content-Type"), older.Body, first.Body)
	}
	if older.Header().Get("Content-Length") == "1" {
		t.Error("the rewritten replay kept its stale Content-Length")
	}
	if calls := broker.calls(); len(calls) != 1 {
		t.Fatalf("the first refusal and two replays called the broker %d times, want one", len(calls))
	}
}
