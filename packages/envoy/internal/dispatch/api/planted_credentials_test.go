package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/persistence"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
)

const plantedCredential = "ghs_PLANTED00canary0123456789abcdef"
const plantedToken = "dsp_PLANTED00canary0123456789abcdef"
const plantedUpstreamText = "upstream-only diagnostic: " + plantedCredential

func captureDefaultLog(t *testing.T) *logtest.Buffer {
	t.Helper()
	logged := new(logtest.Buffer)
	logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logged
}

func refusalWithoutPlantedText(t *testing.T, response *httptest.ResponseRecorder, logged *logtest.Buffer, status int, code string, says ...string) string {
	t.Helper()
	if logs := logged.String(); strings.Contains(logs, plantedCredential) || strings.Contains(logs, plantedToken) || strings.Contains(logs, "upstream-only diagnostic") {
		t.Errorf("refusal logged the upstream error text: %s", logs)
	}
	if body := response.Body.String(); strings.Contains(body, plantedCredential) || strings.Contains(body, plantedToken) || strings.Contains(body, "upstream-only diagnostic") {
		t.Errorf("refusal body contains the upstream error text: %s", body)
	}
	if response.Code != status {
		t.Errorf("refusal status = %d, want %d", response.Code, status)
	}
	gotCode, message := refusalOf(t, response)
	if gotCode != code || message == "" {
		t.Errorf("refusal = %s, want %s with a nonempty message", response.Body, code)
	}
	for _, part := range says {
		if !strings.Contains(message, part) {
			t.Errorf("refusal message %q does not name %q", message, part)
		}
	}
	return message
}

type capturedAnswer struct {
	status int
	header http.Header
	body   []byte
}

func readCapturedAnswer(t *testing.T, dir, name string) capturedAnswer {
	t.Helper()
	capture, err := os.ReadFile(filepath.Join("testdata", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	// curl prints HTTP/2 without a minor version. Normalize only the parser's input.
	if rest, ok := bytes.CutPrefix(capture, []byte("HTTP/2 ")); ok {
		capture = append([]byte("HTTP/2.0 "), rest...)
	}
	read := bufio.NewReader(bytes.NewReader(capture))
	response, err := http.ReadResponse(read, nil)
	if err != nil {
		t.Fatalf("read response fixture %s: %v", name, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body of response fixture %s: %v", name, err)
	}
	if _, err := read.ReadByte(); err != io.EOF {
		t.Fatalf("response fixture %s has bytes after its body", name)
	}
	return capturedAnswer{response.StatusCode, response.Header, body}
}

func (answer capturedAnswer) withJSON(t *testing.T, replace func(map[string]any)) capturedAnswer {
	t.Helper()
	endsWithNewline := bytes.HasSuffix(answer.body, []byte("\n"))
	var body map[string]any
	if err := json.Unmarshal(answer.body, &body); err != nil {
		t.Fatalf("response body %q is not a JSON object: %v", answer.body, err)
	}
	replace(body)
	var err error
	answer.body, err = json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if endsWithNewline {
		answer.body = append(answer.body, '\n')
	}
	return answer
}

func (answer capturedAnswer) serve(w http.ResponseWriter, _ *http.Request) {
	for name, values := range answer.header {
		if name != "Content-Length" {
			w.Header()[name] = values
		}
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
}

func githubStandInOptions(t *testing.T, handle http.HandlerFunc) testServerOptions {
	t.Helper()
	return testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: handle}),
	}
}

func TestAGitHubFailureAnswersAFixedMessage(t *testing.T) {
	// Not parallel: captureDefaultLog swaps the default logger (logtest.SetDefault).
	const installation = "/api/v1/github/app-installation/acme/widgets"
	t.Run("installation lookup without an App key", func(t *testing.T) {
		handler := newTestHandler(t)
		logged := captureDefaultLog(t)
		response := agentRequest(t, handler, http.MethodGet, installation, nil, "agent-token")
		refusalWithoutPlantedText(t, response, logged, http.StatusServiceUnavailable, "GITHUB_APP_UNCONFIGURED", githubapp.ErrNoAppKey.Error())
	})
	t.Run("installation lookup refused by GitHub", func(t *testing.T) {
		refused := readCapturedAnswer(t, "github-refusals", "installation-bad-jwt-401.http").withJSON(t, func(body map[string]any) { body["message"] = plantedUpstreamText })
		var asked atomic.Bool
		handler := appInstallationServer(t, func(w http.ResponseWriter, r *http.Request) {
			asked.Store(r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/installation")
			refused.serve(w, r)
		})
		logged := captureDefaultLog(t)
		response := agentRequest(t, handler, http.MethodGet, installation, nil, "agent-token")
		refusalWithoutPlantedText(t, response, logged, http.StatusBadGateway, "GITHUB_UNREADABLE", "acme/widgets")
		if !asked.Load() {
			t.Error("Dispatch did not ask GitHub for the named installation")
		}
	})
	for _, mint := range []bool{false, true} {
		name := "linked repository read"
		if mint {
			name = "linked repository token mint"
		}
		t.Run(name, func(t *testing.T) { plantedLinkedRead(t, mint) })
	}
	for _, row := range []struct {
		name                   string
		upstreamStatus, status int
		mint                   bool
		code                   string
	}{
		{"check run upstream 403", http.StatusForbidden, http.StatusForbidden, false, "CHECK_RUN_NOT_SHOWN"},
		{"check run upstream 404", http.StatusNotFound, http.StatusForbidden, false, "CHECK_RUN_NOT_SHOWN"},
		{"check run upstream 502", http.StatusBadGateway, http.StatusServiceUnavailable, false, "CHECK_RUN_UNREADABLE"},
		{"check run token mint", http.StatusUnauthorized, http.StatusServiceUnavailable, true, "CHECK_RUN_UNREADABLE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			plantedCheckRunRead(t, row.mint, row.upstreamStatus, row.status, row.code)
		})
	}
	// These three captures are served as GitHub sent them, with no canary put into them: GitHub's
	// own words are what no refusal and no log line may repeat.
	for _, row := range []struct {
		name, fixture string
		words         []string
	}{
		{"check run answered with text", "zen-text-200.http", []string{"Anything added dilutes everything else"}},
		{"check run answered with a search rate limit", "search-rate-limit-403.http", []string{"API rate limit exceeded", "higher rate limit", "docs.github.com"}},
		{"check run answered with a GraphQL error", "graphql-not-found-200.http", []string{"Could not resolve to a Repository", "example-nobody-7638"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkRunAnswered(t, false, readCapturedAnswer(t, "github-refusals", row.fixture), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE", row.words...)
		})
	}
	t.Run("architecture and delivery access", plantedSourceAccess)
	t.Run("delivery workflow read", plantedDeliveryWorkflowRead)
	t.Run("merge bot shadow report", plantedMergeBotShadow)
}

func plantedMergeBotShadow(t *testing.T) {
	var asked atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"actions":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", serveInstallationToken)
	mux.HandleFunc("GET /repos/cybermonklabs/legion/actions/workflows/.github%2Fworkflows%2Fci.yaml/runs", func(w http.ResponseWriter, _ *http.Request) {
		asked.Store(true)
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprintf(w, `{"message":%q}`, plantedUpstreamText)
	})
	options := githubStandInOptions(t, mux.ServeHTTP)
	options.mergeWindowRepos = []string{shadowRepo}
	handler, _, _ := newTestServer(t, options)
	logged := captureDefaultLog(t)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly), nil, "alice")
	refusalWithoutPlantedText(t, response, logged, http.StatusBadGateway, "GITHUB_UNREADABLE", "merge_group runs of "+shadowRepo)
	if !asked.Load() {
		t.Error("the shadow report did not list the workflow's runs at GitHub")
	}
}

