//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testexec"
)

func TestCIWaitMatchesStoredHeadAndNeverReportsAnAbsentHead(t *testing.T) {
	client := setupPublishTestClient(t)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-test", logging.New("ci-wait-test"))

	const head = "1234567890abcdef1234567890abcdef12345678"
	const other = "a234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.example.repo.pr.42.checks"
	payload := publishCIWaitFixture(t, client, subject, "example/repo", 42, head)

	for _, test := range []struct {
		name     string
		sha      string
		timeout  string
		deadline time.Time
		want     int
	}{
		{"stored result", head, "3s", time.Time{}, http.StatusOK},
		{"unrelated stored result", other, "25ms", time.Time{}, http.StatusRequestTimeout},
		{"elapsed caller deadline with a stored result", head, "3s", time.Now().Add(-time.Minute), http.StatusRequestTimeout},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+test.sha+"&timeout="+test.timeout, nil)
			if !test.deadline.IsZero() {
				query := request.URL.Query()
				query.Set("deadline", test.deadline.Format(time.RFC3339Nano))
				request.URL.RawQuery = query.Encode()
			}
			mux.ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf("HTTP %d %s, want %d", recorder.Code, recorder.Body, test.want)
			}
			if test.want == http.StatusOK && strings.TrimSpace(recorder.Body.String()) != payload {
				t.Fatalf("got %s, want %s", recorder.Body, payload)
			}
		})
	}
	t.Run("live result", func(t *testing.T) {
		before := client.Connection().NumSubscriptions()
		answer := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+other+"&timeout=5s", nil)
			mux.ServeHTTP(recorder, request)
			answer <- recorder
		}()
		testwait.Until(t, "the waiter subscribes to the live settlement", func() (int, bool) {
			select {
			case premature := <-answer:
				t.Fatalf("wait returned before publication: HTTP %d %s", premature.Code, premature.Body)
			default:
			}
			count := client.Connection().NumSubscriptions()
			return count, count > before
		})
		live := publishCIWaitFixture(t, client, subject, "example/repo", 42, other)
		recorder := testwait.Receive(t, "live settlement", answer)
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != live {
			t.Fatalf("live settlement returned HTTP %d %s, want %s", recorder.Code, recorder.Body, live)
		}
	})
	t.Run("stored target before a late unrelated settlement", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+head+"&timeout=2s", nil)
		mux.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != payload {
			t.Fatalf("stored target returned HTTP %d %s, want %s", recorder.Code, recorder.Body, payload)
		}
	})
}

func TestCIWaitChecksTheCurrentAttemptBeforeReturningRetainedSettlement(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	logger := logging.New("ci-wait-current-test")
	store, err := cistore.Open(t.Context(), client.Connection(), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.StopWatch)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	records, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	const sha = "1234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.example.repo.pr.42.checks"
	key := cistore.Key("example", "repo", "42", sha)
	settled := cistore.State{
		Owner: "example", Repo: "repo", Number: "42", SHA: sha, Generation: 1,
		SettledEmitted: true, EmittedCount: 1,
		Checks: map[string]cistore.Check{"build": {Name: "build", Status: "completed", Conclusion: "success", CheckRunID: 20}},
	}
	payload, err := json.Marshal(cistore.SummaryOf(settled))
	if err != nil {
		t.Fatal(err)
	}
	publish(t, client, newEnvelope("github", subject, string(payload)))
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, ciStore: store}, "ci-wait-test", logger)
	for _, tc := range []struct {
		name    string
		current *cistore.State
		want    int
	}{
		{"unknown current record", nil, http.StatusServiceUnavailable},
		{"current settlement", &settled, http.StatusOK},
		{"new run awaiting completion", &cistore.State{
			Owner: "example", Repo: "repo", Number: "42", SHA: sha, Generation: 2, EmittedCount: 1,
			Checks: map[string]cistore.Check{"build": {Name: "build", Status: "queued", CheckRunID: 21}},
		}, http.StatusRequestTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.current != nil {
				data, err := json.Marshal(tc.current)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := records.Put(key, data); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+sha+"&timeout=1s", nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, req)
			if reply.Code != tc.want {
				t.Fatalf("HTTP %d %s, want %d", reply.Code, reply.Body, tc.want)
			}
			if tc.want == http.StatusOK && reply.Body.String() != string(payload) {
				t.Fatalf("settlement %s, want %s", reply.Body, payload)
			}
		})
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+sha+"&timeout=5s", nil)
	answer := startCIWaitForCredential(t, client, mux, req, subject)
	settled.Generation = 3
	settled.Checks["build"] = cistore.Check{Name: "build", Status: "completed", Conclusion: "failure", CheckRunID: 21}
	data, err := json.Marshal(settled)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := records.Put(key, data); err != nil {
		t.Fatal(err)
	}
	replacement, err := json.Marshal(cistore.SummaryOf(settled))
	if err != nil {
		t.Fatal(err)
	}
	publish(t, client, newEnvelope("github", subject, string(replacement)))
	reply := testwait.Receive(t, "the rerun's settlement", answer)
	if reply.Code != http.StatusOK || reply.Body.String() != string(replacement) {
		t.Fatalf("HTTP %d %s, want the rerun's settlement %s", reply.Code, reply.Body, replacement)
	}
}

func TestCIWaitSelectsCurrentSnapshotWhenTheAttemptIDsAreEqual(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	records, err := bus.EnsureKeyValue(t.Context(), client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: nats.FileStorage, TTL: bus.CIStateBucketMaxAge,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-reset", logging.New("ci-wait-reset"))
	const sha = "1234567890abcdef1234567890abcdef12345678"
	for _, tc := range []struct {
		name       string
		number     string
		generation uint64
	}{
		{"generation reset", "42", 1},
		{"equal generation", "43", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := "notifications.github.example.repo.pr." + tc.number + ".checks"
			state := cistore.State{
				Owner: "example", Repo: "repo", Number: tc.number, SHA: sha, Generation: 8,
				SettledEmitted: true, EmittedCount: 1,
				Checks: map[string]cistore.Check{"build": {Name: "build", Status: "completed", Conclusion: "success", CheckRunID: 20}},
			}
			old, err := json.Marshal(cistore.SummaryOf(state))
			if err != nil {
				t.Fatal(err)
			}
			publish(t, client, newEnvelope("github", subject, string(old)))
			state.Generation = tc.generation
			state.Checks["build"] = cistore.Check{Name: "build", Status: "completed", Conclusion: "failure", CheckRunID: 20}
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := records.Put(cistore.Key(state.Owner, state.Repo, state.Number, state.SHA), data); err != nil {
				t.Fatal(err)
			}
			current, err := json.Marshal(cistore.SummaryOf(state))
			if err != nil {
				t.Fatal(err)
			}
			publish(t, client, newEnvelope("github", subject, string(current)))
			publish(t, client, newEnvelope("github", subject, string(old)))
			req := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr="+tc.number+"&sha="+sha+"&timeout=2s", nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, req)
			if reply.Code != http.StatusOK || reply.Body.String() != string(current) {
				t.Fatalf("HTTP %d %s, want current settlement %s", reply.Code, reply.Body, current)
			}
		})
	}
}

