package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func TestAKeptBrokerDeleteReplaysNoContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		path string
		call string
	}{
		{"/api/v2/credential-grants/grant1", "POST /v1/grants/grant1/revoke-by-approver"},
		{"/api/v2/machine-logins/cred1", "POST /v1/launcher-credentials/cred1/revoke-by-approver"},
	} {
		t.Run(row.path, func(t *testing.T) {
			broker := newRefusingBroker(t)
			broker.refuse(http.StatusNoContent, "", "")
			handler, database, _ := newTestServer(t, testServerOptions{agentSecretsURL: broker.server.URL})
			const key = "kept-no-content"
			first := keyedRequest(t, handler, http.MethodDelete, row.path, nil, "alice", key)
			if first.Code != http.StatusNoContent || first.Body.Len() != 0 || replayed(first) {
				t.Fatalf("first answer = %d %q, replayed %v, want a fresh empty 204", first.Code, first.Body.String(), replayed(first))
			}
			var kept bool
			var stored []byte
			if err := database.Pool.QueryRow(t.Context(),
				`select response is not null, response from request_keys where login = $1 and idempotency_key = $2`,
				"alice", key).Scan(&kept, &stored); err != nil {
				t.Fatal(err)
			}
			if !kept || len(stored) != 0 {
				t.Fatalf("stored answer = %q, kept %v, want a kept empty body", stored, kept)
			}
			repeat := keyedRequest(t, handler, http.MethodDelete, row.path, nil, "alice", key)
			if repeat.Code != first.Code || repeat.Body.Len() != 0 || repeat.Body.String() != first.Body.String() ||
				repeat.Header().Get("Content-Type") != first.Header().Get("Content-Type") || !replayed(repeat) {
				t.Fatalf("replay = %d %q under %q, replayed %v, want the first empty 204 under %q",
					repeat.Code, repeat.Body.String(), repeat.Header().Get("Content-Type"), replayed(repeat), first.Header().Get("Content-Type"))
			}
			if calls := broker.calls(); len(calls) != 1 || calls[0] != row.call {
				t.Fatalf("first answer and replay called the broker %v, want only %q", calls, row.call)
			}
		})
	}
}

