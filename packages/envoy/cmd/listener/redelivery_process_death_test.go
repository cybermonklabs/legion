package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldRedeliveryProxy stands between a process and GitHub's stand-in: it holds the first
// redelivery request (POST .../attempts) until the process's connection ends, so the request never
// reaches GitHub, and forwards every other request.
type heldRedeliveryProxy struct {
	server *httptest.Server
	held   chan struct{}
	once   sync.Once
}

func startHeldRedeliveryProxy(t *testing.T, upstream string) *heldRedeliveryProxy {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the GitHub fake's URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := &heldRedeliveryProxy{held: make(chan struct{})}
	giveUp := testwait.Context(t)
	proxy.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attempts") {
			first := false
			proxy.once.Do(func() {
				first = true
				close(proxy.held)
			})
			if first {
				select {
				case <-r.Context().Done():
				case <-giveUp.Done():
					http.Error(w, `{"message":"held by the test"}`, http.StatusBadGateway)
				}
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.server.Close)
	return proxy
}

// backDateRedelivery moves the times a run wrote to the redelivery bucket back by by, as the
// passing of that much time would: field of each key in fields (the claimed_at of a delivery's
// record).
func backDateRedelivery(t *testing.T, natsURL string, by time.Duration, fields map[string]string) {
	t.Helper()
	nc, err := natsgo.Connect(natsURL)
	if err != nil {
		t.Fatalf("connect NATS: %v", err)
	}
	defer nc.Close()
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), nc, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket: %v", err)
	}
	for key, field := range fields {
		entry, err := state.Get(key)
		if err != nil {
			t.Fatalf("read %s from the redelivery bucket: %v", key, err)
		}
		var stored map[string]any
		if err := json.Unmarshal(entry.Value(), &stored); err != nil {
			t.Fatalf("decode %s: %v", key, err)
		}
		text, ok := stored[field].(string)
		if !ok {
			t.Fatalf("%s carries no %s: %s", key, field, entry.Value())
		}
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			t.Fatalf("parse %s's %s %q: %v", key, field, text, err)
		}
		stored[field] = at.Add(-by).UTC().Format(time.RFC3339Nano)
		data, err := json.Marshal(stored)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := state.Update(key, data, entry.Revision()); err != nil {
			t.Fatalf("back-date %s's %s: %v", key, field, err)
		}
	}
}

// A redelivery request whose process died after it claimed the delivery, with the request open and
// unanswered, is requested again by the next run once the claim's deadline has passed, and GitHub
// gets it once. Ported from main's TestAWebhookRedeliveryWhoseProcessDiedAfterItsClaimIsRequestedAgain
// (cmd/dispatch/github_calls_multiprocess_test.go:110), whose operator command, redeliver-webhooks
// --since, moved with the sweep from Dispatch to the listener (webhook_redelivery_command.go). Each
// run is a real envoy-listener process, so the first one dies as a process does, between its claim
// and GitHub's answer, with no chance to give the claim back: the proxy holds its request until the
// test kills it, so GitHub never gets that request. The claim is then back-dated past its deadline
// (three request timeouts), as the passing of that time would; an operator's --since run takes no
// lease (it sets no Sweeper.Holder), so nothing else the dead run wrote stops the next one. Fails
// if a claim whose process died is never void (the second run asks for nothing) or if the second
// run asks for it twice.
func TestAWebhookRedeliveryWhoseProcessDiedAfterItsClaimIsRequestedAgain(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	env, webhook := redeliveryCommandEnvironment(t, natsURL)
	failed := webhook.Record(githubtest.Attempt{GUID: "guid-orphaned-claim", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	proxy := startHeldRedeliveryProxy(t, webhook.URL())
	env[webhookRedeliveryAPIBaseEnv] = proxy.server.URL
	client := bustest.Client(t, natsURL, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	binary := promptListenerBinary(t)
	run := func(name string) *cmdtest.Process {
		t.Helper()
		cmd := exec.Command(binary, redeliverWebhooksCommand, "--since", "1h")
		for key, value := range env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		return cmdtest.Start(t, name, cmd)
	}

	first := run("the first redeliver-webhooks run")
	select {
	case <-proxy.held:
	case <-first.Exited:
		t.Fatalf("the first run exited before it asked GitHub for the delivery:\n%s", first.Output.String())
	case <-testwait.Context(t).Done():
		t.Fatalf("the first run asked GitHub for no delivery before the test binary's deadline:\n%s", first.Output.String())
	}
	if err := first.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the first run: %v", err)
	}
	<-first.Exited
	if got := webhook.Requests(); len(got) != 0 {
		t.Fatalf("the killed run's held request reached GitHub: %v", got)
	}

	backDateRedelivery(t, natsURL, 2*3*githubapp.RequestTimeout, map[string]string{"guid." + failed.GUID: "claimed_at"})
	second := run("the second redeliver-webhooks run")
	second.WaitExit(t, "it started")
	if code := second.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("the second run exited %d:\n%s", code, second.Output.String())
	}
	if got, want := webhook.Requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("GitHub got redelivery requests %v, want %v once:\n%s", got, want, second.Output.String())
	}
	if !strings.Contains(second.Output.String(), " redelivered=1") {
		t.Fatalf("the second run does not report the delivery redelivered:\n%s", second.Output.String())
	}
}