func TestCIWaitRefusesAnObsoleteRecordUnderAnotherSpelling(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const sha, repo, number = "1234567890abcdef1234567890abcdef12345678", "example/repo", "42"
	const subject = "notifications.github.example.repo.pr.42.checks"
	publishCIWaitFixture(t, client, subject, repo, 42, sha)
	records, err := bus.EnsureKeyValue(t.Context(), client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: nats.FileStorage, TTL: bus.CIStateBucketMaxAge,
	})
	if err != nil {
		t.Fatal(err)
	}
	alternate := cistore.State{
		Owner: "Example", Repo: "Repo", Number: number, SHA: sha, Generation: 2,
		Checks: map[string]cistore.Check{"test": {Name: "test", Status: "completed", Conclusion: "failure", CheckRunID: 13}},
	}
	data, err := json.Marshal(alternate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := records.Put(cistore.Key(alternate.Owner, alternate.Repo, number, sha), data); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-spelling", logging.New("ci-wait-spelling"))
	req := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo="+repo+"&pr="+number+"&sha="+sha+"&timeout=5s", nil)
	reply := httptest.NewRecorder()
	mux.ServeHTTP(reply, req)
	if reply.Code != http.StatusServiceUnavailable || strings.Contains(reply.Body.String(), `"check_runs"`) {
		t.Fatalf("HTTP %d %s, want unavailable while the exact subject lacks the current verdict", reply.Code, reply.Body)
	}
}

func TestCIWaitChecksTheExactRepositoryNameAtTheEdge(t *testing.T) {
	rig := newEdgeRig(t)
	rig.repositories.answer("PRIV", "acme/visible_repo")
	token := rig.personToken("ses_check_wait", "PRIV")
	const sha = "1234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.acme.visible_repo.pr.42.checks"
	publishCIWaitFixture(t, rig.harness.client, subject, "acme/visible.repo", 42, sha)
	reply := rig.call(t, http.MethodGet, token, "/v1/github/checks/wait?repo=acme%2Fvisible.repo&pr=42&sha="+sha+"&timeout=5s", "")
	if reply.Code != http.StatusForbidden {
		t.Errorf("repository absent from the caller's project: HTTP %d %s, want 403", reply.Code, reply.Body)
	}
	payload := publishCIWaitFixture(t, rig.harness.client, subject, "acme/visible_repo", 42, sha)
	reply = rig.call(t, http.MethodGet, token, "/v1/github/checks/wait?repo=acme%2Fvisible_repo&pr=42&sha="+sha+"&timeout=5s", "")
	if reply.Code != http.StatusOK || strings.TrimSpace(reply.Body.String()) != payload {
		t.Fatalf("repository in the caller's project: HTTP %d %s, want its settlement", reply.Code, reply.Body)
	}
}

func TestCIWaitReportsADeniedConsumerGrant(t *testing.T) {
	t.Parallel()
	server, adminURL, deniedURL, _, allowedURL := grantedHub(t)
	publisher := setupPublishTestClientOn(t, adminURL)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.example.repo.pr.42.checks"
	payload := publishCIWaitFixture(t, publisher, subject, "example/repo", 42, head)

	for _, tc := range []struct {
		name, url string
		status    int
		body      string
	}{
		{"listener grant", allowedURL, http.StatusOK, payload},
		{"Dispatch grant", deniedURL, http.StatusServiceUnavailable, `{"code":"check_wait_unavailable","error":"check subscription unavailable"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := bus.Connect([]string{tc.url}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			mux := http.NewServeMux()
			registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-test", logging.New("ci-wait-test"))
			request := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+head+"&timeout=2s", nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			if reply.Code != tc.status || strings.TrimSpace(reply.Body.String()) != tc.body {
				t.Errorf("HTTP %d %s, want %d %s", reply.Code, reply.Body, tc.status, tc.body)
			}
			if tc.status == http.StatusServiceUnavailable {
				testwait.Eventually(t, "NATS to deny creation of this consumer", func() bool {
					return strings.Contains(strings.Join(violations(server.Log()), "\n"), "$JS.API.CONSUMER.CREATE."+bus.Stream+".ci-wait-")
				})
			}
		})
	}
}

func TestCIWaitReportsShortWaitAdmissionRefusals(t *testing.T) {
	t.Parallel()
	const machine = "ci-wait-refusal"
	const head = "1234567890abcdef1234567890abcdef12345678"
	const consumer = bus.Stream + ".ci-wait-"
	for _, tc := range []struct {
		name, publishDeny, subscribeDeny, violation string
	}{
		{"INFO", "$JS.API.CONSUMER.INFO." + bus.Stream + ".*", "", "$JS.API.CONSUMER.INFO." + consumer},
		{"MSG.NEXT", "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".*", "", "$JS.API.CONSUMER.MSG.NEXT." + consumer},
		{"reply inbox", "", "_INBOX.*", `Permissions Violation for Subscription to "_INBOX.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			grant := testnats.ListenerGrant(t, machine)
			if tc.publishDeny != "" {
				grant.Publish.Deny = append(grant.Publish.Deny, tc.publishDeny)
			}
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
			admin := setupPublishTestClientOn(t, server.AdminURL)
			client, err := bus.Connect([]string{server.URL()}, heldClient(t, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			mux := http.NewServeMux()
			registerV1Routes(mux, &listenerDeps{client: client}, machine, logging.New(machine))
			request := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+head+"&timeout=5s", nil)
			var reply *httptest.ResponseRecorder
			if tc.subscribeDeny == "" {
				reply = httptest.NewRecorder()
				mux.ServeHTTP(reply, request)
				testwait.Eventually(t, "NATS to log the denied publish", func() bool {
					return strings.Contains(strings.Join(violations(server.Log()), "\n"), tc.violation)
				})
			} else {
				const subject = "notifications.github.example.repo.pr.42.checks"
				answer := startCIWaitForCredential(t, admin, mux, request, subject)
				grant.Subscribe.Deny = append(grant.Subscribe.Deny, tc.subscribeDeny)
				server.Regrant(t, testnats.GrantedUser{Public: public, Grant: grant})
				reply = testwait.Receive(t, "the response after revoking the pending pull's inbox", answer)
				testwait.Eventually(t, "the client to receive the subscription refusal", func() bool {
					err := client.Connection().LastError()
					return errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), tc.violation)
				})
			}
			if reply.Code != http.StatusServiceUnavailable || strings.TrimSpace(reply.Body.String()) != `{"code":"check_wait_unavailable","error":"check subscription unavailable"}` {
				t.Errorf("HTTP %d %s, want HTTP 503 for the denied %s", reply.Code, reply.Body, tc.name)
			}
		})
	}
}

