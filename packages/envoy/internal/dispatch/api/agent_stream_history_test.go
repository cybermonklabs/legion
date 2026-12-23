//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	agentHistoryPath      = "/agents/" + plannerSessionID + "/stream/history"
	agentHistoryEmptyPage = `{"v":1,"kind":"history","session_id":"` + plannerSessionID + `","frames":[]}`
)

func requireHistoryRefusal(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if got, _ := refusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Fatalf("answered %d %s, want %d %s", response.Code, response.Body, code.Status(), code.Name())
	}
}

func requireHistoryPage(t *testing.T, response *httptest.ResponseRecorder, page string) {
	t.Helper()
	if response.Code != http.StatusOK || response.Body.String() != page {
		t.Fatalf("answered %d %s, want 200 with %q unchanged", response.Code, response.Body, page)
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
	if cache := response.Header().Get("Cache-Control"); cache != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", cache)
	}
}

// historyRequest serves GET target as alice, sending each of probeHeader as one value of the
// history probe header (contracts.DispatchAgentHistoryProbeHeader), and none where it is empty.
func historyRequest(t *testing.T, handler http.Handler, target string, probeHeader ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	for _, value := range probeHeader {
		request.Header.Add(contracts.DispatchAgentHistoryProbeHeader, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestAgentStreamHistoryRequiresBeforeInOpenAPI(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		tree, _ := readOpenAPITreeOf(t, version)
		path := fmt.Sprintf("/api/v%d/agents/{session_id}/stream/history", version)
		parameters, _ := openAPIAt(tree.(map[string]any), "paths", path, "get")["parameters"].([]any)
		for _, parameter := range parameters {
			declared, _ := parameter.(map[string]any)
			if declared["name"] != "before" || declared["in"] != "query" {
				continue
			}
			if declared["required"] != true {
				t.Fatalf("GET %s declares before as %v, want a required query parameter", path, declared)
			}
			return
		}
		t.Fatalf("GET %s declares no before query parameter", path)
	})
}

func TestAgentStreamHistoryProbeRequiresARelay(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := historyRequest(t, handler, version+agentHistoryPath+"?before=probe", "true")
		requireHistoryRefusal(t, response, apicode.StreamUnavailable)
	}
}