func plantedLinkedRead(t *testing.T, mint bool) {
	t.Helper()
	const commit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	mintAnswer := readCapturedAnswer(t, "github-refusals", "token-mint-bad-jwt-401.http").withJSON(t, func(body map[string]any) { body["message"] = plantedUpstreamText })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/tools/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":78,"permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("GET /repos/acme/widgets/installation", serveInstallation77)
	var asked atomic.Bool
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if mint && r.PathValue("id") == "78" {
			asked.Store(true)
			mintAnswer.serve(w, r)
			return
		}
		serveInstallationToken(w, r)
	})
	mux.HandleFunc("GET /repos/acme/widgets/commits/"+commit, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, commit)
	})
	mux.HandleFunc("GET /repos/acme/tools/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		asked.Store(true)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"message":%q}`, plantedUpstreamText)
	})
	handler, _, _ := newTestServer(t, githubStandInOptions(t, mux.ServeHTTP))
	issue := issueInRepository(t, handler, "RELL", "acme/widgets", "A linked read that did not answer").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	logged := captureDefaultLog(t)
	response := recordResult(t, handler, issue, resultBody("k1", "pass", commit, nil))
	refusalWithoutPlantedText(t, response, logged, http.StatusBadGateway, "GITHUB_UNREADABLE", "acme/tools", commit, "record the result again")
	if !asked.Load() || logged.Lines("could not say whether a linked repository holds a recorded result's commit") == "" {
		t.Error("the linked read failure did not reach refuseUnknownCommit's diagnostic")
	}
}

func serveInstallation77(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","checks":"read","pull_requests":"read"}}`)
}

func serveInstallationToken(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusCreated)
	fmt.Fprint(w, `{"token":"ghs_fake_77","expires_at":"2099-01-01T00:00:00Z"}`)
}

func plantedCheckRunRead(t *testing.T, mint bool, upstreamStatus, status int, code string) {
	t.Helper()
	name := "check-runs-not-found-404.http"
	if mint {
		name = "token-mint-bad-jwt-401.http"
	}
	refused := readCapturedAnswer(t, "github-refusals", name).withJSON(t, func(body map[string]any) {
		body["message"] = plantedUpstreamText
		body["status"] = fmt.Sprint(upstreamStatus)
	})
	refused.status = upstreamStatus
	checkRunAnswered(t, mint, refused, status, code)
}

