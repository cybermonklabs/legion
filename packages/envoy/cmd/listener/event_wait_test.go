package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

func TestEventWaitReturnsTheFirstMatchStoredSinceItsStart(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := eventWaitMux(client)
	const subject = "notifications.github.example.repo.pr.42.comment"
	_, before := publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","key":"k1","order":"before since"}`)
	since := before.Add(time.Millisecond)
	testwait.Eventually(t, "the clock to pass the wait's start", func() bool { return time.Now().After(since) })
	unrelated, _ := publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","key":"k2"}`)
	first, _ := publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","key":"k1","order":"after since"}`)
	publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","key":"k1","order":"later"}`)

	for _, test := range []struct {
		name  string
		match string
		want  string
	}{
		{"the first match after since, not the earlier one or the unrelated one", "key=k1", first},
		{"the unrelated event under its own field", "key=k2", unrelated},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := serveEventWait(mux, eventWaitPath(subject, since, "5s", "match", test.match))
			if reply.Code != http.StatusOK || strings.TrimSpace(reply.Body.String()) != test.want {
				t.Fatalf("HTTP %d %s, want %s", reply.Code, reply.Body, test.want)
			}
			if reply.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control %q, want no-store", reply.Header().Get("Cache-Control"))
			}
		})
	}
	t.Run("no event", func(t *testing.T) {
		reply := serveEventWait(mux, eventWaitPath(subject, since, "300ms", "match", "key=k3"))
		if reply.Code != http.StatusRequestTimeout || !strings.Contains(reply.Body.String(), "no matching event before the deadline") {
			t.Fatalf("HTTP %d %s, want 408 with no matching event", reply.Code, reply.Body)
		}
	})
	t.Run("an event after the deadline", func(t *testing.T) {
		start := time.Now()
		reply := serveEventWait(mux, eventWaitPath(subject, start, "300ms", "match", "key=late"))
		if reply.Code != http.StatusRequestTimeout {
			t.Fatalf("HTTP %d %s, want 408 before the late event", reply.Code, reply.Body)
		}
		late, _ := publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","key":"late"}`)
		reply = serveEventWait(mux, eventWaitPath(subject, start, "5s", "match", "key=late"))
		if reply.Code != http.StatusOK || strings.TrimSpace(reply.Body.String()) != late {
			t.Fatalf("a wait after the late event: HTTP %d %s, want %s", reply.Code, reply.Body, late)
		}
	})
	t.Run("a live event", func(t *testing.T) {
		answer := startEventWait(t, client, mux, subject, eventWaitPath(subject, time.Now(), "5s", "match", "key=live", "contains", "body=needle"))
		publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","key":"live","body":"no pin"}`)
		live, _ := publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","key":"live","body":"a needle inside"}`)
		reply := testwait.Receive(t, "the live event", answer)
		if reply.Code != http.StatusOK || strings.TrimSpace(reply.Body.String()) != live {
			t.Fatalf("HTTP %d %s, want %s", reply.Code, reply.Body, live)
		}
	})
}

func TestEventWaitReadsANamedOnlyKindOnlyWhenTheSubjectNamesIt(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := eventWaitMux(client)
	since := time.Now()
	const subject = "notifications.github.example.repo.ci.check_run.completed"
	want, _ := publishEventWaitFixture(t, client, subject, `{"repository":{"full_name":"example/repo"},"check_run":{"id":7,"conclusion":"success"}}`)
	for _, test := range []struct {
		pattern string
		status  int
	}{
		{"notifications.github.example.repo.>", http.StatusRequestTimeout},
		{"notifications.github.example.repo.*.check_run.completed", http.StatusRequestTimeout},
		{"notifications.github.example.repo.ci.>", http.StatusOK},
		{subject, http.StatusOK},
	} {
		t.Run(test.pattern, func(t *testing.T) {
			reply := serveEventWait(mux, eventWaitPath(test.pattern, since, "500ms", "match", "check_run.id=7"))
			if reply.Code != test.status || (test.status == http.StatusOK && strings.TrimSpace(reply.Body.String()) != want) {
				t.Fatalf("HTTP %d %s, want %d", reply.Code, reply.Body, test.status)
			}
		})
	}
}

