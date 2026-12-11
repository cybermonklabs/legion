package appauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestTokenCommandRegistersTheReleasedInstallationAndApp(t *testing.T) {
	now := time.Now()
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	counter := githubrate.NewCounter()
	tokens := New(config.GitHubApps{Review: config.GitHubApp{AppID: "2", TokenCommand: broker.command}}, Options{Counter: counter})
	defer tokens.Close()
	releases, err := tokens.runTokenCommand(context.Background(), tokens.apps.Review, mintRequest{role: Review, owner: "acme"})
	if err != nil { t.Fatal(err) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	var answer githubrate.Answered
	counter.SetObserver(func(a githubrate.Answered) { answer = a })
	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	req.Header.Set("Authorization", "Bearer "+releases["acme"].token)
	response, err := (&http.Client{Transport: counter.Transport(nil)}).Do(req)
	if err != nil { t.Fatal(err) }
	response.Body.Close()
	if answer.Installation != "100" || answer.App != "review" || answer.Status != http.StatusNoContent {
		t.Fatalf("answer = %+v; want installation 100, review, 204", answer)
	}
}

func TestAppJWTCallsCarryTheAppsIdentity(t *testing.T) {
	_, key := testAppKey(t)
	counter := githubrate.NewCounter()
	manager := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1"}, Review: config.GitHubApp{AppID: "2"}}, Options{Counter: counter})
	defer manager.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	var answer githubrate.Answered
	counter.SetObserver(func(a githubrate.Answered) { answer = a })
	for _, row := range []struct { id, app string }{{"1", "implement"}, {"2", "review"}} {
		jwt, err := GenerateJWT(row.id, key, time.Now())
		if err != nil { t.Fatal(err) }
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/app/installations", nil)
		manager.appHeaders(req, jwt)
		response, err := (&http.Client{Transport: counter.Transport(nil)}).Do(req)
		if err != nil { t.Fatal(err) }
		response.Body.Close()
		if answer.App != row.app || answer.Installation != "none" { t.Errorf("answer = %+v; want %s with no installation", answer, row.app) }
	}
}