func checkRunAnswered(t *testing.T, mint bool, refused capturedAnswer, status int, code string, words ...string) {
	t.Helper()
	var asked atomic.Bool
	fail := func(w http.ResponseWriter, r *http.Request) {
		asked.Store(true)
		refused.serve(w, r)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/"+specResultsRepository+"/installation", serveInstallation77)
	if mint {
		mux.HandleFunc("POST /app/installations/77/access_tokens", fail)
	} else {
		mux.HandleFunc("POST /app/installations/77/access_tokens", serveInstallationToken)
		mux.HandleFunc("GET /repos/"+specResultsRepository+"/check-runs/61", fail)
	}
	rig := &specResultsRig{brokerTokenRig: newBrokerTokenRigOn(t, githubStandInOptions(t, mux.ServeHTTP)), caller: newBrokerCaller(t)}
	createTestProject(t, rig.handler, specResultsProject)
	if set := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+specResultsProject+"/default-repository", map[string]any{"repo": specResultsRepository}); set.Code != http.StatusOK {
		t.Fatalf("set project default repository: %d %s", set.Code, set.Body)
	}
	token := rig.token(func(answer *ciphertoken.Introspection) { answer.CI.CheckRunID = "61" })
	logged := captureDefaultLog(t)
	response := rig.post(t, specResultsProject, token, passOf(buildCheck))
	refusalWithoutPlantedText(t, response, logged, status, code, "check run 61")
	for _, word := range words {
		if strings.Contains(response.Body.String(), word) || strings.Contains(logged.String(), word) {
			t.Errorf("the refusal or its log line repeats GitHub's words %q: %s %s", word, response.Body, logged)
		}
	}
	if !asked.Load() {
		t.Error("Dispatch did not make the GitHub request that this row refuses")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (transport transportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return transport(r)
}

func plantedSourceAccess(t *testing.T) {
	const repo = "legion/arch"
	const branch = "main"
	const project = "CORE"
	fake := twoSourceFake().handler(t)
	options := githubStandInOptions(t, fake.ServeHTTP)
	bootstrap, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, bootstrap, project)

	// GitHub's client drops the body's message when it builds these sentinels, so the test injects
	// the wrapped error at the transport.
	base, err := url.Parse(options.githubAPIBase)
	if err != nil {
		t.Fatal(err)
	}
	var failing atomic.Bool
	client, err := githubapp.New(options.app, options.githubAPIBase, githubapp.WithHTTPClient(&http.Client{
		Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			if failing.Load() {
				switch strings.TrimPrefix(r.URL.Path, base.Path) {
				case "/repos/" + repo + "/git/ref/heads/" + branch, "/repos/" + repo + "/commits/" + branch:
					return nil, fmt.Errorf("%w: %s", githubapp.ErrNoBranch, plantedUpstreamText)
				case "/repos/acme/widgets/installation":
					return nil, fmt.Errorf("%w: %s", githubapp.ErrNoContentsRead, plantedUpstreamText)
				}
			}
			return http.DefaultTransport.RoundTrip(r)
		}),
	}))
	if err != nil {
		t.Fatal(err)
	}
	deps.GitHub = client
	deps.Architecture = architecture.NewImporter(database, client, deps.Events)
	testcleanup.Add(t, deps.Architecture.Close)
	handler := http.NewServeMux()
	served := register(handler, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	putSource(t, handler, project, repo, branch)
	failing.Store(true)

	t.Run("put", func(t *testing.T) {
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodPut, sourcePath(project, repo), map[string]any{"branch": branch, "enabled": false}, "alice")
		refusalWithoutPlantedText(t, response, logged, http.StatusConflict, "SOURCE_ACCESS", githubapp.ErrNoBranch.Error(), repo, branch)
	})
	t.Run("sync", func(t *testing.T) {
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodPost, sourcePath(project, repo)+"/sync", nil, "alice")
		refusalWithoutPlantedText(t, response, logged, http.StatusConflict, "SOURCE_ACCESS", githubapp.ErrNoBranch.Error(), repo, branch)
	})
	t.Run("delivery settings", func(t *testing.T) {
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
			"deploy_repo": "acme/widgets", "deploy_workflow_path": ".github/workflows/deploy.yml",
			"production_job_names":    []string{"widgets-release / widgets-release"},
			"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
		}, "alice")
		refusalWithoutPlantedText(t, response, logged, http.StatusConflict, "DELIVERY_SETTINGS_ACCESS", githubapp.ErrNoContentsRead.Error())
	})
}

func plantedDeliveryWorkflowRead(t *testing.T) {
	for _, row := range []struct {
		name                   string
		upstreamStatus, status int
		code, says             string
	}{
		{"no Actions read", http.StatusForbidden, http.StatusConflict, "DELIVERY_SETTINGS_ACCESS", "acme/widgets"},
		{"GitHub unavailable", http.StatusServiceUnavailable, http.StatusBadGateway, "GITHUB_UNREADABLE", "deploy_workflow_path"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := deliverySettingsGitHub()
			fake.workflowStatus, fake.workflowMessage = row.upstreamStatus, plantedUpstreamText
			handler, _ := newArchitectureSourceServer(t, fake)
			logged := captureDefaultLog(t)
			response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
				"deploy_repo": "acme/widgets", "deploy_workflow_path": ".github/workflows/deploy.yml",
				"production_job_names":    []string{"widgets-release / widgets-release"},
				"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
			}, "alice")
			refusalWithoutPlantedText(t, response, logged, row.status, row.code, row.says)
		})
	}
}

func servePlantedListenerOutage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprintf(w, `{"error":%q}`, plantedUpstreamText)
}

