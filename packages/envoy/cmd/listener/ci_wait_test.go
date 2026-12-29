package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIWaitMatchesStoredHeadAndNeverReportsAnAbsentHead(t *testing.T) {
	client := setupPublishTestClient(t)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-test", logging.New("ci-wait-test"))

	const head = "1234567890abcdef1234567890abcdef12345678"
	const other = "a234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.example.repo.pr.42.checks"
	payload := func(sha string) string {
		return fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"42","sha":%q,"check_runs":[{"name":"test","id":12,"conclusion":"success"}]}`, sha)
	}
	publish(t, client, newEnvelope("github", subject, payload(head)))

	for _, test := range []struct {
		name    string
		sha     string
		timeout string
		want    int
	}{
		{"stored result", head, "3s", http.StatusOK},
		{"unrelated stored result", other, "25ms", http.StatusRequestTimeout},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+test.sha+"&timeout="+test.timeout, nil)
			mux.ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf("HTTP %d %s, want %d", recorder.Code, recorder.Body, test.want)
			}
			if test.want == http.StatusOK && strings.TrimSpace(recorder.Body.String()) != payload(test.sha) {
				t.Fatalf("got %s, want %s", recorder.Body, payload(test.sha))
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
		publish(t, client, newEnvelope("github", subject, payload(other)))
		recorder := testwait.Receive(t, "live settlement", answer)
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != payload(other) {
			t.Fatalf("live settlement returned HTTP %d %s, want %s", recorder.Code, recorder.Body, payload(other))
		}
	})
	t.Run("stored target before a late unrelated settlement", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha="+head+"&timeout=2s", nil)
		mux.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != payload(head) {
			t.Fatalf("stored target returned HTTP %d %s, want %s", recorder.Code, recorder.Body, payload(head))
		}
	})
}

func TestCIWaitChecksTheExactRepositoryNameAtTheEdge(t *testing.T) {
	rig := newEdgeRig(t)
	rig.repositories.answer("PRIV", "acme/visible_repo")
	token := rig.personToken("ses_check_wait", "PRIV")
	const sha = "1234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.acme.visible_repo.pr.42.checks"
	payload := func(repo string) string {
		return fmt.Sprintf(`{"kind":"checks","repo":%q,"number":"42","sha":%q,"check_runs":[{"name":"test","id":12,"conclusion":"success"}]}`, repo, sha)
	}
	publish(t, rig.harness.client, newEnvelope("github", subject, payload("acme/visible.repo")))
	reply := rig.call(t, http.MethodGet, token, "/v1/github/checks/wait?repo=acme%2Fvisible.repo&pr=42&sha="+sha+"&timeout=5s", "")
	if reply.Code != http.StatusForbidden {
		t.Errorf("repository absent from the caller's project: HTTP %d %s, want 403", reply.Code, reply.Body)
	}
	publish(t, rig.harness.client, newEnvelope("github", subject, payload("acme/visible_repo")))
	reply = rig.call(t, http.MethodGet, token, "/v1/github/checks/wait?repo=acme%2Fvisible_repo&pr=42&sha="+sha+"&timeout=5s", "")
	if reply.Code != http.StatusOK || strings.TrimSpace(reply.Body.String()) != payload("acme/visible_repo") {
		t.Fatalf("repository in the caller's project: HTTP %d %s, want its settlement", reply.Code, reply.Body)
	}
}

func TestCIWaitReportsADeniedConsumerGrant(t *testing.T) {
	t.Parallel()
	server, adminURL, deniedURL, allowedURL := grantedHub(t)
	publisher := setupPublishTestClientOn(t, adminURL)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const subject = "notifications.github.example.repo.pr.42.checks"
	const payload = `{"kind":"checks","repo":"example/repo","number":"42","sha":"` + head + `","check_runs":[{"name":"test","id":12,"conclusion":"success"}]}`
	publish(t, publisher, newEnvelope("github", subject, payload))

	for _, tc := range []struct {
		name, url string
		status    int
		body      string
	}{
		{"listener grant", allowedURL, http.StatusOK, payload},
		{"Dispatch grant", deniedURL, http.StatusServiceUnavailable, `{"error":"check subscription unavailable"}`},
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

func TestCIWaitOrdersSettlementsForOneSHA(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "ci-wait-test", logging.New("ci-wait-test"))
	const head = "1234567890abcdef1234567890abcdef12345678"
	for i, tc := range []struct {
		name         string
		observations []string
		want         int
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
			want: 1,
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
			if reply.Code != http.StatusOK || strings.TrimSpace(reply.Body.String()) != want {
				t.Errorf("HTTP %d %s, want %s", reply.Code, reply.Body, want)
			}
		})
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