func TestCIWaitOrdersSettlementsForOneSHA(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	for i, tc := range []struct {
		name         string
		observations []string
		want         int
		wantRuns     string
	}{
		{
			name: "generation orders equal check runs",
			observations: []string{
				`"generation":2,"check_runs":[{"name":"test","id":12,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"test","id":12,"conclusion":"failure"}]`,
			},
			want: 0,
		},
		{
			name: "check run IDs order recreated records",
			observations: []string{
				`"generation":1,"check_runs":[{"name":"test","id":13,"conclusion":"success"}]`,
				`"generation":2,"check_runs":[{"name":"test","id":12,"conclusion":"failure"}]`,
			},
			want: 0,
		},
		{
			name: "same generation and attempts keep the accepted snapshot",
			observations: []string{
				`"generation":2,"snapshot":"first","check_runs":[{"name":"test","id":12,"conclusion":"success"}]`,
				`"generation":2,"snapshot":"conflict","check_runs":[{"name":"test","id":12,"conclusion":"failure"}]`,
			},
			want: 0,
		},
		{
			name: "a sparse settlement cannot forget a held check run",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":20,"conclusion":"success"},{"name":"test","id":10,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"test","id":11,"conclusion":"success"}]`,
				`"generation":9,"check_runs":[{"name":"build","id":19,"conclusion":"failure"},{"name":"test","id":11,"conclusion":"success"}]`,
			},
			wantRuns: `[{"name":"build","id":20,"conclusion":"success"},{"name":"test","id":11,"conclusion":"success"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 42 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			var want string
			for j, observation := range tc.observations {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
				if j == tc.want {
					want = payload
				}
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			if reply.Code != http.StatusOK {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			if tc.wantRuns != "" {
				var result struct {
					CheckRuns json.RawMessage `json:"check_runs"`
				}
				if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil || string(result.CheckRuns) != tc.wantRuns {
					t.Errorf("settlement %s, want check runs %s", reply.Body, tc.wantRuns)
				}
			} else if strings.TrimSpace(reply.Body.String()) != want {
				t.Errorf("got %s, want %s", reply.Body, want)
			}
		})
	}
}

func TestCIWaitMergesRetainedCheckRuns(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const first = `"generation":8,"snapshot":"first","check_runs":[{"name":"build","id":20,"conclusion":"failure"},{"name":"test","id":10,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]},"passed":{"count":1,"checks":["test"]},"failing_checks":[{"name":"build","url":"https://example.com/build/20"}]`
	detail := func(name string, id int, conclusion, group string) string {
		return fmt.Sprintf(`{"name":%q,"id":%d,"status":"completed","conclusion":%q,"group":%q,"disposition":"current"}`, name, id, conclusion, group)
	}
	runReport := func(passed, failed int, superseded string, details ...string) string {
		report := fmt.Sprintf(`,"check_run_details":[%s],"run_counts":{"passed":%d,"failed":%d,"cancelled":0,"skipped":0,"running":0,"queued":0,"unresolved":0}`,
			strings.Join(details, ","), passed, failed)
		return report + `,"superseded_run_ids":` + superseded
	}
	firstRuns := runReport(1, 1, "[9]", detail("build", 20, "failure", "failed"), detail("test", 10, "success", "passed"))
	firstStatuses := map[string]string{"status": `,"statuses":[{"context":"review","state":"success","created_at":"2026-01-01T12:00:00Z"}]`}
	nextRuns := map[string]string{
		"omitted": runReport(1, 0, "[10]", detail("test", 11, "success", "passed")),
		"older":   runReport(2, 0, "[10]", detail("build", 19, "success", "passed"), detail("test", 11, "success", "passed")),
		"newer":   runReport(2, 0, "[10,20]", detail("build", 21, "success", "passed"), detail("test", 11, "success", "passed")),
		"status":  runReport(1, 1, "[10]", detail("build", 20, "failure", "failed"), detail("test", 11, "success", "passed")),
	}
	for i, tc := range []struct {
		name    string
		next    string
		buildID int
		failed  int
	}{
		{"omitted", `"generation":1,"snapshot":"sparse","check_runs":[{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":0,"checks":[]},"passed":{"count":1,"checks":["test"]}`, 20, 1},
		{"older", `"generation":9,"check_runs":[{"name":"build","id":19,"conclusion":"success"},{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":0,"checks":[]},"passed":{"count":2,"checks":["build","test"]}`, 20, 1},
		{"newer", `"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"success"},{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":0,"checks":[]},"passed":{"count":2,"checks":["build","test"]}`, 21, 0},
		{"status", `"generation":9,"check_runs":[{"name":"build","id":20,"conclusion":"failure"},{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]},"passed":{"count":1,"checks":["test"]},"failing_checks":[{"name":"build","url":"https://example.com/build/20"}]`, 20, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 62 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			for _, observation := range []string{first + firstRuns + firstStatuses[tc.name], tc.next + nextRuns[tc.name]} {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result struct {
				CheckRuns []struct {
					Name string
					ID   int
				} `json:"check_runs"`
				Failed struct {
					Count  int
					Checks []string
				}
				Passed         struct{ Count int }
				FailingChecks  []struct{ Name, URL string } `json:"failing_checks"`
				Merged         bool
				Generation     *uint64
				Snapshot       *string
				BaseSettlement *struct {
					Generation uint64
					Snapshot   string
				} `json:"base_settlement"`
			}
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			if len(result.CheckRuns) != 2 || result.CheckRuns[0].Name != "build" || result.CheckRuns[0].ID != tc.buildID ||
				result.CheckRuns[1].Name != "test" || result.CheckRuns[1].ID != 11 || result.Failed.Count != tc.failed ||
				len(result.Failed.Checks) != tc.failed || len(result.FailingChecks) != tc.failed || result.Passed.Count != 2-tc.failed {
				t.Fatalf("settlement %s, want build %d, test 11 and %d failures", reply.Body, tc.buildID, tc.failed)
			}
			if tc.failed != 0 && (result.Failed.Checks[0] != "build" || result.FailingChecks[0].Name != "build" || result.FailingChecks[0].URL != "https://example.com/build/20") {
				t.Fatalf("settlement %s, want the failing build and its URL", reply.Body)
			}
			switch tc.name {
			case "omitted":
				if !result.Merged || result.Generation != nil || result.Snapshot != nil ||
					result.BaseSettlement == nil || result.BaseSettlement.Generation != 1 || result.BaseSettlement.Snapshot != "sparse" {
					t.Errorf("merged settlement %s, want the sparse record version only as provenance", reply.Body)
				}
			case "newer":
				if result.Merged || result.BaseSettlement != nil || result.Generation == nil || *result.Generation != 1 {
					t.Errorf("unmerged settlement %s, want the original record version", reply.Body)
				}
			case "status":
				if !result.Merged {
					t.Errorf("settlement %s, want the held commit status merged into it", reply.Body)
				}
			}
			var runs struct {
				Details    json.RawMessage `json:"check_run_details"`
				Counts     json.RawMessage `json:"run_counts"`
				Superseded json.RawMessage `json:"superseded_run_ids"`
			}
			if err := json.Unmarshal(reply.Body.Bytes(), &runs); err != nil {
				t.Fatalf("settlement %s: %v", reply.Body, err)
			}
			if tc.name == "newer" {
				if got := fmt.Sprintf(`,"check_run_details":%s,"run_counts":%s,"superseded_run_ids":%s`, runs.Details, runs.Counts, runs.Superseded); got != nextRuns[tc.name] {
					t.Errorf("unmerged settlement %s, want its own runs %s", reply.Body, nextRuns[tc.name])
				}
			} else if runs.Details != nil || runs.Counts != nil || runs.Superseded != nil {
				t.Errorf("merged settlement %s, want no check_run_details, run_counts or superseded_run_ids", reply.Body)
			}
		})
	}
}

func TestCIWaitPreservesIndependentSettlementEvidence(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const oldTime = "2026-01-01T12:00:00Z"
	const newTime = "2026-01-01T12:00:01Z"
	for i, tc := range []struct {
		name          string
		observations  []string
		wantRunID     uint64
		wantLintID    uint64
		wantApps      []cistore.CheckRunRef
		wantConcluded []cistore.ConcludedRunRef
		wantStatuses  []cistore.StatusRef
	}{
		{
			name: "app-pinned run",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"failure"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":31,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":31,"app_id":1,"conclusion":"success"},{"name":"build","id":10,"app_id":2,"conclusion":"success"}]`,
			},
			wantRunID: 31,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 31, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "failure"},
			},
		},
		{
			name: "same App run retains metadata omitted by a legacy observation",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20}],"passed":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 20,
			wantApps:  []cistore.CheckRunRef{{Name: "build", ID: 20, AppID: 7, Conclusion: "success"}},
		},
		{
			name: "same App run keeps the preferred explicit conclusion",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20,"conclusion":"failure"}],"failed":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 20,
			wantApps:  []cistore.CheckRunRef{{Name: "build", ID: 20, AppID: 7, Conclusion: "failure"}},
		},
		{
			name: "same App run does not borrow a contradictory conclusion",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20}],"failed":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 20,
			wantApps:  []cistore.CheckRunRef{{Name: "build", ID: 20, AppID: 7}},
		},
		{
			name: "same App run takes a newer conclusion from a stale check set",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}]`,
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
				`"generation":4,"check_runs":[{"name":"build","id":20,"app_id":2,"conclusion":"failure"}]`,
				`"generation":2,"check_runs":[{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
			},
			wantRunID: 30,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 30, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "failure"},
			},
		},
		{
			name: "skipped rerun",
			observations: []string{
				`"generation":9,"check_runs":[{"name":"build","id":20,"conclusion":"failure"}],"failed":{"count":1,"checks":["build"]}`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "skipped rerun retaining a legacy failure group",
			observations: []string{
				`"generation":9,"check_runs":[{"name":"build","id":20}],"failed":{"count":1,"checks":["build"]}`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Group: "failed"}},
		},
		{
			name: "legacy observation of the skipped run keeps the prior verdict",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`,
				`"generation":4,"check_runs":[{"name":"build","id":21}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantApps:      []cistore.CheckRunRef{{Name: "build", ID: 21, Conclusion: "skipped"}},
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "explicit neutral result replaces the same skipped run",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`,
				`"generation":4,"check_runs":[{"name":"build","id":21,"conclusion":"neutral"}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 21,
		},
		{
			name: "a newer observation corrects the retained prior verdict",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20,"conclusion":"failure"}],"failed":{"count":1,"checks":["build"]}`,
				`"generation":2,"check_runs":[{"name":"build","id":20,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "reset keeps selected independent App verdict",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"lint","id":40,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"success"},{"name":"lint","id":40,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"lint","id":41,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"failure"},{"name":"lint","id":41,"conclusion":"success"}]`,
			},
			wantRunID:  30,
			wantLintID: 41,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 30, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "failure"},
				{Name: "lint", ID: 41, Conclusion: "success"},
			},
		},
		{
			name: "reset keeps selected prior verdict",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":20,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "later correction in the selected record survives a pre-reset replay",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":31,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":31,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"failure"}]`,
				`"generation":2,"check_runs":[{"name":"build","id":31,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":31,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"timed_out"}]`,
				`"generation":9,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
			},
			wantRunID: 31,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 31, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "timed_out"},
			},
		},
		{
			name: "newer status on a stale check attempt",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":20,"conclusion":"success"}],"statuses":[{"context":"policy","state":"success","created_at":"` + oldTime + `"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":19,"conclusion":"success"}],"statuses":[{"context":"policy","state":"failure","created_at":"` + newTime + `"}]`,
			},
			wantRunID:    20,
			wantStatuses: []cistore.StatusRef{{Context: "policy", State: "failure", CreatedAt: newTime}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 72 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			for _, observation := range tc.observations {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			wantIDs := []uint64{tc.wantRunID}
			if tc.wantLintID != 0 {
				wantIDs = append(wantIDs, tc.wantLintID)
			}
			var gotIDs []uint64
			for _, run := range result.CheckRuns {
				gotIDs = append(gotIDs, run.ID)
			}
			if !slices.Equal(gotIDs, wantIDs) {
				t.Fatalf("check run IDs %v, want %v", gotIDs, wantIDs)
			}
			if !slices.Equal(result.CheckRunsByApp, tc.wantApps) {
				t.Errorf("check runs by App %+v, want %+v", result.CheckRunsByApp, tc.wantApps)
			}
			if !slices.Equal(result.ConcludedRuns, tc.wantConcluded) {
				t.Errorf("concluded runs %+v, want %+v", result.ConcludedRuns, tc.wantConcluded)
			}
			if !slices.Equal(result.Statuses, tc.wantStatuses) {
				t.Errorf("statuses %+v, want %+v", result.Statuses, tc.wantStatuses)
			}
		})
	}
}