func TestAListenerFailureAnswersAFixedMessage(t *testing.T) {
	// Not parallel: captureDefaultLog swaps the default logger (logtest.SetDefault).
	t.Run("broadcast recipient lookup", func(t *testing.T) {
		var asked atomic.Bool
		listener, _ := newBroadcastListener(t, broadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/tester" {
				return false
			}
			asked.Store(true)
			servePlantedListenerOutage(w)
			return true
		})
		handler, _ := newTargetedMessageHandler(t, listener.URL)
		logged := captureDefaultLog(t)
		response := postBroadcast(t, handler, map[string]any{
			"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"},
		}, "alice")
		refusalWithoutPlantedText(t, response, logged, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
		if !asked.Load() {
			t.Error("broadcast did not ask the listener about tester")
		}
	})
	t.Run("unsubscribe", func(t *testing.T) {
		var asked atomic.Bool
		var topic atomic.Pointer[string]
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/interests/planner", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"session_id":"planner","topics":[%q],"updated_at":1700000000000}`, *topic.Load())
		})
		mux.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, _ *http.Request) {
			asked.Store(true)
			servePlantedListenerOutage(w)
		})
		listener := httptest.NewServer(mux)
		testcleanup.Add(t, listener.Close)
		handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
		key := createTestIssue(t, handler, "TEST", "Remove a subscription")
		subscription := "notifications.dispatch.issue." + key + ".>"
		topic.Store(&subscription)

		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
		message := refusalWithoutPlantedText(t, response, logged, http.StatusBadGateway, "ENVOY_UNSUBSCRIBE_FAILED")
		// The listener client drops a non-200 unsubscribe body, and its own diagnostic is not the
		// API's message either.
		if strings.Contains(message, "POST /v1/interests/unsubscribe returned") {
			t.Errorf("unsubscribe repeated the listener client's error: %q", message)
		}
		if !asked.Load() {
			t.Error("Dispatch did not send the unsubscribe to the listener")
		}
	})
	t.Run("agents list", func(t *testing.T) {
		var asked atomic.Bool
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
			asked.Store(true)
			servePlantedListenerOutage(w)
		})
		listener := httptest.NewServer(mux)
		testcleanup.Add(t, listener.Close)
		handler := agentsHandler(t, listener.URL)
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		refusalWithoutPlantedText(t, response, logged, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
		if !asked.Load() {
			t.Error("Dispatch did not ask the listener for its sessions")
		}
	})
	t.Run("claim holder liveness", func(t *testing.T) {
		var failing, asked atomic.Bool
		listener, _ := newBroadcastListener(t, broadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
			if !failing.Load() || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/planner" {
				return false
			}
			asked.Store(true)
			servePlantedListenerOutage(w)
			return true
		})
		handler, _ := newTargetedMessageHandler(t, listener.URL)
		target := "/api/v1/issues/" + claimIssueKey(t, handler, "todo") + "/claim"
		claim := func(actor string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, target, map[string]any{"actor": claimActorBody(actor, actor)})
		}
		if first := claim("planner"); first.Code != http.StatusOK {
			t.Fatalf("first claim: %d %s, want 200", first.Code, first.Body)
		}
		failing.Store(true)
		logged := captureDefaultLog(t)
		refusalWithoutPlantedText(t, claim("tester"), logged, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
		if !asked.Load() {
			t.Error("the second claim did not ask whether the first holder is live")
		}
	})
	t.Run("reply authorization", plantedListenerReplyRefusals)
	t.Run("reply to a mention kept for a role", plantedKeptRoleReply)
	t.Run("absent-job result", plantedCIRecordRefusals)
}

type plantedCIEvidence struct{}

func (plantedCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, errors.New(plantedUpstreamText)
}

