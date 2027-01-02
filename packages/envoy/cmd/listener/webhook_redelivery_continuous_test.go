package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestListenerRedeliverWebhooksRefusesAFlagItWouldNotObey(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--continuous", "--since", "1h"},
		{"--continuous", "--dry-run"},
		{"--continuous", "--since=0s"},
		{"--continuous", "--dry-run=false"},
		{"--continuous", "true", "--dry-run"},
		{"--since", "1h", "false", "--dry-run"},
	} {
		var out bytes.Buffer
		lookup := func(string) (string, bool) {
			t.Errorf("%v read settings before refusing its arguments", args)
			return "", false
		}
		if code := runRedeliverWebhooks(t.Context(), args, lookup, &out, bustest.Logger(t)); code != 2 {
			t.Errorf("%v: exit %d, output %q, want usage error", args, code, out.String())
		}
	}
}

func continuousListenerCommand(t *testing.T, url string) (map[string]string, *githubtest.Webhook, bus.KeyValue) {
	t.Helper()
	env, webhook := redeliveryCommandEnvironment(t, url)
	env[webhookRedeliveryHookEnv] = "operator"
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	state, err := redeliver.OpenState(t.Context(), client.Connection(), client.JS(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redeliver.WriteGate(state, "operator", redeliver.GateState{Holder: "dispatch", Until: time.Now().Add(time.Hour)}, 0); err != nil {
		t.Fatalf("open the redelivery gate: %v", err)
	}
	return env, webhook, state
}

func TestListenerRedeliverWebhooksContinuousSharesTheScheduledHold(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	env, webhook, state := continuousListenerCommand(t, url)
	webhook.Record(githubtest.Attempt{GUID: "guid-rate", Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
	webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out logtest.Buffer
	done := make(chan int, 1)
	natsLog := bustest.Logger(t)
	go func() {
		done <- runRedeliverWebhooks(ctx, []string{"--continuous"}, redeliveryCommandLookup(env), &out, natsLog)
	}()
	testwait.Until(t, "the continuous pass to report its GitHub hold", func() (string, bool) {
		line := out.String()
		return line, strings.Contains(line, "rate_limited_until=")
	})
	cancel()
	if code := testwait.Receive(t, "the cancelled operator to exit", done); code != 1 {
		t.Fatalf("cancelled command: exit %d, output %s", code, out.String())
	}
	entry, err := state.Get("operator.hold")
	if err != nil {
		t.Fatal(err)
	}
	var hold redeliver.Hold
	if err := json.Unmarshal(entry.Value(), &hold); err != nil || !time.Now().Before(hold.Until) {
		t.Fatalf("the scheduled sweep's hook hold: %+v, error %v", hold, err)
	}
	if _, err := state.Get("hold"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("another hook's hold lookup returned %v, want no hold", err)
	}
}

//nolint:paralleltest // The command must catch SIGTERM in this process.
func TestListenerRedeliverWebhooksContinuousHandsBackAfterSIGTERMAndResumes(t *testing.T) {
	_, url := testnats.Start(t)
	env, webhook, state := continuousListenerCommand(t, url)
	var once sync.Once
	webhook.SetRedeliver(func(githubtest.Attempt) int {
		once.Do(func() {
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Errorf("signal the operator: %v", err)
			}
		})
		return http.StatusOK
	})
	var want []int64
	for i := range 3 {
		want = append(want, webhook.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-%d", i), Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour+time.Duration(i)*time.Second)).ID)
	}
	var first, second bytes.Buffer
	if code := runRedeliverWebhooks(t.Context(), []string{"--continuous"}, redeliveryCommandLookup(env), &first, bustest.Logger(t)); code != 1 || len(webhook.Requests()) != 1 {
		t.Fatalf("interrupted command: exit %d after %v, want exit 1 after first request\n%s", code, webhook.Requests(), first.String())
	}
	if _, err := redeliver.Settle(state, "operator", "guid-0", time.Now(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("settle the delivered event while the operator is stopped: %v", err)
	}
	if code := runRedeliverWebhooks(t.Context(), []string{"--continuous"}, redeliveryCommandLookup(env), &second, bustest.Logger(t)); code != 0 || !strings.Contains(second.String(), "complete=true") {
		t.Fatalf("resumed command: exit %d, want exit 0 after a complete pass\n%s", code, second.String())
	}
	if got := webhook.Requests(); !slices.Equal(got, want) {
		t.Fatalf("requests across interruption %v, want %v", got, want)
	}
}

func TestListenerContinuousRedeliveryEndsWhenNATSClosesForGood(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	env, webhook, _ := continuousListenerCommand(t, url)
	lookup := redeliveryCommandLookup(env)
	settings, err := webhookRedeliverySetting(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	client, err := bus.Connect([]string{url}, append(redeliveryClientOptions(lookup), bus.WithLogger(bustest.Logger(t)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	webhook.Record(githubtest.Attempt{GUID: "guid-close", Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
	webhook.SetRedeliver(func(githubtest.Attempt) int { client.Close(); return http.StatusOK })
	sweeper := newWebhookRedeliverySweeper(settings, client, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sweeper.Holder = "operator-close"
	done := make(chan error, 1)
	go func() { done <- runRedeliveryContinuously(t.Context(), sweeper, client.Conn) }()
	if err := testwait.Receive(t, "the command to exit after NATS closes", done); !errors.Is(err, errRedeliveryNATSClosed) {
		t.Fatalf("command returned %v, want %v", err, errRedeliveryNATSClosed)
	}
}

func TestListenerRedeliveryCommandReconnectsPromptlyAfterTwoExpiredLogins(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
	client, err := bus.Connect([]string{hub.URL()}, append(redeliveryClientOptions(hub.Environment), bus.WithReconnectWait(time.Hour), bus.WithLogger(bustest.Logger(t)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	hub.RequireBackAfterTwoCuts(t, "envoy-listener "+redeliverWebhooksCommand, client.Connected)
}