func TestEventWaitRefusesWhatNoWaitCanAnswer(t *testing.T) {
	t.Parallel()
	mux := eventWaitMux(setupPublishTestClient(t))
	const subject = "notifications.github.example.repo.pr.42.comment"
	now := time.Now()
	for _, test := range []struct {
		name string
		path string
	}{
		{"no since", "/v1/github/events/wait?subject=" + subject + "&timeout=1s"},
		{"a subject outside GitHub's lane", eventWaitPath("notifications.dispatch.infra.issue", now, "1s")},
		{"a wildcard inside a token", eventWaitPath("notifications.github.example.re*.pr", now, "1s")},
		{"since older than a day", eventWaitPath(subject, now.Add(-25*time.Hour), "1s")},
		{"a match with no equals sign", eventWaitPath(subject, now, "1s", "match", "key")},
		{"a timeout beyond a day", eventWaitPath(subject, now, "25h")},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := serveEventWait(mux, test.path)
			if reply.Code != http.StatusBadRequest || !strings.Contains(reply.Body.String(), `"error"`) {
				t.Fatalf("HTTP %d %s, want 400 with an error", reply.Code, reply.Body)
			}
		})
	}
}

func TestEventWaitHoldsAnEdgeCallerToItsRepositories(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	rig.repositories.answer("PRIV", "acme/private_repo")
	token := rig.personToken("ses_event_wait", "PRIV")
	since := time.Now()
	const own = "notifications.github.acme.private_repo.pr.42.comment"
	want, _ := publishEventWaitFixture(t, rig.harness.client, own, `{"repo":"acme/private_repo","key":"k1"}`)
	publishEventWaitFixture(t, rig.harness.client, own, `{"repo":"acme/other_repo","key":"k2"}`)
	publishEventWaitFixture(t, rig.harness.client, "notifications.github.acme.other_repo.pr.42.comment", `{"repo":"acme/other_repo","key":"k1"}`)
	for _, test := range []struct {
		name    string
		subject string
		match   string
		status  int
	}{
		{"a wildcard repository", "notifications.github.acme.*.pr.42.comment", "key=k1", http.StatusForbidden},
		{"a repository outside the caller's projects", "notifications.github.acme.other_repo.pr.42.comment", "key=k1", http.StatusForbidden},
		{"an envelope that names another repository", own, "key=k2", http.StatusRequestTimeout},
		{"the caller's repository", own, "key=k1", http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := rig.call(t, http.MethodGet, token, eventWaitPath(test.subject, since, "1s", "match", test.match), "")
			if reply.Code != test.status || (test.status == http.StatusOK && strings.TrimSpace(reply.Body.String()) != want) {
				t.Fatalf("HTTP %d %s, want %d", reply.Code, reply.Body, test.status)
			}
			if test.status != http.StatusOK && strings.Contains(reply.Body.String(), `"payload"`) {
				t.Fatalf("the refused wait received an envelope: %s", reply.Body)
			}
		})
	}
}

func TestEventWaitStopsAtDirectCredentialExpiry(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{credentialOIDC, credentialGoogle} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			mux := eventWaitMux(setupPublishTestClient(t))
			logger := logging.New("event-wait-direct-expiry")
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "event-wait-expiry-key")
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
			path := eventWaitPath("notifications.github.example.repo.pr.42.comment", time.Now(), "10s")
			reply := httptest.NewRecorder()
			apiAuth(auth, mux).ServeHTTP(reply, bearerRequest(path, "Bearer "+issuer.Mint(t, key, claims)))
			if reply.Code != http.StatusUnauthorized || !strings.Contains(reply.Body.String(), `"code":"credential_expired"`) {
				t.Fatalf("HTTP %d %s, want HTTP 401 with credential_expired after an admitted %s token expires", reply.Code, reply.Body, kind)
			}
		})
	}
}