func TestCIWaitKeepsAppVerdictAcrossGenerationReset(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const first = `"generation":8,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":19,"app_id":6,"conclusion":"success"},{"name":"build","id":20,"app_id":7,"conclusion":"success"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"passed":{"count":2,"checks":["build","lint"]}`
	for i, tc := range []struct {
		name       string
		conclusion string
	}{
		{name: "explicit failure", conclusion: "failure"},
		{name: "failure group"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 90 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			var conclusionField string
			if tc.conclusion != "" {
				conclusionField = fmt.Sprintf(`,"conclusion":%q`, tc.conclusion)
			}
			next := fmt.Sprintf(`"generation":1,"check_runs":[{"name":"build","id":20,"app_id":7%s},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]},"passed":{"count":1,"checks":["lint"]}`, conclusionField)
			for _, observation := range []string{first, next, first} {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			build := cistore.CheckRunRef{Name: "build", ID: 20, AppID: 7, Conclusion: tc.conclusion}
			lint := cistore.CheckRunRef{Name: "lint", ID: 31, AppID: 8, Conclusion: "success"}
			if !slices.Equal(result.CheckRuns, []cistore.CheckRunRef{build, lint}) || !slices.Equal(result.Failed.Checks, []string{"build"}) {
				t.Fatalf("check runs %+v, failed %+v, want build failure and lint run 31", result.CheckRuns, result.Failed)
			}
			wantApps := []cistore.CheckRunRef{{Name: "build", ID: 19, AppID: 6, Conclusion: "success"}, build, lint}
			if !slices.Equal(result.CheckRunsByApp, wantApps) {
				t.Errorf("check runs by App %+v, want %+v", result.CheckRunsByApp, wantApps)
			}
		})
	}
}

func TestCIWaitUpdatesBorrowedConclusionAfterGenerationReset(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const skipped = `"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"skipped"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":19,"conclusion":"failure","group":"failed"}]`
	const neutral = `"generation":4,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"neutral"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]}`
	for i, tc := range []struct {
		name               string
		selectedConclusion string
		wantConclusion     string
		wantPrior          []cistore.ConcludedRunRef
	}{
		{name: "borrowed skip", wantConclusion: "neutral"},
		{
			name: "reported skip", selectedConclusion: `,"conclusion":"skipped"`, wantConclusion: "skipped",
			wantPrior: []cistore.ConcludedRunRef{{Name: "build", ID: 19, Conclusion: "failure", Group: "failed"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 92 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			selected := fmt.Sprintf(`"generation":1,"check_runs":[{"name":"build","id":20,"app_id":7%s},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]}`, tc.selectedConclusion)
			for _, observation := range []string{skipped, selected, neutral} {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			apps := result.CheckRunsByApp
			if len(apps) == 0 {
				apps = result.CheckRuns
			}
			wantApps := []cistore.CheckRunRef{
				{Name: "build", ID: 20, AppID: 7, Conclusion: tc.wantConclusion},
				{Name: "lint", ID: 31, AppID: 8, Conclusion: "success"},
			}
			if !slices.Equal(apps, wantApps) || !slices.Equal(result.ConcludedRuns, tc.wantPrior) {
				t.Errorf("App runs %+v and prior verdicts %+v, want %+v and %+v", apps, result.ConcludedRuns, wantApps, tc.wantPrior)
			}
		})
	}
}

func TestCIWaitIgnoresAnExactReplayAcrossGenerationReset(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const beforeReset = `"generation":8,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}]`
	const reset = `"generation":1,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"failure"},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]}`
	const rerun = `"generation":2,"check_runs":[{"name":"build","id":21,"app_id":9,"conclusion":"skipped"},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":20,"app_id":7,"conclusion":"failure"},{"name":"build","id":21,"app_id":9,"conclusion":"skipped"},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`
	for i, tc := range []struct {
		name         string
		observations []string
	}{
		{name: "accepted history", observations: []string{beforeReset, reset, rerun}},
		{name: "replayed success", observations: []string{beforeReset, reset, rerun, beforeReset}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 94 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			for _, observation := range tc.observations {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			wantApps := []cistore.CheckRunRef{
				{Name: "build", ID: 20, AppID: 7, Conclusion: "failure"},
				{Name: "build", ID: 21, AppID: 9, Conclusion: "skipped"},
				{Name: "lint", ID: 31, AppID: 8, Conclusion: "success"},
			}
			wantPrior := []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}}
			if !slices.Equal(result.CheckRunsByApp, wantApps) || !slices.Equal(result.ConcludedRuns, wantPrior) {
				t.Errorf("App runs %+v and prior verdicts %+v, want %+v and %+v", result.CheckRunsByApp, result.ConcludedRuns, wantApps, wantPrior)
			}
		})
	}
}

