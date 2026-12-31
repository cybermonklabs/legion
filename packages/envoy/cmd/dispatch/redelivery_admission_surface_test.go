//go:build twobuild

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	redeliveryAdmissionGateOpen = "dispatch: webhook redelivery gate open"
	redeliveryAdmissionSweep    = `"msg":"webhook redelivery sweep"`
	redeliveryAuditReadName     = "webhook_redelivery"
)

func redeliveryAdmissionListenerBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener",
		Flags: []string{"-ldflags", "-X main.webhookRedeliveryIntervalBuild=1s -X main.webhookRedeliveryHoldBackoffBuild=10s"}})
}

func startRedeliveryAdmissionDispatch(t *testing.T, h *handoff, dispatchNATS string) *dispatchProcess {
	t.Helper()
	bustest.ProvisionURL(t, h.natsURL, 1)
	_, pemText := githubtest.Key(t)
	dispatch := startDispatchProcessWith(t, h.pool.Config().ConnString(), dispatchOptions{
		NATSURL: dispatchNATS,
		Env: map[string]string{
			"DISPATCH_APP_CLIENT_ID":   handoffClientID,
			"DISPATCH_APP_ID":          "4242",
			"DISPATCH_APP_SLUG":        "redelivery-control",
			"DISPATCH_APP_PEM_B64":     base64.StdEncoding.EncodeToString([]byte(pemText)),
			"DISPATCH_GITHUB_API_BASE": h.webhook.URL(),
			"DISPATCH_REDELIVERY_HOOK": h.hook,
		},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch output:\n%s", dispatch.Output.String())
		}
	})
	dispatch.waitHealthy(t)
	dispatch.WaitForOutput(t, redeliveryAdmissionGateOpen)
	return dispatch
}

func startRedeliveryAdmissionListener(t *testing.T, h *handoff, binary string) *cmdtest.Process {
	t.Helper()
	_, pemText := githubtest.Key(t)
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=redelivery-admission-control",
		"NATS_URLS=" + h.natsURL,
		"ENVOY_API_TOKEN=redelivery-admission-control",
		"ENVOY_WEBHOOK_REDELIVERY=on",
		"ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID=" + handoffClientID,
		"ENVOY_WEBHOOK_REDELIVERY_APP_KEY=" + base64.StdEncoding.EncodeToString([]byte(pemText)),
		"ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE=" + h.webhook.URL(),
		"ENVOY_WEBHOOK_REDELIVERY_HOOK=" + h.hook,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := cmdtest.Start(t, "listener", cmd)
	listener.WaitForOutput(t, `"msg":"envoy-listener listening"`)
	return listener
}

func TestListenerChecksFreshDispatchAppHoldBeforeItsFirstRequest(t *testing.T) {
	t.Parallel()
	binary := redeliveryAdmissionListenerBinary(t)
	h := newHandoff(t, "fresh-app-hold")
	oldScope := ratelimit.RedeliveryScope(h.hook)
	h.strike(oldScope, time.Minute)
	h.age(oldScope, 2*time.Minute)
	old, found := h.row(oldScope)
	if !found || !old.Until.Before(time.Now()) {
		t.Fatalf("want a previously expired Dispatch sweep hold, got %+v, present=%t", old, found)
	}

	copySubject := "$KV." + bus.WebhookRedeliveryBucket + "." + h.hook + ".hold"
	copyRelay := testnats.StartUnansweredRelayOn(t, h.natsURL, copySubject)
	startRedeliveryAdmissionDispatch(t, h, copyRelay.URL())
	if copied := h.bucketHold(); !copied.Until.Equal(old.Until) || copyRelay.Sent() == 0 {
		t.Fatalf("the opened gate must first copy the expired hold through the relay: got %+v after %d hold publishes, want until %s",
			copied, copyRelay.Sent(), old.Until)
	}
	// Keep subsequent asynchronous copies from reaching the bucket while the listener still has
	// the same hub and Dispatch can read PostgreSQL and reply to admission requests.
	copyRelay.Arm(1000)
	h.limitApp(10 * time.Minute)
	fresh, found := h.row(githubapp.AppScope)
	if !found || !fresh.Until.After(time.Now()) {
		t.Fatalf("Dispatch's App client did not persist its active 429 hold: %+v, present=%t", fresh, found)
	}
	if copied := h.bucketHold(); !copied.Until.Equal(old.Until) {
		t.Fatalf("the hold fixture needs an out-of-date copy: got %+v, want the expired hold until %s", copied, old.Until)
	}

	listed, posted := h.webhook.Listings(), len(h.webhook.Requests())
	listener := startRedeliveryAdmissionListener(t, h, binary)
	listener.WaitForOutput(t, redeliveryAdmissionSweep)
	listings := h.webhook.Listings() - listed
	redeliveries := len(h.webhook.Requests()) - posted
	if listings+redeliveries != 0 {
		t.Fatalf("listener sent %d new GitHub requests (%d listing GETs, %d redelivery POSTs) during the fresh Dispatch App hold, want 0:\n%s",
			listings+redeliveries, listings, redeliveries, listener.Output.String())
	}
	wantUntil := fresh.Until.UTC().Format(time.RFC3339)
	for line := range strings.SplitSeq(listener.Output.String(), "\n") {
		var pass struct {
			Message          string `json:"msg"`
			RateLimitedUntil string `json:"rate_limited_until"`
		}
		if json.Unmarshal([]byte(line), &pass) == nil && pass.Message == "webhook redelivery sweep" && pass.RateLimitedUntil == wantUntil {
			return
		}
	}
	t.Fatalf("listener did not report the fresh Dispatch App hold until %s:\n%s", wantUntil, listener.Output.String())
}