func plantedCIRecordRefusals(t *testing.T) {
	for _, row := range []struct {
		name, logs string
		staged     bool
	}{
		{"the record of the listener's events", "dispatch: read the CI record for an absent-job result", false},
		{"the listener's bucket", "dispatch: read the listener's CI record for an absent-job result", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const repo = "acme/widgets"
			logged := captureDefaultLog(t)
			options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.logger = slog.Default()
			if row.staged {
				records := &listenerBridgeFixture{commit: headCommit}
				records.set(cistore.State{}, false, errors.New(plantedUpstreamText))
				options.ciRecords, options.stagedCI = records, true
			} else {
				options.ciEvidence = plantedCIEvidence{}
			}
			handler, database, _, _ := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CIPLA", repo, "Record a result while the CI record cannot be read")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Break the published version." ci_check="runme"`))
			holdRole(t, handler, issue.Key, "tester", "ses-ci-tester")
			body := resultBody("fixture", "pass", headCommit, map[string]any{
				"actor":            map[string]string{"kind": "session", "id": "ses-ci-tester"},
				"surface":          "cli",
				"run":              "sh test-fixture.sh",
				"observed":         "The test passed on the checked-out commit.",
				"negative_control": "Changed the program's version; the test failed on that commit.",
			})
			delete(body, "role")
			response := bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
			refusalWithoutPlantedText(t, response, logged, http.StatusConflict, "CHECK_PROVED_BY_CI", "could not read", repo+" at "+headCommit)
			var line string
			for logLine := range strings.Lines(logged.String()) {
				if strings.Contains(logLine, row.logs) {
					line = logLine
				}
			}
			if !strings.Contains(line, "error_types=") || !strings.Contains(line, "site=") {
				t.Errorf("the failed read was not logged with its error's fields beside its refusal: %q", line)
			}
		})
	}
}

type plantedBody struct{}

func (plantedBody) Read([]byte) (int, error) { return 0, errors.New(plantedUpstreamText) }

type plantedShortBody struct{}

func (plantedShortBody) Read([]byte) (int, error) {
	return 0, fmt.Errorf("%s: %w", plantedUpstreamText, io.ErrUnexpectedEOF)
}

func TestAnUnreadableRequestBodyAnswersAFixedMessage(t *testing.T) {
	// Not parallel: captureDefaultLog swaps the default logger (logtest.SetDefault).
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "BODY", "Read a body that cannot be read", "Before.\n")
	uploads := "/api/v2/issues/" + issue.Key + "/artifacts"
	for _, row := range []struct {
		name, path, contentType, key, code string
		whole                              bool
	}{
		{"a body the /api/v2 decoder reads", "/api/v2/issues", "application/json", "", "REQUEST_BODY_UNREADABLE", true},
		{"a body the keyed layer reads", uploads, "application/json", "unreadable-body", "REQUEST_BODY_UNREADABLE", true},
		{"a JSON body its handler decodes", "/api/v1/issues", "application/json", "", "INVALID_JSON", false},
		{"a multipart upload", uploads, "multipart/form-data; boundary=unreadable", "", "INVALID_BODY", false},
		{"a /api/v1 multipart upload", "/api/v1/issues/" + issue.Key + "/artifacts", "multipart/form-data; boundary=unreadable", "", "ARTIFACT_INPUT", false},
	} {
		for _, body := range []struct {
			name, keySuffix string
			reader          io.Reader
			says            []string
		}{
			{"a read that fails", "", plantedBody{}, []string{"could not read the request body"}},
			{"a read that ends early", "-short", plantedShortBody{}, nil},
		} {
			t.Run(body.name+", "+row.name, func(t *testing.T) {
				logged := captureDefaultLog(t)
				request := newDispatchRequest(t, http.MethodPost, row.path, nil, "alice")
				request.Body, request.ContentLength = io.NopCloser(body.reader), -1
				request.Header.Set("Content-Type", row.contentType)
				if row.key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, row.key+body.keySuffix)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				message := refusalWithoutPlantedText(t, response, logged, http.StatusBadRequest, row.code, body.says...)
				if row.whole && message != "could not read the request body" {
					t.Errorf("refusal message %q, want exactly %q", message, "could not read the request body")
				}
			})
		}
	}
}

// A keyed write's body past the megabyte the keyed layer holds in memory is read back from the
// file it spilled to (readKeyedBody, keyedBody.reader); a failed read of that file answers the
// handler's INVALID_JSON with fixed text, holding neither the read's error nor the file's path.
func TestAFailedReadOfASpilledKeyedBodyAnswersAFixedMessage(t *testing.T) {
	t.Parallel()
	wire := append(append([]byte(`{"body":"`), bytes.Repeat([]byte("a"), keyedBodyInMemory)...), `"}`...)
	body, err := readKeyedBody(bytes.NewReader(wire), io.Discard, "application/json", handoffBodyLimit.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	defer body.close()
	if body.spill == nil {
		t.Fatalf("a body of %d bytes was not spilled", len(wire))
	}
	path := body.spill.Name()
	replay, err := body.reader()
	if err != nil {
		t.Fatal(err)
	}
	if err := body.spill.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/TEST-1/handoffs/implement", replay)
	request.Header.Set("Content-Type", "application/json")
	var input createHandoffInput
	err = decodeJSONWithin(request, &input, handoffBodyLimit.Bytes, handoffBodyLimit.TooLarge)
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.code.Name() != "INVALID_JSON" {
		t.Fatalf("a failed read of the spilled body answered %v, want INVALID_JSON", err)
	}
	for _, leak := range []string{filepath.Base(path), os.ErrClosed.Error()} {
		if strings.Contains(refusal.message, leak) {
			t.Errorf("the refusal %q holds %q", refusal.message, leak)
		}
	}
	if !strings.Contains(refusal.message, "could not read the request body") {
		t.Errorf("the refusal %q does not say the request body could not be read", refusal.message)
	}
}

func plantedKeptRoleReply(t *testing.T) {
	var failing, asked atomic.Bool
	var lookups atomic.Int32
	listener := newStoppedAgentListener(t)
	kept := listener.Config.Handler
	listener.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") && lookups.Add(1) > 1 {
			asked.Store(true)
			servePlantedListenerOutage(w)
			return
		}
		kept.ServeHTTP(w, r)
	})
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "A kept mention's reply", "before")
	target := "role:" + unstartedRole
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw",
		"mentions": []map[string]any{{"target": target}},
	}))
	if settled := settledCommentDeliveries(t, database, comment.ID); len(settled) != 1 ||
		settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
		t.Fatalf("the role mention's attempts = %#v, want one kept for the role", settled)
	}
	failing.Store(true)
	logged := captureDefaultLog(t)
	response := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "first-reviewer"}, "attempt": 1, "target": target, "body": "Answered.",
	})
	refusalWithoutPlantedText(t, response, logged, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "who holds "+unstartedRole)
	if !asked.Load() {
		t.Error("the reply did not ask the listener who holds the role")
	}
}

func plantedListenerReplyRefusals(t *testing.T) {
	const role, previous, replier = "canary-reviewer", "ses_previous", "ses_replier"
	upstream := &roleRouteListener{holders: map[string]string{}, lapsed: map[string]bool{}}
	upstream.claim(role, previous, true)
	rolePath := "/v1/roles/" + role
	successorsPath := "/v1/sessions/" + previous + "/successors"
	var failing, askedRole, askedSuccessors atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() && r.Method == http.MethodGet {
			switch r.URL.Path {
			case rolePath:
				askedRole.Store(true)
				servePlantedListenerOutage(w)
				return
			case successorsPath:
				askedSuccessors.Store(true)
				servePlantedListenerOutage(w)
				return
			}
		}
		upstream.serve(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "TEST", "Replies to a role and a session", "before")
	rig := &roleRouteReplies{listener: upstream, handler: handler, database: database, issue: issue.Key}
	roleMessage := rig.message(t, role, previous, "Who reviewed this?")
	directMessage := rig.direct(t, previous, "Did this reach you?")
	failing.Store(true)
	t.Run("role lookup", func(t *testing.T) {
		logged := captureDefaultLog(t)
		response := rig.replyMessage(t, roleMessage, replier, map[string]any{"body": "A reply"}, false)
		refusalWithoutPlantedText(t, response, logged, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "role:"+role)
		if !askedRole.Load() {
			t.Error("Dispatch did not ask who holds the role")
		}
	})
	t.Run("successors lookup", func(t *testing.T) {
		logged := captureDefaultLog(t)
		response := rig.replyMessage(t, directMessage, replier, map[string]any{"body": "A reply"}, false)
		refusalWithoutPlantedText(t, response, logged, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", previous)
		if !askedSuccessors.Load() {
			t.Error("Dispatch did not ask for successors of the attempt's session")
		}
	})
}

func TestABrokerFailureAnswersAFixedMessage(t *testing.T) {
	// Not parallel: captureDefaultLog swaps the default logger (logtest.SetDefault).
	const decideV1 = "/api/v1/credential-requests/rec1/approve"
	const decideV2 = "/api/v2/credential-requests/rec1/state"
	const listV1 = "/api/v1/credential-requests?approver=me"
	const listBroker = "GET /v1/pending"
	const decideBroker = "POST /v1/credential-requests/rec1/approve"
	const undeclaredMessage = "the secrets broker answered 409 GRANT_SHIFTING"

	read := func(name string) capturedAnswer { return readCapturedAnswer(t, "broker-refusals", name) }
	approval := read("decide-on-broker-page.http")
	proof := read("proof-invalid-401.http")
	internalFailure := read("broker-500.http")
	unknown := capturedAnswer{http.StatusConflict, http.Header{"Content-Type": {"application/json"}}, []byte(`{"code":"GRANT_SHIFTING","error":"the grant moved"}`)}
	badCode := capturedAnswer{http.StatusConflict, unknown.header, []byte(`{"code":"bad-code","error":"malformed refusal code"}`)}

	type relay struct {
		answer capturedAnswer
		route  string
		asked  atomic.Bool
	}
	var fixture atomic.Pointer[relay]
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := fixture.Load()
		if current == nil || current.route != r.Method+" "+r.URL.Path {
			http.NotFound(w, r)
			return
		}
		current.asked.Store(true)
		current.answer.serve(w, r)
	}))
	testcleanup.Add(t, broker.Close)
	handler := newCredentialTestHandler(t, broker.URL)
	const declaredMessage = "a secret request is decided only on the secrets broker's own page, not through Dispatch"
	for _, row := range []struct {
		name, method, target, brokerRoute string
		answer                            capturedAnswer
		status                            int
		code, message                     string
		keeps                             []string
	}{
		{"v2 declared", http.MethodPut, decideV2, decideBroker, approval, http.StatusForbidden, "DECIDE_ON_BROKER_PAGE", declaredMessage, []string{"answer_id", "approve_url"}},
		{"v2 undeclared", http.MethodPut, decideV2, decideBroker, unknown, http.StatusBadGateway, "AGENT_SECRETS_REFUSAL_UNDECLARED", undeclaredMessage, nil},
		{"v1 approval", http.MethodPost, decideV1, decideBroker, approval, http.StatusForbidden, "DECIDE_ON_BROKER_PAGE", declaredMessage, []string{"answer_id", "approve_url"}},
		{"v1 proof", http.MethodGet, listV1, listBroker, proof, http.StatusUnauthorized, "PROOF_INVALID", "", []string{"answer_id"}},
		{"v1 broker 500", http.MethodGet, listV1, listBroker, internalFailure, http.StatusInternalServerError, "INTERNAL", "", nil},
		{"v1 undeclared", http.MethodGet, listV1, listBroker, unknown, http.StatusConflict, "GRANT_SHIFTING", undeclaredMessage, nil},
		{"v1 invalid code", http.MethodGet, listV1, listBroker, badCode, http.StatusConflict, "AGENT_SECRETS_UNAVAILABLE", "", nil},
		{"v1 plain 405", http.MethodGet, listV1, listBroker, read("method-not-allowed-405.http"), http.StatusMethodNotAllowed, "AGENT_SECRETS_UNAVAILABLE", "", nil},
		{"v1 plain 404", http.MethodGet, listV1, listBroker, read("not-found-404.http"), http.StatusNotFound, "AGENT_SECRETS_UNAVAILABLE", "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			kept := make(map[string]any)
			answer := row.answer
			if strings.HasPrefix(answer.header.Get("Content-Type"), "application/json") {
				answer = answer.withJSON(t, func(body map[string]any) {
					for _, name := range row.keeps {
						if kept[name] = body[name]; kept[name] == nil {
							t.Fatalf("broker fixture does not carry %s", name)
						}
					}
					body["error"] = body["error"].(string) + ": " + plantedUpstreamText
					body["detail"] = plantedCredential
				})
			} else {
				answer.body = []byte(string(answer.body) + plantedUpstreamText + "\n")
			}
			current := &relay{answer: answer, route: row.brokerRoute}
			fixture.Store(current)
			var input any
			switch row.method {
			case http.MethodPut:
				input = map[string]string{"state": "approved"}
			case http.MethodPost:
				input = map[string]any{}
			}
			logged := captureDefaultLog(t)
			response := dispatchRequest(t, handler, row.method, row.target, input, "alice")
			if !current.asked.Load() {
				t.Fatalf("Dispatch did not call %s: %d %s", row.brokerRoute, response.Code, response.Body)
			}
			message := refusalWithoutPlantedText(t, response, logged, row.status, row.code)
			if row.message != "" && message != row.message {
				t.Errorf("broker refusal message = %q, want %q", message, row.message)
			}
			body := decodeBody[map[string]any](t, response)
			// A /api/v2 refusal is a problem: its four members of RFC 9457 come before code and error.
			header := 0
			if response.Header().Get("Content-Type") == apirefusal.ProblemContentType {
				header = 4
				if body["detail"] != body["error"] || body["type"] != dispatchwire.ProblemType(row.code) {
					t.Errorf("broker refusal %v is no problem of %s whose detail is its error", body, row.code)
				}
			}
			if len(body) != header+2+len(kept) {
				t.Errorf("broker refusal has extra or missing members: %v; want code, error and %v", body, kept)
			}
			for name, value := range kept {
				if body[name] != value {
					t.Errorf("broker refusal %s = %v, want %v", name, body[name], value)
				}
			}
		})
	}
	t.Run("unanswered", func(t *testing.T) {
		handler := newCredentialTestHandler(t, "http://"+testport.Refused(t))
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-grants", nil, "alice")
		if message := refusalWithoutPlantedText(t, response, logged, http.StatusServiceUnavailable, "AGENT_SECRETS_UNAVAILABLE"); message != "the secrets broker is unreachable" {
			t.Errorf("unanswered broker message = %q, want %q", message, "the secrets broker is unreachable")
		}
	})
}

const failingHookDocument = "failing-hook-document"

type failingHookLoad struct {
	docs.VersionedStore
	failure atomic.Pointer[string]
}

func (s *failingHookLoad) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if room != failingHookDocument {
		return s.VersionedStore.Load(ctx, room)
	}
	return persistence.LoadResult{}, &pgconn.PgError{Code: "XX000", Message: *s.failure.Load()}
}

// A test hook whose read of the document store fails answers one body whatever the store's error
// said, and neither that body nor a log line holds the error's text.
func TestATestHookFailureAnswersAFixedMessage(t *testing.T) {
	// Not parallel: captureDefaultLog swaps the default logger (logtest.SetDefault).
	failing := &failingHookLoad{}
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		failing.VersionedStore = docs.NewPgVersioned(database)
		service := docs.New(docs.Deps{Store: database, Persistence: failing, Events: events.NewBroker(), Settle: time.Hour, TestHooks: true})
		shutDownAtEnd(t, service)
		return service
	}, func(input *DepsInput) { input.TestHooksEnabled = true })
	var answers []string
	for _, planted := range []string{plantedUpstreamText, plantedToken} {
		failing.failure.Store(&planted)
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+failingHookDocument+"/_test/yjs-state", nil, "alice")
		refusalWithoutPlantedText(t, response, logged, http.StatusInternalServerError, "TEST_HOOK_FAILED")
		if logged.Lines("pg_code=XX000") == "" {
			t.Errorf("no log line names the store's failure by its SQLSTATE: %s", logged)
		}
		answers = append(answers, response.Body.String())
	}
	if answers[0] != answers[1] {
		t.Errorf("two failures of the store were answered %q and %q, want one answer", answers[0], answers[1])
	}
}

func TestAnExternalLinkTakenNamesNoDatabaseText(t *testing.T) {
	// Not parallel: captureDefaultLog swaps the default logger (logtest.SetDefault).
	handler, database, _ := newTestServer(t, testServerOptions{})
	key := createTestIssue(t, handler, "TEST", "Add a link")
	const requested = "https://github.com/acme/widgets/pull/9"
	_, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create function planted_external_link_taken() returns trigger language plpgsql as $$
		begin
			raise unique_violation using
				message = 'duplicate key value violates unique constraint "issue_external_links_url"',
				detail = 'Key (url)=(%s) already exists.',
				constraint = 'issue_external_links_url', table = 'issue_external_links';
		end;
		$$;
		create trigger planted_external_link_taken before insert on issue_external_links
			for each row execute function planted_external_link_taken();`, plantedCredential))
	if err != nil {
		t.Fatalf("inject unique violation: %v", err)
	}
	logged := captureDefaultLog(t)
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"external_links": []map[string]string{{"url": requested}}}, "alice")
	want := requested + " is already linked from another issue"
	if message := refusalWithoutPlantedText(t, response, logged, http.StatusConflict, "EXTERNAL_LINK_TAKEN"); message != want {
		t.Errorf("external link refusal = %q, want %q", message, want)
	}
}