func TestCIWaitReportsDeliveryLossAndTimeoutToLegion(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "legion", Dir: "../../../daemon/cmd/legion"})
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(dir, "gh")
	ghCalled := filepath.Join(dir, "gh-called")
	if err := testexec.WriteFile(gh, []byte("#!/bin/sh\ntouch \"$WAIT_CI_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
			t.Errorf("wait invoked GitHub CLI or its marker could not be checked: %v", err)
		}
	})
	const head = "1234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.example.repo.pr.42.checks"
	type result struct {
		output []byte
		err    error
	}
	run := func(t *testing.T, address string, timeout time.Duration) <-chan result {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), binary, "gh", "wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", head, "--timeout", timeout.String())
		cmd.Env = append(os.Environ(), "ENVOY_URL="+address, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"LEGION_GH_PATH="+gh, "WAIT_CI_GH_CALLED="+ghCalled)
		done := make(chan result, 1)
		go func() {
			output, err := cmd.CombinedOutput()
			done <- result{output: output, err: err}
		}()
		return done
	}
	check := func(t *testing.T, answer result, code int, message string) {
		t.Helper()
		var exit *exec.ExitError
		if !errors.As(answer.err, &exit) || exit.ExitCode() != code || !strings.Contains(string(answer.output), message) {
			t.Fatalf("legion gh wait-ci ended with %v and output %q, want exit %d and %q", answer.err, answer.output, code, message)
		}
	}
	t.Run("current retained settlement", func(t *testing.T) {
		client := setupPublishTestClient(t)
		mux := http.NewServeMux()
		registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-live", logging.New("ci-wait-live"))
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)
		payload := publishCIWaitFixture(t, client, subject, "example/repo", 42, head)
		answer := testwait.Receive(t, "Legion's retained settlement", run(t, server.URL, 5*time.Second))
		if answer.err != nil || strings.TrimSpace(string(answer.output)) != payload {
			t.Fatalf("legion gh wait-ci ended with %v and output %q, want %s", answer.err, answer.output, payload)
		}
	})
	t.Run("loss while cleanup is held", func(t *testing.T) {
		url := testnats.URL(t)
		admin := setupPublishTestClientOn(t, url)
		hold := testnats.StartReplyHold(t, url)
		client, err := bus.Connect([]string{hold.URL()}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		const consumerPrefix = bus.Stream + ".ci-wait-"
		cleanup := hold.Hold("$JS.API.CONSUMER.DELETE." + consumerPrefix)
		mux := http.NewServeMux()
		registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-loss", logging.New("ci-wait-loss"))
		handlerDone := make(chan struct{})
		listenerDeadline := make(chan time.Time, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			timeout, err := time.ParseDuration(r.URL.Query().Get("timeout"))
			if err != nil {
				t.Errorf("parse the listener's wait timeout: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listenerDeadline <- time.Now().Add(timeout)
			mux.ServeHTTP(w, r)
		}))
		defer server.Close()
		defer hold.Release()

		const timeout = 3 * time.Second
		start := time.Now()
		answer := run(t, server.URL, timeout)
		consumer := testwait.Until(t, "the CLI's pending settlement pull", func() (string, bool) {
			select {
			case early := <-answer:
				t.Fatalf("legion gh wait-ci ended before the settlement pull: %v, %s", early.err, early.output)
			default:
			}
			return pendingCIWaitConsumer(t, admin, subject)
		})
		waitUntil := testwait.Receive(t, "the listener's wait deadline", listenerDeadline)
		loseDelivery := time.NewTimer(time.Until(waitUntil.Add(-600 * time.Millisecond)))
		defer loseDelivery.Stop()
		testwait.Receive(t, "the wait to approach its deadline", loseDelivery.C)
		if err := admin.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
			t.Fatalf("delete %q while its pull is pending: %v", consumer, err)
		}
		testwait.Receive(t, "the listener to start cleanup before the deadline", cleanup.Withheld())
		if elapsed := time.Since(start); elapsed >= timeout {
			t.Fatalf("delivery loss did not reach cleanup before the wait deadline: %v", elapsed)
		}
		check(t, testwait.Receive(t, "Legion's loss verdict", answer), 1, "HTTP 503")

		deadline := time.NewTimer(time.Until(waitUntil))
		defer deadline.Stop()
		testwait.Receive(t, "the listener's wait deadline to pass", deadline.C)
		select {
		case <-handlerDone:
			t.Fatal("cleanup did not stay held through the listener's wait deadline")
		default:
		}
		hold.Release()
		testwait.Receive(t, "the listener to finish cleanup", handlerDone)
	})
	t.Run("no settlement before the deadline", func(t *testing.T) {
		mux := http.NewServeMux()
		registerV1Routes(mux, &listenerDeps{client: setupPublishTestClient(t)}, "ci-wait-timeout", logging.New("ci-wait-timeout"))
		requestStarted := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(requestStarted)
			mux.ServeHTTP(w, r)
		}))
		defer server.Close()
		answer := run(t, server.URL, time.Second)
		testwait.Receive(t, "Legion to reach the listener before timing out", requestStarted)
		check(t, testwait.Receive(t, "Legion's deadline verdict", answer), 4, "timed out")
	})
}

func TestCIWaitDeletesConsumerAfterCreateReplyIsLost(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	admin := setupPublishTestClientOn(t, url)
	hold := testnats.StartReplyHold(t, url)
	client, err := bus.Connect([]string{hold.URL()}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	created := hold.Hold("$JS.API.CONSUMER.CREATE." + bus.Stream + ".ci-wait-")

	const head = "1234567890abcdef1234567890abcdef12345678"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+head+"&timeout=24h", nil)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-cleanup", logging.New("ci-wait-cleanup"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(httptest.NewRecorder(), request)
	}()
	testwait.Receive(t, "the server accepted CREATE and its reply was held", created.Withheld())

	var name string
	for consumer := range admin.JS().ConsumerNames(bus.Stream) {
		if strings.HasPrefix(consumer, "ci-wait-") {
			name = consumer
		}
	}
	if name == "" {
		t.Fatal("the held reply did not establish that a CI wait consumer exists")
	}
	info, err := admin.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the created consumer: %v", err)
	}
	if got := info.Config.InactiveThreshold; got <= 0 || got > time.Minute {
		t.Errorf("inactivity threshold = %s for a 24h wait, want a positive bound at most one minute", got)
	}
	cancel()
	testwait.Receive(t, "the handler to return after cancellation and cleanup", done)
	if _, err := admin.JS().ConsumerInfo(bus.Stream, name); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Errorf("consumer %q after the handler returned: %v, want it deleted", name, err)
	}
}

