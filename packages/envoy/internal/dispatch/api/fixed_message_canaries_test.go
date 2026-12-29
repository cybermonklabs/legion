package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func requireCarries(t *testing.T, what string, err error, canary string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatalf("%s failed with %v, which does not carry the planted canary, so nothing below can show it is kept out", what, err)
	}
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

func requireConversionLog(t *testing.T, logs *logtest.Buffer, canary, message, code string, operations []string, fields ...string) {
	t.Helper()
	logged := logs.String()
	if canary != "" && strings.Contains(logged, canary) {
		t.Errorf("the API's log holds the upstream's text:\n%s", logged)
	}
	var lines []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			lines = append(lines, line)
		}
	}
	for _, operation := range operations {
		wants := append([]string{`operation="` + operation + `"`, " code=" + code + " ", "error_types=", "site="}, fields...)
		if !slices.ContainsFunc(lines, func(line string) bool {
			return !slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(line+" ", want) })
		}) {
			t.Errorf("the API's log holds no line %q of %s with %q:\n%s", message, operation, wants, logged)
		}
	}
}

func refusingListener(t *testing.T, canary string) *httptest.Server {
	t.Helper()
	body, err := json.Marshal(map[string]string{"error": canary})
	if err != nil {
		t.Fatal(err)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(body)
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

// A subscriber list whose listener refuses its read with words of its own answers 503
// ENVOY_UNAVAILABLE in Dispatch's words on /api/v1 and /api/v2. The listener client's error
// carries those words, and they reach neither the answer nor the API's own log, whose line of the
// conversion names the code, the operation and the error's structured fields.
func TestAListenersFailureTextReachesNeitherTheSubscriberListNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	listener := refusingListener(t, canary)
	bootstrap, database, _ := newTestServer(t, testServerOptions{})
	key := createTestIssue(t, bootstrap, "TEST", "A followed issue")
	_, err := envoy.New(listener.URL).ListInterests(t.Context(), "notifications.dispatch.issue."+key)
	requireCarries(t, "the listener client's read of the interests", err, canary)
	var logs logtest.Buffer
	handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener.URL, logger: slog.New(slog.NewTextHandler(&logs, nil))})

	var operations []string
	for _, version := range []string{"v1", "v2"} {
		route := "/api/" + version + "/issues/" + key + "/subscribers"
		requireFixedRefusal(t, "GET "+route, dispatchRequest(t, handler, http.MethodGet, route, nil, "alice"),
			http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "the Envoy listener did not answer", canary)
		operations = append(operations, "GET /api/"+version+"/issues/{key}/subscribers")
	}
	requireConversionLog(t, &logs, canary, "dispatch: the Envoy listener did not answer", "ENVOY_UNAVAILABLE", operations)
}

type failingUnsubscribeBody struct {
	canary string
	next   http.RoundTripper
}

func (transport failingUnsubscribeBody) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Path != "/v1/interests/unsubscribe" {
		return transport.next.RoundTrip(request)
	}
	if request.Body != nil {
		_ = request.Body.Close()
	}
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:  http.Header{"Content-Type": {"application/json"}},
		Body:    io.NopCloser(unreadableBody{err: errors.New(transport.canary)}),
		Request: request,
	}, nil
}

// A subscription removal whose unsubscribe answer cannot be read answers 502
// ENVOY_UNSUBSCRIBE_FAILED in Dispatch's words on /api/v1 and /api/v2. The listener answers the
// unsubscribe 200 with a body whose read fails with the canary, which the listener client's decode
// error carries, and the canary reaches neither the answer nor the API's own log, whose line of the
// conversion names the code, the operation and the error's structured fields.
func TestAListenersUnsubscribeRefusalTextReachesNeitherTheRemovalNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	database := storetest.Open(t)
	key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "A followed issue")
	topic := "notifications.dispatch.issue." + key + ".>"
	envoyURL, _ := newFakeListener(t, map[string][]string{"planner": {topic}, "writer": {topic}}, nil)
	client := envoy.New(envoyURL, envoy.WithHTTPClient(&http.Client{Transport: failingUnsubscribeBody{canary: canary, next: http.DefaultTransport}}))
	_, err := client.Unsubscribe(t.Context(), "planner", []string{topic})
	requireCarries(t, "the listener client's unsubscribe", err, canary)

	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{Store: database, Identity: headerIdentity(database), AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: "https://dispatch.example", Docs: documentService, Events: broker})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	var logs logtest.Buffer
	deps.Envoy, deps.Logger = client, slog.New(slog.NewTextHandler(&logs, nil))
	handler := http.NewServeMux()
	testcleanup.Add(t, Register(handler, t.Context(), deps).Wait)

	var operations []string
	for _, removal := range []struct{ version, session string }{{"v1", "planner"}, {"v2", "writer"}} {
		route := "/api/" + removal.version + "/issues/" + key + "/subscribers/" + removal.session
		requireFixedRefusal(t, "DELETE "+route, dispatchRequest(t, handler, http.MethodDelete, route, nil, "alice"),
			http.StatusBadGateway, "ENVOY_UNSUBSCRIBE_FAILED", "the Envoy listener did not remove the subscription", canary)
		operations = append(operations, "DELETE /api/"+removal.version+"/issues/{key}/subscribers/{session_id}")
	}
	requireConversionLog(t, &logs, canary, "dispatch: the Envoy listener did not remove a subscription", "ENVOY_UNSUBSCRIBE_FAILED", operations)
}

