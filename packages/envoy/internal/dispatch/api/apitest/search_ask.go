//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func RawSearchResults(t *testing.T, response *httptest.ResponseRecorder) []map[string]json.RawMessage {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("search: status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		Results []map[string]json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode search response: %v; body=%s", err, response.Body.String())
	}
	return body.Results
}

func RawSearchHit(t *testing.T, results []map[string]json.RawMessage, kind, id string) map[string]json.RawMessage {
	t.Helper()
	for _, result := range results {
		var resultKind, resultID string
		if err := json.Unmarshal(result["kind"], &resultKind); err != nil {
			t.Fatalf("decode result kind: %v", err)
		}
		if err := json.Unmarshal(result["id"], &resultID); err != nil {
			t.Fatalf("decode result id: %v", err)
		}
		if resultKind == kind && resultID == id {
			return result
		}
	}
	t.Fatalf("results = %v, want a %s hit %q", results, kind, id)
	return nil
}

func RawHitAsk(t *testing.T, hit map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	raw, ok := hit["ask"]
	if !ok {
		t.Fatalf("hit %v carries no ask", hit)
	}
	var ask map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ask); err != nil {
		t.Fatalf("decode hit ask %s: %v", raw, err)
	}
	return ask
}

func RawString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s as a string: %v", raw, err)
	}
	return value
}

func CreateSearchAsk(t testing.TB, handler http.Handler, issueKey, question string, labels ...string) string {
	t.Helper()
	options := make([]map[string]string, 0, len(labels))
	for _, label := range labels {
		options = append(options, map[string]string{"label": label})
	}
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question,
		"options":  options,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response).ID
}

func AnswerSearchAsk(t testing.TB, handler http.Handler, askID string, body map[string]any) model.AskAnswer {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	answered := DecodeBody[model.Ask](t, response)
	if answered.Answer == nil {
		t.Fatalf("answered ask %s carries no answer", askID)
	}
	return *answered.Answer
}