func TestCIWaitReportsCredentialExpiryWhenDeleteGetsNoReply(t *testing.T) {
	t.Parallel()
	const machine = "ci-wait-expiry"
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, machine)
	deletePrefix := "$JS.API.CONSUMER.DELETE." + bus.Stream + "."
	grant.Publish.Deny = append(grant.Publish.Deny, deletePrefix+"*")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	setupPublishTestClientOn(t, server.AdminURL)
	client, err := bus.Connect([]string{server.URL()}, heldClient(t, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, machine, logging.New(machine))
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := withBrokerTokenExpires(r.Context(), time.Now().Add(2*time.Second))
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(httpServer.Close)
	const head = "1234567890abcdef1234567890abcdef12345678"
	response, err := (&http.Client{Timeout: 8 * time.Second}).Get(httpServer.URL + "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha=" + head + "&timeout=6s")
	if err != nil {
		t.Errorf("expiry response: %v, want HTTP 401", err)
	} else {
		defer response.Body.Close()
		body, readErr := io.ReadAll(response.Body)
		if readErr != nil || response.StatusCode != http.StatusUnauthorized ||
			!strings.Contains(string(body), `"code":"credential_expired"`) ||
			!strings.Contains(string(body), "Envoy credentials expired while waiting") {
			t.Errorf("expiry response: HTTP %d %s (%v), want HTTP 401 and the expiry diagnostic", response.StatusCode, body, readErr)
		}
	}
	testwait.Eventually(t, "NATS to deny deletion of the wait's consumer", func() bool {
		return strings.Contains(strings.Join(violations(server.Log()), "\n"), deletePrefix+"ci-wait-")
	})
}

func TestCIWaitStopsAtDirectCredentialExpiry(t *testing.T) {
	t.Parallel()
	const path = "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha=1234567890abcdef1234567890abcdef12345678&timeout=5s"
	for _, kind := range []string{credentialOIDC, credentialGoogle} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			logger := logging.New("ci-wait-direct-expiry")
			mux := http.NewServeMux()
			registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-direct-expiry", logger)
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "wait-expiry-key")
			verifier := oidc.NewLazyVerifier(issuer.URL(), listenerTestAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
			if err := verifier.Discover(testwait.Context(t)); err != nil {
				t.Fatalf("discover the token issuer: %v", err)
			}
			claims := issuer.Claims(listenerTestSubject, listenerTestAudience)
			auth := listenerAPIAuth{logger: logger}
			if kind == credentialGoogle {
				auth.google = &googleIdentities{verifier: verifier, accounts: []string{listenerGoogleAccount}}
				claims["email"], claims["email_verified"] = listenerGoogleAccount, true
			} else {
				auth.verifier = verifier
			}
			claims["exp"] = time.Now().Add(3 * time.Second).Unix()
			request := bearerRequest(path, "Bearer "+issuer.Mint(t, key, claims))
			reply := httptest.NewRecorder()
			apiAuth(auth, mux).ServeHTTP(reply, request)
			if reply.Code != http.StatusUnauthorized || !strings.Contains(reply.Body.String(), `"code":"credential_expired"`) {
				t.Fatalf("HTTP %d %s, want HTTP 401 with credential_expired after an admitted %s token expires", reply.Code, reply.Body, kind)
			}
		})
	}
}

func TestCIWaitRefusesARealBrokerTokenRevokedWhileWaiting(t *testing.T) {
	t.Parallel()
	broker := ciphertest.NewRig(t)
	key := ciphertest.NewSigningKey(t)
	form := ciphertest.PodExchangeForm(broker.MintSubjectToken(t, ciphertest.ExchangeAccount, "ci-wait-revocation"), "")
	token := ciphertest.TokenForm(t, broker.URL, key, form)
	if token.Status != http.StatusOK || token.AccessToken == "" {
		t.Fatalf("the real broker issued HTTP %d %s, want an access token", token.Status, token.Body)
	}
	rig, _ := delegationListener(t, broker, key)
	const repo, pr, subject = "example/repo", 42, "notifications.github.example.repo.pr.42.checks"
	request := brokerTokenRequest(t, rig.caller, http.MethodGet, ciWaitGrantPath(repo, pr), token.AccessToken, "")
	answer := startCIWaitForCredential(t, rig.deps.client, rig.handler, request, subject)

	revoke := url.Values{"token": {token.AccessToken}, "client_id": {oauthwire.ExchangeClientID}}
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, broker.URL+"/v1/oauth/revoke", strings.NewReader(revoke.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+broker.UIToken)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("revoke the admitted token: %v", err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || readErr != nil {
		t.Fatalf("revoke: HTTP %d %s (%v), want 200", response.StatusCode, body, readErr)
	}
	var grant ciphertoken.Introspection
	if err := json.Unmarshal(broker.RawIntrospect(t, token.AccessToken), &grant); err != nil || grant.Active {
		t.Fatalf("introspection after revocation has active=%t (%v), want inactive", grant.Active, err)
	}

	publishCIWaitFixture(t, rig.deps.client, subject, repo, pr, ciWaitGrantSHA)
	reply := testwait.Receive(t, "wait response after revocation and settlement publication", answer)
	if reply.Code != http.StatusUnauthorized || strings.Contains(reply.Body.String(), `"check_runs"`) {
		t.Fatalf("the revoked token received HTTP %d %s, want 401 without a settlement", reply.Code, reply.Body)
	}
}

func TestCIWaitRechecksTheBrokerGrantBeforeReleasingASettlement(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	rig.repositories.answer("PRIV", "acme/private_repo")
	for i, tc := range []struct {
		name   string
		change func(*ciphertoken.Introspection)
		want   int
	}{
		{"unchanged grant", nil, http.StatusOK},
		{"revoked token", func(grant *ciphertoken.Introspection) { *grant = ciphertoken.Introspection{} }, http.StatusUnauthorized},
		{"held membership", func(grant *ciphertoken.Introspection) { grant.Held = true }, http.StatusUnauthorized},
		{"changed projects", func(grant *ciphertoken.Introspection) { grant.Projects = []string{"OTHER", "PRIV"} }, http.StatusUnauthorized},
		{"changed proof key", func(grant *ciphertoken.Introspection) { grant.Thumbprint += "-changed" }, http.StatusUnauthorized},
		{"a path stored during the wait", func(grant *ciphertoken.Introspection) { grant.StoredPath = "legacy" }, http.StatusOK},
		{"a later check of the same projects", func(grant *ciphertoken.Introspection) { grant.ProjectsCheckedAt += 31_000 }, http.StatusOK},
		{"unavailable broker", nil, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_ci_wait_grant_%d", i)
			token := "token-" + session
			grant := sessionAnswer(session, "outside@example.com", rig.caller.JKT())
			grant.Projects = []string{"PRIV"}
			grant.StoredPath, grant.IssuedProjects, grant.ProjectsCheckedAt = "none", grant.Projects, time.Now().UnixMilli()
			grant.ExpiresAt = time.Now().Add(time.Minute).Unix()
			rig.broker.Says(token, grant)
			const repo = "acme/private_repo"
			pr := 42 + i
			subject := fmt.Sprintf("notifications.github.acme.private_repo.pr.%d.checks", pr)
			request := brokerTokenRequest(t, rig.caller, http.MethodGet, ciWaitGrantPath(repo, pr), token, "")
			client := rig.harness.client
			answer := startCIWaitForCredential(t, client, rig.handler, request, subject)

			if tc.change != nil {
				tc.change(&grant)
				rig.broker.Says(token, grant)
			}
			if tc.want == http.StatusServiceUnavailable {
				rig.broker.Answers(token, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
			}
			payload := publishCIWaitFixture(t, client, subject, repo, pr, ciWaitGrantSHA)
			reply := testwait.Receive(t, "response after settlement publication", answer)
			if reply.Code != tc.want {
				t.Fatalf("HTTP %d %s, want %d after %s", reply.Code, reply.Body, tc.want, tc.name)
			}
			if tc.want == http.StatusOK && strings.TrimSpace(reply.Body.String()) != payload {
				t.Fatalf("%s: received %s, want %s", tc.name, reply.Body, payload)
			}
			if tc.want != http.StatusOK && strings.Contains(reply.Body.String(), `"check_runs"`) {
				t.Fatalf("the refused request received settlement data: %s", reply.Body)
			}
		})
	}
}

func TestCIWaitRechecksTheAttemptAfterBrokerRefresh(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const repo, pr, subject = "acme/private_repo", 42, "notifications.github.acme.private_repo.pr.42.checks"
	rig.repositories.answer("PRIV", repo)
	const token = "wait-token"
	grant := sessionAnswer("ses_ci_wait_refresh", "outside@example.com", rig.caller.JKT())
	grant.Projects = []string{"PRIV"}
	grant.ExpiresAt = time.Now().Add(time.Minute).Unix()
	rig.broker.Says(token, grant)
	client := rig.harness.client
	request := brokerTokenRequest(t, rig.caller, http.MethodGet, ciWaitGrantPath(repo, pr), token, "")
	answer := startCIWaitForCredential(t, client, rig.handler, request, subject)
	refreshing := make(chan struct{}, 1)
	release, cancelRelease := context.WithCancel(t.Context())
	defer cancelRelease()
	rig.broker.Answers(token, func(w http.ResponseWriter) {
		select {
		case refreshing <- struct{}{}:
		default:
		}
		<-release.Done()
		_ = json.NewEncoder(w).Encode(grant)
	})
	publishCIWaitFixture(t, client, subject, repo, pr, ciWaitGrantSHA)
	testwait.Receive(t, "the listener to revalidate the first settlement's authorization", refreshing)

	records, err := bus.EnsureKeyValue(t.Context(), client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: nats.FileStorage, TTL: bus.CIStateBucketMaxAge,
	})
	if err != nil {
		t.Fatal(err)
	}
	replacement := cistore.State{
		Owner: "acme", Repo: "private_repo", Number: "42", SHA: ciWaitGrantSHA, Generation: 2,
		SettledEmitted: true, EmittedCount: 2,
		Checks: map[string]cistore.Check{"test": {Name: "test", Status: "completed", Conclusion: "failure", CheckRunID: 13}},
	}
	data, err := json.Marshal(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := records.Put(cistore.Key(replacement.Owner, replacement.Repo, replacement.Number, replacement.SHA), data); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(cistore.SummaryOf(replacement))
	if err != nil {
		t.Fatal(err)
	}
	publish(t, client, newEnvelope("github", subject, string(payload)))
	cancelRelease()

	reply := testwait.Receive(t, "the response after the newer attempt settled", answer)
	var summary cistore.Summary
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &summary) != nil ||
		len(summary.CheckRuns) != 1 || summary.CheckRuns[0].ID != 13 || summary.CheckRuns[0].Conclusion != "failure" {
		t.Fatalf("HTTP %d %s, want failure from check run 13", reply.Code, reply.Body)
	}
}

