package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubAnswerCountsStatusAndRejectsUnsafeIdentity(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.GitHubAnswered(GitHubAnswer{Installation: "4242", App: "implement", Caller: "outbox", Bucket: "core", Status: 403, ContentWrite: true})
	r.GitHubAnswered(GitHubAnswer{Installation: "INFRA-1", App: "implement", Caller: "outbox", Bucket: "core", Status: 200})
	r.GitHubAnswered(GitHubAnswer{Installation: "none", App: "unrecognised", Caller: "outbox", Bucket: "core", Status: 200})
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	if !strings.Contains(body, "\n"+`legion_github_requests_total{app="implement",bucket="core",caller="outbox",code="403",installation="4242",project="TEST"} 1`+"\n") {
		t.Fatal("the 403 request is absent")
	}
	if !strings.Contains(body, "\n"+`legion_github_content_writes_total{app="implement",project="TEST"} 1`+"\n") {
		t.Fatal("the content write is absent")
	}
	if !strings.Contains(body, "\n"+`legion_github_requests_total{app="other",bucket="core",caller="outbox",code="200",installation="none",project="TEST"} 1`+"\n") {
		t.Fatal("request with unknown app is absent")
	}
	if strings.Contains(body, "INFRA-1") {
		t.Fatal("unsafe installation reached the exposition")
	}
}
