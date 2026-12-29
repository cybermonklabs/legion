package api

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func plantedCanary() string {
	return strings.Join([]string{"ghp", "canary" + strings.Repeat("Q", 30)}, "_")
}

func requireFixedRefusal(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code, message, canary string) {
	t.Helper()
	got, text := refusalOf(t, response)
	if response.Code != status || got != code || text != message {
		t.Errorf("%s answered %d %s, want %d %s saying %q", name, response.Code, response.Body.String(), status, code, message)
	}
	if strings.Contains(response.Body.String(), canary) {
		t.Errorf("%s answered %s, which holds the upstream's text", name, response.Body.String())
	}
}

func requireAPILogWithoutCanary(t *testing.T, logs *logtest.Buffer, canary string, code string) {
	t.Helper()
	logged := logs.String()
	if strings.Contains(logged, canary) {
		t.Errorf("the API's log holds the upstream's text:\n%s", logged)
	}
	for _, want := range []string{"code=" + code, "operation="} {
		if !strings.Contains(logged, want) {
			t.Errorf("the API's log holds no %s:\n%s", want, logged)
		}
	}
}

// A subscriber list whose listener fails with text of its own answers 503 ENVOY_UNAVAILABLE in
// Dispatch's words on /api/v1 and /api/v2, and the listener's text, which can carry a
// credential, reaches neither the answer nor the API's own log, whose line names the code and the
// operation.
func TestAListenersFailureTextReachesNeitherTheSubscriberListNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, canary, http.StatusServiceUnavailable)
	}))
	testcleanup.Add(t, listener.Close)
	bootstrap, database, _ := newTestServer(t, testServerOptions{})
	key := createTestIssue(t, bootstrap, "TEST", "A followed issue")
	var logs logtest.Buffer
	handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener.URL, logger: slog.New(slog.NewTextHandler(&logs, nil))})

	for _, version := range []string{"v1", "v2"} {
		route := "/api/" + version + "/issues/" + key + "/subscribers"
		requireFixedRefusal(t, "GET "+route, dispatchRequest(t, handler, http.MethodGet, route, nil, "alice"),
			http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "the Envoy listener did not answer", canary)
	}
	requireAPILogWithoutCanary(t, &logs, canary, "ENVOY_UNAVAILABLE")
}

// A subscription removal whose listener refuses the unsubscribe with text of its own answers 502
// ENVOY_UNSUBSCRIBE_FAILED in Dispatch's words on /api/v1 and /api/v2, and the listener's text
// reaches neither the answer nor the API's own log, whose line names the code and the operation.
func TestAListenersUnsubscribeRefusalTextReachesNeitherTheRemovalNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	bootstrap, database, _ := newTestServer(t, testServerOptions{})
	key := createTestIssue(t, bootstrap, "TEST", "A followed issue")
	topic := "notifications.dispatch.issue." + key + ".>"
	envoyURL, _ := newFakeListener(t, map[string][]string{"planner": {topic}, "writer": {topic}}, nil)
	upstream, err := url.Parse(envoyURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/interests/unsubscribe" {
			http.Error(w, canary, http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	var logs logtest.Buffer
	handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener.URL, logger: slog.New(slog.NewTextHandler(&logs, nil))})

	for _, removal := range []struct{ version, session string }{{"v1", "planner"}, {"v2", "writer"}} {
		route := "/api/" + removal.version + "/issues/" + key + "/subscribers/" + removal.session
		requireFixedRefusal(t, "DELETE "+route, dispatchRequest(t, handler, http.MethodDelete, route, nil, "alice"),
			http.StatusBadGateway, "ENVOY_UNSUBSCRIBE_FAILED", "the Envoy listener did not remove the subscription", canary)
	}
	requireAPILogWithoutCanary(t, &logs, canary, "ENVOY_UNSUBSCRIBE_FAILED")
}

// A delivery settings write whose workflow read GitHub refuses with words of its own answers in
// Dispatch's words on /api/v1 and /api/v2, 502 GITHUB_UNREADABLE for a 503 and 409
// DELIVERY_SETTINGS_ACCESS for a 403, and GitHub's words reach neither the answer nor the API's own
// log, whose line names the code and the operation.
func TestGitHubsWordsOnAWorkflowReadReachNeitherTheDeliverySettingsAnswerNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	for _, row := range []struct {
		upstream int
		status   int
		code     string
		message  string
	}{
		{http.StatusServiceUnavailable, http.StatusBadGateway, "GITHUB_UNREADABLE",
			`GitHub did not answer the read of deploy_workflow_path ".github/workflows/deploy.yml". Nothing was saved`},
		{http.StatusForbidden, http.StatusConflict, "DELIVERY_SETTINGS_ACCESS", "the GitHub App cannot read the workflows of acme/widgets"},
	} {
		t.Run(http.StatusText(row.upstream), func(t *testing.T) {
			t.Parallel()
			fake := deliverySettingsGitHub()
			answer := fake.handler(t)
			options := architectureAppOptions(t, fake)
			options.githubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/actions/workflows/") {
					http.Error(w, `{"message":"`+canary+`"}`, row.upstream)
					return
				}
				answer.ServeHTTP(w, r)
			}})
			var logs logtest.Buffer
			options.logger = slog.New(slog.NewTextHandler(&logs, nil))
			handler, _, _ := newTestServer(t, options)

			for _, version := range []string{"v1", "v2"} {
				route := "/api/" + version + "/settings/delivery"
				requireFixedRefusal(t, "PUT "+route, dispatchRequest(t, handler, http.MethodPut, route, map[string]any{
					"deploy_repo":             "acme/widgets",
					"deploy_workflow_path":    ".github/workflows/deploy.yml",
					"production_job_names":    []string{"widgets-release / widgets-release"},
					"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
					"population_authors":      []string{"octocat"},
				}, "alice"), row.status, row.code, row.message, canary)
			}
			requireAPILogWithoutCanary(t, &logs, canary, row.code)
		})
	}
}

type unreadableBody struct{ err error }

func (body unreadableBody) Read([]byte) (int, error) { return 0, body.err }

// A plain Rewrite whose body cannot be read answers 400 INVALID_JSON in Dispatch's words on
// /api/v1 and /api/v2, and the read's error reaches neither the answer nor the API's own log,
// whose line names the code and the operation.
func TestAPlainRewritesUnreadableBodyErrorReachesNeitherTheAnswerNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	var logs logtest.Buffer
	handler, _, _ := newTestServer(t, testServerOptions{logger: slog.New(slog.NewTextHandler(&logs, nil))})
	key := createTestIssue(t, handler, "TEST", "An issue with a question")
	ask := createIssueAsk(t, handler, key, "Which store keeps the records?")

	for _, version := range []string{"v1", "v2"} {
		route := "/api/" + version + "/asks/" + ask + "/rewrites"
		request := httptest.NewRequest(http.MethodPost, route, unreadableBody{err: errors.New(canary)})
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		requireFixedRefusal(t, "POST "+route, response, http.StatusBadRequest, "INVALID_JSON",
			"POST /asks/{id}/rewrites takes no body, and this one could not be read", canary)
	}
	requireAPILogWithoutCanary(t, &logs, canary, "INVALID_JSON")
}