func TestRedeliveryAdmissionChecksBothScopesForTheConfiguredApp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "app-scopes")
	startRedeliveryAdmissionDispatch(t, h, h.natsURL)
	client := bustest.Client(t, h.natsURL, bustest.AnsweredOnTheWallClock(t)...)
	for scope, wait := range map[string]time.Duration{
		githubapp.AppScope:         time.Minute,
		githubapp.AppIDScope(9999): 4 * time.Minute,
		githubapp.WindowScope(githubapp.AppIDScope(4242), "core", time.Now()): 3 * time.Minute,
	} {
		if _, err := h.limits.RecordRESTPrimary(ctx, scope, wait, githubrate.CausePrimaryLimit); err != nil {
			t.Fatal(err)
		}
	}
	const wait = 2 * time.Minute
	limit, err := h.limits.RecordRESTPrimary(ctx, githubapp.AppIDScope(4242), wait, githubrate.CausePrimaryLimit)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.RequestDispatchRedelivery(ctx, bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryAdmit, Hook: h.hook})
	if err != nil || !answer.Held || !answer.Until.Equal(limit.Until) || answer.Wait <= time.Minute || answer.Wait > wait {
		t.Fatalf("Dispatch answered %+v, %v, want the configured App's hold ending %s with two minutes left", answer, err, limit.Until)
	}
}

func TestListenerRecordsItsAppRateLimitForDispatch(t *testing.T) {
	t.Parallel()
	binary := redeliveryAdmissionListenerBinary(t)
	h := newHandoff(t, "listener-app-hold")
	startRedeliveryAdmissionDispatch(t, h, h.natsURL)
	if row, found := h.row(githubapp.AppScope); found {
		t.Fatalf("the App already has a limit before the test's 429: %+v", row)
	}

	const wait = 600
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {strconv.Itoa(wait)}})
	listed := h.webhook.Listings()
	listener := startRedeliveryAdmissionListener(t, h, binary)
	listener.WaitForOutput(t, redeliveryAdmissionSweep)
	if got := h.webhook.Listings() - listed; got != 1 {
		t.Fatalf("the listener made %d listings after arming the rate limit, want 1", got)
	}
	if row, found := h.row(githubapp.AppScope); !found || row.Until.Before(time.Now().Add(time.Minute)) {
		t.Fatalf("listener received GitHub's 429 but Dispatch has no active App hold: %+v, present=%t", row, found)
	}
}

func TestScheduledListenerRecordsItsGitHubListingAttemptInDispatch(t *testing.T) {
	t.Parallel()
	binary := redeliveryAdmissionListenerBinary(t)
	h := newHandoff(t, "read-attempt-audit")
	dispatch := startRedeliveryAdmissionDispatch(t, h, h.natsURL)
	conn, err := h.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("open the connection that follows GitHub read attempts: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), "listen "+githubreads.Channel); err != nil {
		t.Fatalf("listen for GitHub read attempts: %v", err)
	}
	var started time.Time
	if err := conn.QueryRow(t.Context(), "select clock_timestamp()").Scan(&started); err != nil {
		t.Fatalf("read PostgreSQL's clock before starting the listener: %v", err)
	}
	listed := h.webhook.Listings()
	h.webhook.Limit(http.MethodGet, http.StatusServiceUnavailable, nil)
	listener := startRedeliveryAdmissionListener(t, h, binary)
	listener.WaitForOutput(t, `"msg":"webhook redelivery sweep failed"`)
	if h.webhook.Listings() <= listed || len(h.webhook.Requests()) != 0 {
		t.Fatalf("audit fixture got %d GitHub listing GETs and %d redelivery POSTs after boot, want at least 1 GET and 0 POSTs:\n%s",
			h.webhook.Listings()-listed, len(h.webhook.Requests()), listener.Output.String())
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		note, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("listener made GitHub listing requests but Dispatch did not emit the webhook_redelivery read attempt: %v\n%s", err, listener.Output.String())
		}
		if note.Channel == githubreads.Channel && note.Payload == redeliveryAuditReadName {
			break
		}
	}
	rows, err := githubreads.NewAttempts(h.pool).All(t.Context())
	if err != nil {
		t.Fatalf("read Dispatch's GitHub read attempts: %v", err)
	}
	for _, row := range rows {
		if string(row.Read) != redeliveryAuditReadName {
			continue
		}
		if row.Succeeded || row.At.Before(started) || row.Cause != (githubreads.Failure{Kind: githubreads.NoAnswer}).Public() {
			t.Fatalf("Dispatch recorded %+v, want a fresh failed webhook_redelivery attempt with the sentence of a read GitHub gave no usable answer", row)
		}
		if cause := dispatch.failedReadLogged(t, githubreads.WebhookRedelivery); !strings.Contains(cause, "/app/hook/deliveries") || !strings.Contains(cause, "status 503") {
			t.Fatalf("Dispatch logged the failed webhook_redelivery read with the cause %q, want one naming GET /app/hook/deliveries and status 503", cause)
		}
		return
	}
	t.Fatalf("Dispatch notified readers about webhook_redelivery but persisted no named attempt: %v", rows)
}
