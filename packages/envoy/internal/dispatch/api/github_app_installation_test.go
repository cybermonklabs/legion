package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func appInstallationServer(t *testing.T, github http.HandlerFunc) http.Handler {
	t.Helper()
	pemText := fixtureAppPEM(t)
	upstream := githubtest.Server(t, githubtest.Spec{Handle: github})
	handler, _, _ := newTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: upstream,
	})
	return handler
}

func TestAgentReadsWhetherTheAppInstallationExists(t *testing.T) {
	t.Parallel()
	handler := appInstallationServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/installation":
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{}}`)
		case "/repos/acme/gadgets/installation":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		default:
			t.Errorf("GitHub request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	})
	for repo, want := range map[string]bool{"acme/widgets": true, "acme/gadgets": false} {
		response := agentRequest(t, handler, http.MethodGet, "/api/v1/github/app-installation/"+repo, nil, "agent-token")
		if response.Code != http.StatusOK {
			t.Fatalf("GET app-installation %s: status=%d body=%s", repo, response.Code, response.Body.String())
		}
		if got := decodeStrict[appInstallationResponse](t, response); got.Installed != want {
			t.Fatalf("app-installation %s = %+v, want installed %v", repo, got, want)
		}
	}
}

func TestASuspendedInstallationIsAnsweredAsNotInstalled(t *testing.T) {
	t.Parallel()
	body := githubtest.ReadFixture(t, "installations-suspended.json")
	handler := appInstallationServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/installation" {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = w.Write(body)
	})
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "agent-token")
	if response.Code != http.StatusOK {
		t.Fatalf("GET app-installation: status=%d body=%s", response.Code, response.Body.String())
	}
	if got := decodeStrict[appInstallationResponse](t, response); got.Installed {
		t.Fatalf("app-installation = %+v, want installed false", got)
	}
}

func TestAppInstallationWithoutAnAppKeyAnswers503(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "agent-token")
	body := decodeBody[map[string]string](t, response)
	if response.Code != http.StatusServiceUnavailable || body["code"] != "GITHUB_APP_UNCONFIGURED" {
		t.Fatalf("no app key: status=%d body=%s", response.Code, response.Body.String())
	}
}

const installationUnreadable = "GitHub could not be read for the GitHub App installation on acme/widgets"

func TestAppInstallationGitHubFailureAnswers502(t *testing.T) {
	t.Parallel()
	handler := appInstallationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
	})
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "agent-token")
	body := decodeBody[map[string]string](t, response)
	if response.Code != http.StatusBadGateway || body["code"] != "GITHUB_UNREADABLE" || body["error"] != installationUnreadable {
		t.Fatalf("GitHub 500: status=%d body=%s, want 502 GITHUB_UNREADABLE saying %q", response.Code, response.Body.String(), installationUnreadable)
	}
}

func TestAppInstallationGitHubFailureWithAPageAnswersAFixedMessage(t *testing.T) {
	t.Parallel()
	page := "<html>" + strings.Repeat("x", 4096) + "</html>"
	handler := appInstallationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, page)
	})
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "agent-token")
	body := decodeBody[map[string]string](t, response)
	if response.Code != http.StatusBadGateway || body["code"] != "GITHUB_UNREADABLE" || body["error"] != installationUnreadable {
		t.Fatalf("GitHub 502 page: status=%d body=%.300s, want 502 GITHUB_UNREADABLE saying %q", response.Code, response.Body.String(), installationUnreadable)
	}
	if strings.Contains(response.Body.String(), "<html>") || strings.Contains(response.Body.String(), "xxxx") {
		t.Fatalf("the refusal holds GitHub's page: %.300s", response.Body.String())
	}
}

func TestAppInstallationGitHubFailureWithARateLimitAnswersAFixedMessage(t *testing.T) {
	t.Parallel()
	const message = "API rate limit exceeded for installation ID 77."
	handler := appInstallationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"message":"`+message+`"}`)
	})
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "agent-token")
	body := decodeBody[map[string]string](t, response)
	if response.Code != http.StatusBadGateway || body["code"] != "GITHUB_UNREADABLE" || body["error"] != installationUnreadable {
		t.Fatalf("GitHub 429: status=%d body=%.300s, want 502 GITHUB_UNREADABLE saying %q", response.Code, response.Body.String(), installationUnreadable)
	}
	if strings.Contains(response.Body.String(), "rate limit") {
		t.Fatalf("the refusal holds GitHub's message: %.300s", response.Body.String())
	}
}

//nolint:paralleltest // It captures the default logger used by the GitHub failure conversion.
func TestAppInstallationFailuresKeepUpstreamCanariesOutOfBothVersionsAndLogs(t *testing.T) {
	const canary = "ghs_GitHubCanaryNotForClients00000001"
	logs := new(logtest.Recorder)
	logtest.SetDefault(t, logs)
	handler := appInstallationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"upstream `+canary+`"}`)
	})
	for _, row := range []struct{ path, operation string }{
		{"/api/v1/github/app-installation/acme/widgets", "GET /api/v1/github/app-installation/{owner}/{repo}"},
		{"/api/v2/repositories/acme/widgets/app-installation", "GET /api/v2/repositories/{owner}/{repo}/app-installation"},
	} {
		path := row.path
		before := len(logs.Records())
		response := agentRequest(t, handler, http.MethodGet, path, nil, "agent-token")
		code, message := refusalOf(t, response)
		if response.Code != http.StatusBadGateway || code != "GITHUB_UNREADABLE" || message != installationUnreadable ||
			strings.Contains(response.Body.String(), canary) {
			t.Fatalf("GET %s = %d %s, want the fixed GitHub refusal without its canary", path, response.Code, response.Body)
		}
		found := 0
		for _, record := range logs.Records()[before:] {
			fields := map[string]slog.Value{}
			record.Attrs(func(attr slog.Attr) bool {
				fields[attr.Key] = attr.Value
				return true
			})
			if strings.Contains(record.Message+fmt.Sprint(fields), canary) {
				t.Errorf("GET %s logged the upstream canary: %v", path, fields)
			}
			if fields["code"].String() != "GITHUB_UNREADABLE" {
				continue
			}
			found++
			if fields["operation"].String() != row.operation || fields["repository"].String() != "acme/widgets" ||
				fields["status"].String() != "502" || fields["error_types"].String() == "" ||
				fields["site"].String() == "" {
				t.Errorf("GET %s conversion fields = %v, want operation, repository, status and safe error fields", path, fields)
			}
		}
		if found != 1 {
			t.Errorf("GET %s logged %d GitHub conversions, want one", path, found)
		}
	}
}

func TestAppInstallationPathIsHeldToTheNamesGitHubAllows(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	handler := appInstallationServer(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		t.Errorf("GitHub was asked %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	for _, path := range []string{"acme/...git", "acme/.git", "acme/.git.git", "acme/...git.git"} {
		response := agentRequest(t, handler, http.MethodGet, "/api/v1/github/app-installation/"+path, nil, "agent-token")
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" {
			t.Errorf("GET app-installation %s: status=%d body=%s, want 400 INVALID_REPOSITORY", path, response.Code, response.Body.String())
		}
	}
	if requests := asked.Load(); requests != 0 {
		t.Fatalf("the refused paths sent GitHub %d requests, want none", requests)
	}
}
