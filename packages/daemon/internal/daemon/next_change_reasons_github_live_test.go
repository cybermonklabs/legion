//go:build e2e

package daemon

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The graph and its ancestry stay in doneByChecksGitHub. This proof keeps its own token-mode
// boot handlers and API-only host policy, sharing just the certificate and CONNECT relay with
// deliveryRankProof.baseGitHub, whose backend serves real Git and one fixed head.
func (f *reasonFixture) githubTLS(dir string) (string, string) {
	t := f.t
	cert, pem := githubFixtureCert(t)
	ca := filepath.Join(dir, "github.pem")
	reasonWrite(t, ca, pem)
	upstream, err := url.Parse(f.graph.url)
	if err != nil {
		t.Fatal(err)
	}
	graph := httputil.NewSingleHostReverseProxy(upstream)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/graphql":
			var body struct {
				Query string `json:"query"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "invalid fixture GraphQL request", 400)
				t.Error(err)
				return
			}
			if !strings.Contains(body.Query, "viewer") {
				http.Error(w, "unexpected fixture GraphQL operation", 400)
				t.Errorf("unplanned GraphQL: %s", body.Query)
				return
			}
			role := "implement"
			if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
				role = "review"
			}
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, role)
		case "/apps/legion-implement":
			fmt.Fprint(w, `{"id":1,"slug":"legion-implement"}`)
		case "/apps/legion-review":
			fmt.Fprint(w, `{"id":2,"slug":"legion-review"}`)
		case "/users/legion-implement[bot]", "/users/legion-review[bot]":
			fmt.Fprint(w, `{"id":42}`)
		case "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
		default:
			graph.ServeHTTP(w, r)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "api.github.com:443" {
			http.Error(w, "only the fixture GitHub API is available", http.StatusBadGateway)
			t.Errorf("refused unplanned external address: %s %s", r.Method, r.Host)
			return
		}
		relayConnect(w, server.Listener.Addr().String(), "fixture GitHub is unavailable")
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca
}

// dispatchGitHub is the GitHub the separate ci_check fixture's Dispatch reads: the graph's, but for
// a check-runs listing, which fails the case. Dispatch's results read takes CI only from Dispatch's
// own CI record, which GitHub's CI deliveries fill through the CI lane, and asks GitHub nothing for
// CI; the one CI delivery that reaches this Dispatch is the check run captureBoundaryResponses
// posts to the listener. A listing asked for is written to the evidence and answered 410 so the
// case names it.
func (f *reasonFixture) dispatchGitHub() string {
	t := f.t
	upstream, err := url.Parse(f.graph.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			const body = `{"message":"the fixture serves no check runs: Dispatch reads CI only from its own CI record"}`
			reasonJSON(t, filepath.Join(f.evidence, "github-check-runs-request.json"), map[string]any{"method": r.Method, "route": r.URL.RequestURI(), "status": 410, "body": body})
			t.Errorf("Dispatch asked GitHub %s %s; it reads CI only from its own CI record", r.Method, r.URL.RequestURI())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, body)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// recordHoldsNoRow is the words of the selection's detail for a head Dispatch's CI record holds no
// row of (cievents.SelectionInput), which the c-failed check's `ci` carries before any CI delivery
// of its head reaches Dispatch.
const recordHoldsNoRow = "the record holds no row of the head"

// reasonCIJob is the CI job c-failed's ci_check names, and reasonCIRunID the id of its one check
// run at the boundary head (statesRun, whose suite and workflow run ids follow from it).
const (
	reasonCIJob   = "fixture-unit"
	reasonCIRunID = 9901
)

// captureBoundaryResponses files an issue of its own, apart from the case's daemon, and reads its
// results at one head twice. c-conflict holds a pass and a fail. c-failed, which a CI job proves,
// reads unread for read_failed both times: first because Dispatch's CI record holds no row of the
// head, then, once the job's check run alone has reached Dispatch through the listener, because the
// record lacks that run's check suite.
func (f *reasonFixture) captureBoundaryResponses() {
	f.t.Helper()
	f.gate.check(f.t)
	// End this case's daemon BEFORE additional isolated inputs spend time at Dispatch.
	// Dependencies remain available until the shared-file stop/stopped handshake completes.
	f.stopDaemon()
	original := f.key
	defer func() { f.key = original }()
	var issue createdIssue
	f.person("POST", "/api/v1/issues", map[string]string{"project": f.project, "title": "Isolated conflicting and unread check inputs"}, 201, &issue)
	f.key = issue.Key
	verification := "# Verification\n\n:::check{#c-conflict surface=\"cli\" when=\"default_branch\" run=\"fixture conflict\"}\nThe recorded answers conflict.\n:::\n\n:::check{#c-failed surface=\"cli\" when=\"before_merge\" ci_check=\"" + reasonCIJob + "\" negative_control=\"A run whose check suite Dispatch's CI record lacks cannot establish a pass.\"}\nThe " + reasonCIJob + " job passes at the head.\n:::\n"
	f.person("POST", "/api/v1/issues/"+f.key+"/artifacts", map[string]string{"name": "verification.md", "content": verification}, 201, nil)
	const head = "ffffffffff" + "ffffffffff" + "ffffffffff" + "ffffffffff"
	const number = 99
	f.graph.open(number, claim.IssueBranch(f.key), head)
	pass := f.result("c-conflict", "pass", head)
	fail := f.result("c-conflict", "fail", head)
	got, ci := f.boundaryResults(head, "boundary-response.json")
	conflict := f.block(got, "c-conflict").PassStands
	if conflict.Answer != "unknown" || conflict.Reason != "pass_and_fail" || !slices.Contains(conflict.Results, pass) || !slices.Contains(conflict.Results, fail) {
		f.t.Fatalf("real Dispatch did not compute the isolated conflict: %+v", conflict)
	}
	// No CI delivery of the head has reached Dispatch yet, so the check CI proves is unknown for
	// read_failed because Dispatch's CI record holds no row of the head, which its `ci` says, and
	// not because a GitHub read failed: dispatchGitHub fails the case on any check-runs listing.
	f.requireUnread(got, ci, recordHoldsNoRow, "")

	// The job's terminal success reaches the listener as GitHub delivers its check run, signed, and
	// nothing of its check suite or its workflow run does. Once Dispatch's CI intake has applied the
	// listener's copy, the record holds a row of the head, and the check is unknown for read_failed
	// again, now because the record lacks the run's check suite, which its `ci` names.
	completed := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	run := statesRun{id: reasonCIRunID, name: reasonCIJob, status: "completed", conclusion: "success", startedAt: completed.Add(-time.Minute), completedAt: completed}
	listener := startStatesListener(f.t, f.natsURL, f.evidence)
	delivery := fmt.Sprintf("next-change-reasons-check_run-%d", time.Now().UnixNano())
	listener.postAs("check_run", delivery, checkRunHook("completed", statesPull{number: number, head: head, branch: claim.IssueBranch(f.key)}, head, run))
	awaitCIApplied(f.t, f.scratch.database, []string{delivery})
	got, ci = f.boundaryResults(head, "boundary-gap-response.json")
	f.requireUnread(got, ci, fmt.Sprintf("check suite %d", run.suiteID()), recordHoldsNoRow)
	reasonJSON(f.t, filepath.Join(f.evidence, "boundary-inputs.json"), map[string]any{"issue": f.key, "at": head, "pass": pass, "fail": fail,
		"check_run": map[string]any{"delivery": delivery, "id": run.id, "suite": run.suiteID()},
		"route":     "GET /api/v1/issues/" + f.key + "/results?at=" + head})
}

// boundaryCI is the ci member of a check as the results route answers it.
type boundaryCI struct {
	State  string `json:"state"`
	Case   string `json:"case"`
	Detail string `json:"detail"`
}

// boundaryResults reads the issue's results at head, keeps the answer in the evidence as name, and
// answers it with c-failed's ci member, nil where the answer gives it none.
func (f *reasonFixture) boundaryResults(head, name string) (dispatch.IssueResults, *boundaryCI) {
	f.t.Helper()
	status, data := f.request("GET", "/api/v1/issues/"+f.key+"/results?at="+head, nil, true)
	reasonWrite(f.t, filepath.Join(f.evidence, name), data)
	if status != 200 {
		f.t.Fatalf("isolated boundary results HTTP %d: %s", status, data)
	}
	var got dispatch.IssueResults
	if err := json.Unmarshal(data, &got); err != nil {
		f.t.Fatal(err)
	}
	var raw struct {
		Checks []struct {
			BlockID string      `json:"block_id"`
			CI      *boundaryCI `json:"ci"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		f.t.Fatal(err)
	}
	for _, check := range raw.Checks {
		if check.BlockID == "c-failed" {
			return got, check.CI
		}
	}
	return got, nil
}

// requireUnread ends the case unless got gives c-failed unknown for read_failed and ci is unread
// for read_failed with a detail that says want and, where notWant is not "", does not say notWant.
func (f *reasonFixture) requireUnread(got dispatch.IssueResults, ci *boundaryCI, want, notWant string) {
	f.t.Helper()
	if failed := f.block(got, "c-failed").PassStands; failed.Answer != "unknown" || failed.Reason != "read_failed" {
		f.t.Fatalf("real Dispatch gave c-failed %+v, want unknown for read_failed", failed)
	}
	if ci == nil || ci.State != "unread" || ci.Case != "read_failed" || !strings.Contains(ci.Detail, want) || notWant != "" && strings.Contains(ci.Detail, notWant) {
		f.t.Fatalf("c-failed's ci is %+v, want unread for read_failed with a detail saying %q and not %q", ci, want, notWant)
	}
}
