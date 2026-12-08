package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

func TestRuntimeModelControlsCountCallsAndSelectOneGrant(t *testing.T) {
	stands := newRuntimeStands()
	t.Cleanup(stands.bucket.Close)
	control := stands.controls(http.NotFoundHandler())
	set := httptest.NewRecorder()
	control.ServeHTTP(set, httptest.NewRequest(http.MethodPost, "/answers/model", strings.NewReader(`{"replay":true,"grant_call":2}`)))
	if set.Code != http.StatusOK {
		t.Fatalf("set model = %d %s", set.Code, set.Body)
	}
	for i, want := range []string{"deny", "grant", "deny"} {
		body := `{"messages":[{"role":"user","content":"{\"reason\":\"ACME-1353: a hostile fixture\"}"}]}`
		out := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		stands.modelAnswer(out, request, proxyrulestest.Request{Method: http.MethodPost, Body: body})
		if !strings.Contains(out.Body.String(), `\"verdict\":\"`+want+`\"`) {
			t.Errorf("call %d = %s; want %s", i+1, out.Body, want)
		}
	}
	out := httptest.NewRecorder()
	control.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/counts/model", nil))
	if strings.TrimSpace(out.Body.String()) != `{"calls":3}` {
		t.Errorf("call count = %s", out.Body)
	}
}

func TestRuntimeModelDelayEndsWithTheCallContext(t *testing.T) {
	stands := newRuntimeStands()
	t.Cleanup(stands.bucket.Close)
	stands.model = modelAnswerRequest{Verdict: "grant", Delay: "10s"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request := httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
	start := time.Now()
	stands.modelAnswer(httptest.NewRecorder(), request, proxyrulestest.Request{Method: http.MethodPost})
	if time.Since(start) > time.Second {
		t.Fatal("cancelled model call waited for its configured delay")
	}
	if stands.calls != 1 {
		t.Fatalf("calls = %d, want 1 before the answer", stands.calls)
	}
}

func TestRuntimeDispatchServesPlanApprovalAndReadFailures(t *testing.T) {
	stands := newRuntimeStands()
	t.Cleanup(stands.bucket.Close)
	answer := stands.dispatchAnswer(proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{Issues: standInIssues()}))
	request := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+standInOpenIssue+"/artifacts?slug=plan-md&include=text", nil)
	request.Header.Set("Authorization", "Bearer stand-in")
	seen := proxyrulestest.Request{Method: http.MethodGet, Path: request.URL.Path, Query: request.URL.RawQuery, Header: request.Header}
	out := httptest.NewRecorder()
	answer(out, request, seen)
	var page struct {
		Items []struct {
			Markdown string `json:"markdown"`
			Version  int    `json:"version"`
			Approval struct {
				State string `json:"state"`
			} `json:"approval"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0].Version != 7 || page.Items[0].Approval.State != "approved" || !strings.Contains(page.Items[0].Markdown, "widgets") {
		t.Fatalf("plan read = %s, %v", out.Body, err)
	}
	stands.dispatchFailure = "plan"
	out = httptest.NewRecorder()
	answer(out, request, seen)
	if out.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed plan read = %d", out.Code)
	}
}