func TestCIWaitDrainsHTTPWhenAnAccountReadStalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		edge      bool
		inCleanup bool
	}{
		{name: "broker with cleanup held", inCleanup: true},
		{name: "broker during refresh"},
		{name: "edge with cleanup held", edge: true, inCleanup: true},
		{name: "edge during refresh", edge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			natsURL := testnats.URL(t)
			admin := setupPublishTestClientOn(t, natsURL)
			hold := testnats.StartReplyHold(t, natsURL)
			client, err := bus.Connect([]string{hold.URL()}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			var cleanup *testnats.HeldReplies
			if tc.inCleanup {
				cleanup = hold.Hold("$JS.API.CONSUMER.DELETE." + bus.Stream + ".ci-wait-")
			}

			account := &stalledCIWaitAccount{reading: make(chan struct{}, 1), release: make(chan struct{})}
			shutdown, cancelShutdown := context.WithCancel(context.Background())
			defer cancelShutdown()
			var logs logtest.Buffer
			logger := logging.NewWithWriter("ci-wait-account-shutdown", &logs)
			deps := &listenerDeps{client: client, checkWaitShutdown: shutdown}
			broker := ciphertokentest.NewStubBroker(t)
			caller := ciphertokentest.NewCaller(t)
			grant := sessionAnswer("ses_wait_shutdown", "caller@example.com", caller.JKT())
			grant.ExpiresAt = time.Now().Add(time.Minute).Unix()
			const repo, pr, subject = "example/repo", 42, "notifications.github.example.repo.pr.42.checks"
			auth := listenerAPIAuth{logger: logger}
			if tc.edge {
				auth.edgeProjects = []string{"PRIV"}
				grant.Projects = auth.edgeProjects
				repos := newRepositoryStandIn(t, auth.edgeProjects, map[string][]string{"PRIV": {repo}})
				deps.repositories = newEdgeRepositories(repos.server.URL, account, auth.edgeProjects, newEdgeWithheldCounter(metrics.New()), logger)
			}
			broker.Says("wait-token", grant)
			auth.brokers = listenerBrokerTokensOver(t, broker.Server.URL, &spentProofsInMemory{}, func(opts *ciphertoken.Options) {
				if !tc.edge {
					opts.Account = account
				}
			})
			mux := http.NewServeMux()
			registerV1Routes(mux, deps, "ci-wait-account-shutdown", logger)
			server := httptest.NewServer(apiAuth(auth, mux))
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(account.release) })

			path := fmt.Sprintf("/v1/github/checks/wait?repo=%s&pr=%d&sha=%s&timeout=1m", repo, pr, ciWaitGrantSHA)
			signed := brokerTokenRequest(t, caller, http.MethodGet, path, "wait-token", "")
			request, err := http.NewRequestWithContext(signed.Context(), http.MethodGet, server.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Host, request.Header = signed.Host, signed.Header
			type response struct {
				code int
				body string
				err  error
			}
			answer := make(chan response, 1)
			go func() {
				reply, err := server.Client().Do(request)
				if err != nil {
					answer <- response{err: err}
					return
				}
				defer reply.Body.Close()
				body, err := io.ReadAll(reply.Body)
				answer <- response{code: reply.StatusCode, body: string(body), err: err}
			}()
			testwait.Eventually(t, "the admitted request to have a pending pull", func() bool {
				select {
				case reply := <-answer:
					t.Fatalf("the request ended before settlement: %+v", reply)
				default:
				}
				for info := range admin.JS().ConsumersInfo(bus.Stream, nats.Context(request.Context())) {
					if info.Config.FilterSubject == subject && info.NumWaiting > 0 {
						return true
					}
				}
				return false
			})
			account.stall.Store(true)
			publishCIWaitFixture(t, admin, subject, repo, pr, ciWaitGrantSHA)
			testwait.Receive(t, "the authorization refresh to enter the stalled account read", account.reading)

			start := time.Now()
			stopListener(logger, listenerParts{
				server: server.Config, client: client, stopCIWaits: cancelShutdown,
				lane: roleLane{forwards: newRoleForwarder(listenerDeliveryHandlerConfig{})},
			}, listenerLoops{receiver: &durableReceiver{}})
			if strings.Contains(logs.String(), "http shutdown error") {
				t.Fatalf("the listener exhausted its HTTP grace after %v:\n%s", time.Since(start), logs.String())
			}
			if tc.inCleanup {
				testwait.Receive(t, "the listener to delete the consumer during shutdown", cleanup.Withheld())
			}
			reply := testwait.Receive(t, "the check wait to return after shutdown", answer)
			if reply.err != nil || reply.code != http.StatusServiceUnavailable || strings.TrimSpace(reply.body) != `{"code":"listener_stopping","error":"check subscription unavailable"}` {
				t.Fatalf("the canceled wait answered %+v, want 503 without settlement bytes", reply)
			}
		})
	}
}