func TestEventWaitThroughLegionSendsNoGitHubRequest(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "legion", Dir: "../../../daemon/cmd/legion"})
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(dir, "gh")
	ghCalled := filepath.Join(dir, "gh-called")
	if err := testexec.WriteFile(gh, []byte("#!/bin/sh\ntouch \"$EVENT_WAIT_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var proxied atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	t.Cleanup(func() {
		if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
			t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
		}
		if count := proxied.Load(); count != 0 {
			t.Errorf("the wait sent %d HTTP requests off this host, want 0", count)
		}
	})
	client := setupPublishTestClient(t)
	server := httptest.NewServer(eventWaitMux(client))
	t.Cleanup(server.Close)
	const subject = "notifications.github.example.repo.pr.7.comment"
	since := time.Now().UTC()
	want, _ := publishEventWaitFixture(t, client, subject, `{"repo":"example/repo","number":"7","body":"attempt 1234 done"}`)
	run := func(t *testing.T, args ...string) (stdout, stderr string, code int) {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), binary, append([]string{"events", "wait", "--subject", subject, "--since", since.Format(time.RFC3339Nano)}, args...)...)
		cmd.Env = append(os.Environ(), "ENVOY_URL="+server.URL, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"LEGION_GH_PATH="+gh, "EVENT_WAIT_GH_CALLED="+ghCalled, "HTTP_PROXY="+proxy.URL, "HTTPS_PROXY="+proxy.URL, "NO_PROXY=")
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exit):
			code = exit.ExitCode()
		default:
			t.Fatalf("run legion events wait: %v", err)
		}
		return out.String(), errs.String(), code
	}
	t.Run("a matching event", func(t *testing.T) {
		stdout, stderr, code := run(t, "--deadline", "5s", "--match", "number=7", "--contains", "body=attempt 1234")
		if code != 0 || strings.TrimSpace(stdout) != want {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 and %s", code, stdout, stderr, want)
		}
	})
	t.Run("no event before the deadline", func(t *testing.T) {
		stdout, stderr, code := run(t, "--deadline", "1s", "--match", "number=8")
		if code != 3 || stdout != "deadline\n" {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 3 and deadline", code, stdout, stderr)
		}
	})
}

func eventWaitMux(client *bus.Client) *http.ServeMux {
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "event-wait-test", logging.New("event-wait-test"))
	return mux
}

func eventWaitPath(subject string, since time.Time, timeout string, fields ...string) string {
	query := url.Values{"subject": {subject}, "since": {since.Format(time.RFC3339Nano)}, "timeout": {timeout}}
	for i := 0; i+1 < len(fields); i += 2 {
		query.Add(fields[i], fields[i+1])
	}
	return "/v1/github/events/wait?" + query.Encode()
}

func serveEventWait(handler http.Handler, path string) *httptest.ResponseRecorder {
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, path, nil))
	return reply
}

func publishEventWaitFixture(t *testing.T, client *bus.Client, subject, payload string) (string, time.Time) {
	t.Helper()
	publish(t, client, newEnvelope("github", subject, payload))
	stored, err := client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the stored envelope on %s: %v", subject, err)
	}
	return string(bytes.TrimSpace(stored.Data)), stored.Time
}

func startEventWait(t *testing.T, client *bus.Client, handler http.Handler, subject, path string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- serveEventWait(handler, path) }()
	testwait.Eventually(t, "the wait to hold a pending pull", func() bool {
		select {
		case reply := <-answer:
			t.Fatalf("wait returned before publication: HTTP %d %s", reply.Code, reply.Body)
		default:
		}
		for info := range client.JS().ConsumersInfo(bus.Stream, nats.Context(testwait.Context(t))) {
			if info.Config.FilterSubject == subject && strings.HasPrefix(info.Name, "event-wait-") && info.NumWaiting > 0 {
				return true
			}
		}
		return false
	})
	return answer
}

// Tester gap test (scratch/agent-event-wait-tester): the checks wait's
// TestCIWaitRechecksTheBrokerGrantBeforeReleasingASettlement, for the event wait.
func TestEventWaitRechecksTheBrokerGrantBeforeReleasingAnEvent(t *testing.T) {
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
		{"unavailable broker", nil, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_event_wait_grant_%d", i)
			token := "token-" + session
			grant := sessionAnswer(session, "outside@example.com", rig.caller.JKT())
			grant.Projects = []string{"PRIV"}
			grant.ExpiresAt = time.Now().Add(time.Minute).Unix()
			rig.broker.Says(token, grant)
			subject := fmt.Sprintf("notifications.github.acme.private_repo.pr.%d.comment", 42+i)
			client := rig.harness.client
			request := brokerTokenRequest(t, rig.caller, http.MethodGet, eventWaitPath(subject, time.Now(), "10s", "match", "key=grant"), token, "")
			answer := startEventWaitFor(t, client, rig.handler, request, subject)

			if tc.change != nil {
				tc.change(&grant)
				rig.broker.Says(token, grant)
			}
			if tc.want == http.StatusServiceUnavailable {
				rig.broker.Answers(token, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
			}
			want, _ := publishEventWaitFixture(t, client, subject, `{"repo":"acme/private_repo","key":"grant"}`)
			reply := testwait.Receive(t, "the wait's answer after the event's publication", answer)
			if reply.Code != tc.want {
				t.Fatalf("HTTP %d %s, want %d after %s", reply.Code, reply.Body, tc.want, tc.name)
			}
			if tc.want == http.StatusOK && strings.TrimSpace(reply.Body.String()) != want {
				t.Fatalf("unchanged grant received %s, want %s", reply.Body, want)
			}
			if tc.want != http.StatusOK && strings.Contains(reply.Body.String(), `"payload"`) {
				t.Fatalf("the refused wait received an envelope: %s", reply.Body)
			}
		})
	}
}

