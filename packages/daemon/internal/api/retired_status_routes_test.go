package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestStatusWritesAreNotDaemonRoutes(t *testing.T) {
	t.Parallel()
	handler := NewServer("127.0.0.1", 0, Options{}).Handler
	post := func(path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(response, request)
		return response
	}
	unknown := post("/legion/v1/not-a-route", `{}`)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d: %s", unknown.Code, unknown.Body)
	}
	if known := post("/legion/v1/issues/pod-update", `{}`); known.Code == unknown.Code {
		t.Fatalf("registered pod update route = %d: %s", known.Code, known.Body)
	}
	for path, body := range map[string]string{
		"/legion/v1/issues/status":  `{"grantId":"g","issue":"LEGION-209","status":"todo","expectedSequence":4}`,
		"/legion/v1/waves/release":  `{"grantId":"g","issues":["LEGION-209"]}`,
		"/legion/v1/children/rerun": `{"grantId":"g","issue":"LEGION-209"}`,
	} {
		t.Run(path, func(t *testing.T) {
			response := post(path, body)
			if response.Code != unknown.Code || response.Body.String() != unknown.Body.String() {
				t.Errorf("POST %s = %d %s; want the unknown route response %d %s", path, response.Code, response.Body, unknown.Code, unknown.Body)
			}
		})
	}
}

func TestStatusWritesAreNotInTheServingContract(t *testing.T) {
	requests := pluginRequests()
	for _, route := range []string{
		"POST /legion/v1/issues/status",
		"POST /legion/v1/waves/release",
		"POST /legion/v1/children/rerun",
	} {
		if _, ok := requests[route]; ok {
			t.Errorf("the current contract still accepts a request at %s", route)
		}
		if slices.ContainsFunc(Answers(), func(answer Answer) bool {
			return slices.Contains(answer.Routes, route)
		}) {
			t.Errorf("the current contract still lists an answer at %s", route)
		}
	}
}