func TestAnInternalAnswerLogsNoCredential(t *testing.T) {
	// Not parallel: captureDefaultLog swaps the default logger (logtest.SetDefault).
	t.Run("architecture source token mint", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /repos/acme/widgets/installation", serveInstallation77)
		failure := readCapturedAnswer(t, "github-refusals", "token-mint-bad-jwt-401.http").withJSON(t, func(body map[string]any) { body["message"] = plantedToken })
		var asked atomic.Bool
		mux.HandleFunc("POST /app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
			asked.Store(true)
			failure.serve(w, r)
		})
		handler, _, _ := newTestServer(t, githubStandInOptions(t, mux.ServeHTTP))
		createTestProject(t, handler, "CORE")
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "acme/widgets"), map[string]string{"branch": "main"}, "alice")
		requireInternalRefusal(t, response, logged, "putArchitectureSourceFrom")
		if !asked.Load() {
			t.Error("the source PUT never attempted to mint a GitHub token")
		}
	})
	t.Run("broker list read", func(t *testing.T) {
		var createdAt atomic.Pointer[string]
		var asked atomic.Bool
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/grants" {
				http.NotFound(w, r)
				return
			}
			asked.Store(true)
			w.Header().Set("Content-Type", "application/json")
			// time's parse error quotes the value it could not parse.
			fmt.Fprintf(w, `{"grants":[{"grant_id":"grant1","granted":"approval","names":["DB"],"created_at":%q}]}`, *createdAt.Load())
		}))
		testcleanup.Add(t, broker.Close)
		handler := newCredentialTestHandler(t, broker.URL)
		var answers []string
		for _, planted := range []string{plantedUpstreamText, plantedToken} {
			createdAt.Store(&planted)
			logged := captureDefaultLog(t)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-grants", nil, "alice")
			refusalWithoutPlantedText(t, response, logged, http.StatusInternalServerError, "INTERNAL")
			requireInternalLog(t, logged, "writeBrokerPage", "*time.ParseError")
			answers = append(answers, response.Body.String())
		}
		if !asked.Load() {
			t.Error("Dispatch did not ask the broker for the caller's grants")
		}
		if answers[0] != answers[1] {
			t.Errorf("two grant lists Dispatch could not read were answered %q and %q, want one answer", answers[0], answers[1])
		}
	})
	t.Run("Postgres error", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{})
		key := createTestIssue(t, handler, "TEST", "Hold the guard")
		const guarded = "A title the guard refuses"
		_, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
			create function planted_issues_guard() returns trigger language plpgsql as $$
			begin
				raise exception using message = '%s', errcode = 'check_violation',
					constraint = 'issues_guard', table = 'issues';
			end;
			$$;
			create trigger planted_issues_guard before update on issues
				for each row when (new.title = '%s') execute function planted_issues_guard();`, plantedToken, guarded))
		if err != nil {
			t.Fatalf("install the guard: %v", err)
		}
		logged := captureDefaultLog(t)
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": guarded}, "alice")
		requireInternalRefusal(t, response, logged, "answerIssueWrite", "*pgconn.PgError", "23514", "issues_guard")
	})
}

func requireInternalRefusal(t *testing.T, response *httptest.ResponseRecorder, logged *logtest.Buffer, site string, fields ...string) {
	t.Helper()
	refusalWithoutPlantedText(t, response, logged, http.StatusInternalServerError, "INTERNAL")
	if want := "{\"code\":\"INTERNAL\",\"error\":\"internal server error\"}\n"; response.Body.String() != want {
		t.Errorf("internal refusal = %q, want %q", response.Body, want)
	}
	requireInternalLog(t, logged, site, fields...)
}

func requireInternalLog(t *testing.T, logged *logtest.Buffer, site string, fields ...string) {
	t.Helper()
	line := logged.Lines("dispatch: API handler failed")
	if !regexp.MustCompile(`site=\S*\b`+regexp.QuoteMeta(site)+`\b\S*:[1-9][0-9]*`).MatchString(line) ||
		!regexp.MustCompile(`\*(errors|fmt|url|pgconn|githubapp|cipher)\.[[:alnum:]_]+`).MatchString(line) {
		t.Errorf("internal refusal log = %q, want a Go error type and the site %s:line", line, site)
	}
	for _, field := range fields {
		if !strings.Contains(line, field) {
			t.Errorf("internal refusal log = %q, want typed diagnostic %q", line, field)
		}
	}
}
