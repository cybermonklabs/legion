//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

// TestCheckStatesResultGrantFixture serves the check-states driver over private pipes.
// It uses the broker's compiled result-write fixture to keep the exchange, airlock and token
// introspection real. Only the issuers and Dispatch's TLS ingress are local fixture endpoints.
func TestCheckStatesResultGrantFixture(t *testing.T) {
	// Not parallel: the driver owns this process's standard input and output.
	dir := os.Getenv("CHECK_STATES_RESULT_GRANT_DIR")
	if dir == "" {
		t.Skip("the check-states driver owns the result grant fixture")
	}
	reply := os.NewFile(3, "check-states-result-grant-replies")
	defer reply.Close()
	syscall.CloseOnExec(3)
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("the fixture needs the driver's Postgres server")
	}
	repo, projectKey := os.Getenv("CHECK_STATES_RESULT_GRANT_REPO"), os.Getenv("CHECK_STATES_RESULT_GRANT_PROJECT")
	if repo == "" || projectKey == "" {
		t.Fatal("the driver must supply a repository and project")
	}
	path := "/api/v2/projects/" + projectKey + "/test-reports"
	const callerWorkflow = ".github/workflows/ci.yaml"
	const publisherWorkflow = ".github/workflows/test-report.yaml"
	const daemonAccount = "system:serviceaccount:example-ns:check-states-daemon"
	e := newResultsEnvironment(t,
		"BROKER_EXCHANGE_RESULT_WORKFLOWS="+repo+"="+publisherWorkflow+"=refs/heads/main=refs/pull/*/merge="+projectKey+"="+person,
		"BROKER_PROFILES_FILE="+profilesFile(t, fmt.Sprintf(`{"profiles":[{"name":"DISPATCH_RESULTS_TOKEN","proxy":{"hosts":[%q],"headers":["Authorization"],"allow":[{"method":"POST","pathPrefix":%q}],"kind":"dpop"}}]}`, resultsBoundHost, path)),
	)
	for i, setting := range e.env {
		if strings.HasPrefix(setting, "BROKER_EXCHANGE_ACCOUNTS=") {
			e.env[i] += " " + daemonAccount + "=" + projectKey + "=" + person + "=legion-daemon:" + projectKey
			break
		}
	}
	var target atomic.Pointer[url.URL]
	proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target.Load())
	}, Transport: &http.Transport{}}
	e.dispatch.service.AnswerWith(func(w http.ResponseWriter, req *http.Request, seen proxyrulestest.Request) bool {
		if target.Load() == nil || req.Method != http.MethodPost || req.URL.Path != path {
			http.NotFound(w, req)
			return true
		}
		// The TLS fixture records the body before handing the request to this relay.
		req.Body = io.NopCloser(strings.NewReader(seen.Body))
		proxy.ServeHTTP(w, req)
		return true
	})
	b := e.start(t)
	t.Cleanup(func() {
		if err := os.WriteFile(filepath.Join(dir, "cipherd.log"), []byte(b.Log()), 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(dir, "account-token"), []byte(e.apiToken), 0o600); err != nil {
		t.Fatal(err)
	}
	token := mintPodToken(t, e.cluster, e.clusterKey, daemonAccount, exchangeAudience, "check-states-daemon")
	if err := os.WriteFile(filepath.Join(dir, "daemon-token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(reply)
	if err := out.Encode(map[string]string{"broker": "http://" + b.Addr, "origin": "https://" + resultsBoundHost}); err != nil {
		t.Fatal(err)
	}
	for {
		var call struct {
			Dispatch, Ref, SHA, WorkflowSHA string
			RunID, CheckRunID               int64
			Report                          json.RawMessage
		}
		if err := in.Decode(&call); errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		upstream, err := url.Parse(call.Dispatch)
		if err != nil || upstream.Scheme != "http" || upstream.Hostname() != "127.0.0.1" || upstream.Port() == "" || upstream.User != nil || upstream.Path != "" || upstream.RawQuery != "" || upstream.Fragment != "" {
			t.Fatal("the report target must be the fixture's loopback Dispatch origin")
		}
		target.Store(upstream)
		result := func() (answer struct {
			Status    int
			Forwarded bool
			Body      string
		}) {
			now := time.Now()
			run := strconv.FormatInt(call.RunID, 10)
			subject := e.github.Mint(t, e.githubKey, map[string]any{
				"iss": e.github.URL(), "sub": "repo:" + repo + ":pull_request", "aud": workflowAudience,
				"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix(),
				"jti":        "check-states-" + run,
				"repository": repo, "workflow_ref": repo + "/" + callerWorkflow + "@" + call.Ref,
				"job_workflow_ref": repo + "/" + publisherWorkflow + "@refs/heads/main", "job_workflow_sha": call.WorkflowSHA,
				"ref": call.Ref, "sha": call.SHA, "event_name": "pull_request", "run_id": run, "run_attempt": "1",
				"runner_environment": "github-hosted", "check_run_id": strconv.FormatInt(call.CheckRunID, 10),
			})
			grant := e.grantForSubject(t, b, run, subject)
			client := grant.client(t, b)
			defer client.CloseIdleConnections()
			request, err := http.NewRequest(http.MethodPost, "https://"+resultsBoundHost+path, bytes.NewReader(call.Report))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "DPoP "+grant.placeholder)
			request.Header.Set("Content-Type", "application/json")
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			answer.Status = response.StatusCode
			answer.Forwarded = response.Header.Get("Cipher-Proxy-Forwarded") == "true"
			answer.Body = string(body)
			return answer
		}()
		if err := out.Encode(result); err != nil {
			t.Fatal(err)
		}
	}
}