// Tester gap test (scratch/agent-event-wait-tester): a CI-kind wait at an edge listener is held to
// the repository the envelope names, exactly (a name that reads the same in a subject is another
// repository), and a CI copy under a repository's former name reaches only a caller of the current
// name (the rename canonicalization in eventWaitAccess.shows).
func TestEventWaitHoldsAnEdgeCIWaitToTheEnvelopesRepository(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	renames, err := ghrename.Parse("acme/oldwidgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	rig.reader.renames = renames
	token := rig.personToken("ses_event_wait_ci", "PRIV")
	client := rig.harness.client
	since := time.Now()
	const (
		collided = "notifications.github.acme.visible_repo.ci.check_run.completed"
		alias    = "notifications.github.acme.oldwidgets.ci.check_run.completed"
	)
	publishEventWaitFixture(t, client, collided, `{"repository":{"full_name":"acme/visible.repo"},"check_run":{"id":71}}`)
	own, _ := publishEventWaitFixture(t, client, collided, `{"repository":{"full_name":"acme/visible_repo"},"check_run":{"id":72}}`)
	renamed, _ := publishEventWaitFixture(t, client, alias, `{"repository":{"full_name":"acme/widgets"},"check_run":{"id":73}}`)
	for _, test := range []struct {
		name         string
		repositories []string
		subject      string
		match        string
		status       int
		want         string
	}{
		{"a CI envelope of another repository whose name reads the same in a subject", []string{"acme/visible_repo"}, collided, "check_run.id=71", http.StatusRequestTimeout, ""},
		{"a CI envelope of the caller's repository", []string{"acme/visible_repo"}, collided, "check_run.id=72", http.StatusOK, own},
		{"a CI copy under a former name to a caller of the former name alone", []string{"acme/oldwidgets"}, alias, "check_run.id=73", http.StatusRequestTimeout, ""},
		{"a CI copy under a former name to a caller of both names", []string{"acme/oldwidgets", "acme/widgets"}, alias, "check_run.id=73", http.StatusOK, renamed},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig.repositories.answer("PRIV", test.repositories...)
			timeout := "5s"
			if test.status != http.StatusOK {
				timeout = "1s"
			}
			reply := rig.call(t, http.MethodGet, token, eventWaitPath(test.subject, since, timeout, "match", test.match), "")
			if reply.Code != test.status || (test.status == http.StatusOK && strings.TrimSpace(reply.Body.String()) != test.want) {
				t.Fatalf("HTTP %d %s, want %d", reply.Code, reply.Body, test.status)
			}
			if test.status != http.StatusOK && strings.Contains(reply.Body.String(), `"payload"`) {
				t.Fatalf("the refused wait received an envelope: %s", reply.Body)
			}
		})
	}
}

func startEventWaitFor(t *testing.T, client *bus.Client, handler http.Handler, request *http.Request, subject string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		answer <- reply
	}()
	testwait.Eventually(t, "the admitted wait to hold a pending pull", func() bool {
		select {
		case reply := <-answer:
			t.Fatalf("wait returned before publication: HTTP %d %s", reply.Code, reply.Body)
		default:
		}
		for info := range client.JS().ConsumersInfo(bus.Stream, nats.Context(testwait.Context(t))) {
			if info.Config.FilterSubject == subject && strings.HasPrefix(info.Name, "event-wait-") && info.NumWaiting > 0 {
				return true
			}
		}
		return false
	})
	return answer
}