func TestAKeptBrokerRefusalReplaysItsProblemAndRewritesAnOlderBrokersWords(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	brokerCanaryText := "upstream-only diagnostic: " + canary
	broker := newRefusingBroker(t)
	broker.refuse(http.StatusConflict, `{"code":"GRANT_MOVING","error":"`+brokerCanaryText+`","answer_id":"answer-replay"}`, "")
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
		problem.Error != message || problem.Detail != message || problem.AnswerID != "answer-replay" || strings.Contains(first.Body.String(), canary) {
		t.Fatalf("first refusal = %s, want GRANT_MOVING in Dispatch's words with answer_id: %v", first.Body, err)
	}
	repeat := keyedRequest(t, handler, http.MethodDelete, path, nil, "alice", key)
	if repeat.Code != first.Code || repeat.Header().Get("Content-Type") != first.Header().Get("Content-Type") || repeat.Body.String() != first.Body.String() || !replayed(repeat) {
		t.Fatalf("repeat = %d %s %s, want the first problem byte for byte with replay indicated", repeat.Code, repeat.Header().Get("Content-Type"), repeat.Body)
	}
	seedExec(t, database, "an earlier build's kept broker refusal", `
		update request_keys set response = $3, headers = $4::jsonb
		where login = $1 and idempotency_key = $2`, "alice", key,
		[]byte(`{"code":"GRANT_MOVING","error":"`+brokerCanaryText+`","answer_id":"answer-replay"}`),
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

func TestAKeptBrokerCodeIsNotOwnedByAnUnrelatedRoute(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	testKeptBrokerRefusal(t, "/api/v1/credential-grants/grant1/revoke", http.StatusBadRequest,
		`{"code":"INVALID_KIND","error":"upstream `+canary+`"}`,
		"INVALID_KIND", "the secrets broker answered 400 INVALID_KIND", "", "", canary)
}

func TestAKeptBrokerAnswerIDPrecedesDispatchsMatchingWords(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	testKeptBrokerRefusal(t, "/api/v1/credential-requests/rec1/approve", http.StatusRequestEntityTooLarge,
		`{"code":"REQUEST_TOO_LARGE","error":"request body exceeds 1024 bytes","answer_id":"answer-413","approve_url":"https://secrets.example.com/approve/answer-413","diagnostic":"`+canary+`"}`,
		"REQUEST_TOO_LARGE", "the request body is larger than the secrets broker accepts",
		"answer-413", "https://secrets.example.com/approve/answer-413", canary)
}

func TestBrokerAnswerIDAlsoPrecedesMatchingWordsOnV2(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	stored := []byte(`{"code":"REQUEST_TOO_LARGE","error":"request body exceeds 1024 bytes","answer_id":"answer-v2-413","diagnostic":"` + canary + `"}`)
	replayed := replayedBrokerBody(apirefusal.V2Problem, []apicode.Code{apicode.RequestTooLarge}, http.StatusRequestEntityTooLarge, stored)
	var body struct {
		dispatchwire.Problem
		AnswerID string `json:"answer_id"`
	}
	if err := json.Unmarshal(replayed, &body); err != nil || body.Code != "REQUEST_TOO_LARGE" ||
		body.Detail != "the request body is larger than the secrets broker accepts" || body.AnswerID != "answer-v2-413" ||
		strings.Contains(string(replayed), canary) {
		t.Errorf("v2 replay = %s, want a broker 413 problem with answer_id and no upstream canary: %v", replayed, err)
	}
}

func TestBrokerReplayUsesOnlyItsRoutesDeclaredAndLayerCodes(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	codes := []apicode.Code{apicode.InvalidJSON, apicode.InternalError}
	for _, row := range []struct {
		code   string
		status int
	}{
		{"INVALID_KIND", http.StatusBadRequest},
		{"ORIGIN_REFUSED", http.StatusForbidden},
		{"SHUTTING_DOWN", http.StatusServiceUnavailable},
	} {
		stored := []byte(`{"code":"` + row.code + `","error":"` + canary + `"}`)
		replayed := replayedBrokerBody(apirefusal.V1, codes, row.status, stored)
		var body brokerRefusalV2
		if err := json.Unmarshal(replayed, &body); err != nil || body.Code != row.code ||
			body.Error != fmt.Sprintf("the secrets broker answered %d %s", row.status, row.code) || strings.Contains(string(replayed), canary) {
			t.Errorf("%d %s replay = %s, want a broker refusal without upstream words: %v", row.status, row.code, replayed, err)
		}
	}
	own := []byte(`{"code":"INVALID_JSON","error":"the route's decoder refused this input"}`)
	if got := replayedBrokerBody(apirefusal.V1, codes, http.StatusBadRequest, own); string(got) != string(own) {
		t.Errorf("own layer refusal = %s, want stored bytes %s", got, own)
	}
}

func testKeptBrokerRefusal(t *testing.T, path string, status int, stored, code, message, answerID, approveURL, canary string) {
	t.Helper()
	broker := newRefusingBroker(t)
	broker.refuse(status, stored, "")
	handler, database, _ := newTestServer(t, testServerOptions{agentSecretsURL: broker.server.URL})
	const key = "an-unmarked-broker-refusal"
	first := keyedRequest(t, handler, http.MethodPost, path, nil, "alice", key)
	if first.Code != status {
		t.Fatalf("first refusal = %d %s, want %d", first.Code, first.Body, status)
	}
	seedExec(t, database, "an unmarked broker refusal", `
		update request_keys set response = $3, headers = $4::jsonb
		where login = $1 and idempotency_key = $2`, "alice", key, []byte(stored),
		`{"Content-Type":["application/json"],"Content-Length":["1"]}`)
	response := keyedRequest(t, handler, http.MethodPost, path, nil, "alice", key)
	body := decodeBody[brokerRefusalV2](t, response)
	if response.Code != status || response.Header().Get("Content-Type") != "application/json" || !replayed(response) ||
		body.Code != code || body.Error != message || body.AnswerID != answerID || body.ApproveURL != approveURL ||
		strings.Contains(response.Body.String(), canary) || response.Header().Get("Content-Length") == "1" {
		t.Fatalf("replay = %d %v %s, want %d %s with fixed words and the broker's rich members", response.Code, response.Header(), response.Body, status, code)
	}
	if calls := broker.calls(); len(calls) != 1 {
		t.Fatalf("first refusal and replay made %d broker calls, want one", len(calls))
	}
}