// A delivery settings write whose workflow read GitHub refuses with words of its own answers in
// Dispatch's words on /api/v1 and /api/v2, 502 GITHUB_UNREADABLE for a 503 and 409
// DELIVERY_SETTINGS_ACCESS for a 403. The GitHub client's error carries those words, and they
// reach neither the answer nor the API's own log, whose line of the conversion names the code, the
// operation and the error's structured fields.
func TestGitHubsWordsOnAWorkflowReadReachNeitherTheDeliverySettingsAnswerNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	for _, row := range []struct {
		upstream int
		status   int
		code     string
		message  string
		logged   string
	}{
		{http.StatusServiceUnavailable, http.StatusBadGateway, "GITHUB_UNREADABLE",
			`GitHub did not answer the read of deploy_workflow_path ".github/workflows/deploy.yml". Nothing was saved`,
			"dispatch: GitHub did not answer the read of a delivery workflow"},
		{http.StatusForbidden, http.StatusConflict, "DELIVERY_SETTINGS_ACCESS", "the GitHub App cannot read the workflows of acme/widgets",
			"dispatch: the GitHub App cannot read a delivery workflow"},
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
			handler, _, _, served := newRegisteredTestServer(t, options)
			source, err := served.deps.GitHub.CheckSource(t.Context(), "acme", "widgets")
			if err != nil {
				t.Fatalf("check the deploy repository: %v", err)
			}
			installation, err := served.deps.GitHub.Token(t.Context(), source.InstallationID)
			if err != nil {
				t.Fatalf("mint the installation's access: %v", err)
			}
			_, err = served.deps.GitHub.WorkflowPath(t.Context(), installation, "acme", "widgets", ".github/workflows/deploy.yml")
			requireCarries(t, "the GitHub client's workflow read", err, canary)

			var operations []string
			for _, version := range []string{"v1", "v2"} {
				route := "/api/" + version + "/settings/delivery"
				requireFixedRefusal(t, "PUT "+route, dispatchRequest(t, handler, http.MethodPut, route, map[string]any{
					"deploy_repo":             "acme/widgets",
					"deploy_workflow_path":    ".github/workflows/deploy.yml",
					"production_job_names":    []string{"widgets-release / widgets-release"},
					"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
					"population_authors":      []string{"octocat"},
				}, "alice"), row.status, row.code, row.message, canary)
				operations = append(operations, "PUT "+route)
			}
			requireConversionLog(t, &logs, canary, row.logged, row.code, operations)
		})
	}
}

type unreadableBody struct{ err error }

func (body unreadableBody) Read([]byte) (int, error) { return 0, body.err }

// A plain Rewrite whose body cannot be read answers 400 INVALID_JSON in Dispatch's words on
// /api/v1 and /api/v2, and the read's error, which carries the canary, reaches neither the answer
// nor the API's own log, whose line of the conversion names the code, the operation and the
// error's structured fields.
func TestAPlainRewritesUnreadableBodyErrorReachesNeitherTheAnswerNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	body := unreadableBody{err: errors.New(canary)}
	_, err := io.ReadAll(io.LimitReader(body, maxJSONRequestBytes))
	requireCarries(t, "the read of the body", err, canary)
	var logs logtest.Buffer
	handler, _, _ := newTestServer(t, testServerOptions{logger: slog.New(slog.NewTextHandler(&logs, nil))})
	key := createTestIssue(t, handler, "TEST", "An issue with a question")
	ask := createIssueAsk(t, handler, key, "Which store keeps the records?")

	var operations []string
	for _, version := range []string{"v1", "v2"} {
		route := "/api/" + version + "/asks/" + ask + "/rewrites"
		request := httptest.NewRequest(http.MethodPost, route, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		requireFixedRefusal(t, "POST "+route, response, http.StatusBadRequest, "INVALID_JSON",
			"POST /asks/{id}/rewrites takes no body, and this one could not be read", canary)
		operations = append(operations, "POST /api/"+version+"/asks/{id}/rewrites")
	}
	requireConversionLog(t, &logs, canary, "dispatch: the body of a plain rewrite could not be read", "INVALID_JSON", operations)
}