type stalledCIWaitAccount struct {
	stall   atomic.Bool
	reading chan struct{}
	release chan struct{}
}

func (a *stalledCIWaitAccount) Read() (string, error) {
	if a.stall.Load() {
		select {
		case a.reading <- struct{}{}:
		default:
		}
		<-a.release
	}
	return "listener-account-token", nil
}

func TestCIWaitAnswersAValidatedSettlementWhileItsConsumerDeleteIsHeld(t *testing.T) {
	t.Parallel()
	deleting := make(chan struct{}, 1)
	release := make(chan struct{})
	var released atomic.Bool
	releaseDelete := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	defer releaseDelete()
	payload, waitUntil, answers, handled := startCIWaitWithHeldDelete(t, func() {
		select {
		case deleting <- struct{}{}:
		default:
		}
		<-release
	}, func(context.Context) (bool, error) { return true, nil })
	testwait.Receive(t, "the listener to begin deleting the consumer of the validated wait", deleting)
	deadline := time.NewTimer(time.Until(waitUntil))
	defer deadline.Stop()
	testwait.Receive(t, "the wait's deadline to pass while its consumer delete is held", deadline.C)
	const answerComes = 5 * time.Second
	reply, answered := testwait.Within(answers, answerComes)
	if !answered {
		t.Fatalf("the wait's deadline passed with its consumer delete held and the validated settlement unanswered %s later, want HTTP 200 with the whole settlement before the delete", answerComes)
	}
	if reply.err != nil || reply.code != http.StatusOK || reply.body != payload {
		t.Fatalf("the validated settlement answered HTTP %d %q (%v) while its consumer delete was held, want HTTP 200 with the settlement %s", reply.code, reply.body, reply.err, payload)
	}
	releaseDelete()
	testwait.Receive(t, "the handler to end once its consumer delete is released", handled)
}

func TestCIWaitAnswersASettlementValidatedAsItsDeadlinePassed(t *testing.T) {
	t.Parallel()
	payload, _, answers, _ := startCIWaitWithHeldDelete(t, nil, func(ctx context.Context) (bool, error) {
		<-ctx.Done()
		return true, nil
	})
	reply := testwait.Receive(t, "the answer to the settlement validated as its wait's deadline passed", answers)
	if reply.err != nil || reply.code != http.StatusOK || reply.body != payload {
		t.Fatalf("a settlement validated as its wait's deadline passed answered HTTP %d %q (%v), want HTTP 200 with the settlement %s", reply.code, reply.body, reply.err, payload)
	}
}

type ciWaitHeldReply struct {
	code int
	body string
	err  error
}

func startCIWaitWithHeldDelete(t *testing.T, held func(), current func(context.Context) (bool, error)) (string, time.Time, <-chan ciWaitHeldReply, <-chan struct{}) {
	t.Helper()
	client := setupPublishTestClient(t)
	const repo, pr, subject = "example/repo", 42, "notifications.github.example.repo.pr.42.checks"
	payload := publishCIWaitFixture(t, client, subject, repo, pr, ciWaitGrantSHA)
	handler := checkWaitHandler(&listenerDeps{client: client}, logging.New("ci-wait-held-delete"),
		func(ctx context.Context, _ listenerwire.CheckWait, _ string, _ *checkWaitResult) (bool, error) {
			return current(ctx)
		})
	handled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handled)
		if held != nil {
			r = r.WithContext(context.WithValue(r.Context(), checkWaitDeleteHold{}, held))
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	waitUntil := time.Now().Add(5 * time.Second)
	query := url.Values{"repo": {repo}, "pr": {fmt.Sprint(pr)}, "sha": {ciWaitGrantSHA}, "timeout": {"1m"}, "deadline": {waitUntil.Format(time.RFC3339Nano)}}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+listenerwire.CheckWaitPath+"?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	answers := make(chan ciWaitHeldReply, 1)
	go func() {
		response, err := server.Client().Do(request)
		if err != nil {
			answers <- ciWaitHeldReply{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answers <- ciWaitHeldReply{code: response.StatusCode, body: string(body), err: err}
	}()
	return payload, waitUntil, answers, handled
}

const ciWaitGrantSHA = "1234567890abcdef1234567890abcdef12345678"

func ciWaitGrantPath(repo string, pr int) string {
	return fmt.Sprintf("/v1/github/checks/wait?repo=%s&pr=%d&sha=%s&timeout=10s", repo, pr, ciWaitGrantSHA)
}

func ciWaitReplayHandler(client *bus.Client) http.Handler {
	return checkWaitHandler(&listenerDeps{client: client}, logging.New("ci-wait-replay"),
		func(context.Context, listenerwire.CheckWait, string, *checkWaitResult) (bool, error) {
			return true, nil
		})
}

func publishCIWaitFixture(t *testing.T, client *bus.Client, subject, repo string, pr int, sha string) string {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	state := cistore.State{
		Owner: owner, Repo: name, Number: fmt.Sprint(pr), SHA: sha, Generation: 1,
		SettledEmitted: true, EmittedCount: 1,
		Checks: map[string]cistore.Check{"test": {Name: "test", Status: "completed", Conclusion: "success", CheckRunID: 12}},
	}
	records, err := bus.EnsureKeyValue(t.Context(), client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: nats.FileStorage, TTL: bus.CIStateBucketMaxAge,
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := records.Put(cistore.Key(owner, name, state.Number, sha), data); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(cistore.SummaryOf(state))
	if err != nil {
		t.Fatal(err)
	}
	publish(t, client, newEnvelope("github", subject, string(payload)))
	return string(payload)
}

func startCIWaitForCredential(t *testing.T, client *bus.Client, handler http.Handler, request *http.Request, subject string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		answer <- reply
	}()
	testwait.Eventually(t, "the admitted request has a pending pull for the settlement", func() bool {
		select {
		case reply := <-answer:
			t.Fatalf("wait returned before publication: HTTP %d %s", reply.Code, reply.Body)
		default:
		}
		_, waiting := pendingCIWaitConsumer(t, client, subject)
		return waiting
	})
	return answer
}

func pendingCIWaitConsumer(t *testing.T, client *bus.Client, subject string) (string, bool) {
	t.Helper()
	for info := range client.JS().ConsumersInfo(bus.Stream, nats.Context(testwait.Context(t))) {
		if info.Config.FilterSubject == subject && strings.HasPrefix(info.Name, "ci-wait-") && info.NumWaiting > 0 {
			return info.Name, true
		}
	}
	return "", false
}
