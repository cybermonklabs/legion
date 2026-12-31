//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
)

type TestAdviceAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

func CreateAdviceProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
}

func AdviceSessionActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func RawAdviceFields(t *testing.T, what, responseBody string) map[string]json.RawMessage {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(responseBody), &envelope); err != nil {
		t.Fatalf("decode %s: %v body=%s", what, err, responseBody)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(envelope["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode %s advice: %v body=%s", what, err, responseBody)
	}
	return rawAdvice
}
