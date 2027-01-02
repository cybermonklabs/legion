package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// If this test fails because it is brittle, delete it.
func TestAWriteThatNeedsTheCIStateBucketAnswers503WhileItIsMissing(t *testing.T) {
	t.Parallel()
	const secret = "ci-state-missing-secret"
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	listener := startListenerProcess(t, binary, uri, "ci-state-missing",
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+secret, "ENVOY_REVIEWER_APP_ID=1")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)

	checkSuite := func(number int, head string) string {
		return `{"action":"completed","check_suite":{"id":` + strconv.Itoa(900+number) + `,"status":"completed","conclusion":"success",` +
			`"updated_at":"2026-10-26T03:01:00Z","head_sha":"` + head + `","app":{"id":15368},` +
			`"pull_requests":[{"number":` + strconv.Itoa(number) + `}]},"repository":{"name":"ci-state-missing","owner":{"login":"acme"}}}`
	}
	deliver := func(delivery, body string) (int, string) {
		t.Helper()
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/webhook/github", strings.NewReader(body))
		if err != nil {
			t.Fatalf("build the delivery %s: %v", delivery, err)
		}
		request.Header.Set("X-GitHub-Delivery", delivery)
		request.Header.Set("X-GitHub-Event", "check_suite")
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		return do(t, request)
	}

	if code, answer := deliver("delivery-ci-state-control", checkSuite(41, strings.Repeat("a", 40))); code != http.StatusOK {
		t.Fatalf("control: a check_suite delivery with the CI state bucket there answered %d %q, want 200", code, answer)
	}

	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI state bucket: %v", err)
	}
	deadline := time.Now().Add(35 * time.Second)
	for {
		code, status, missing := healthzMissing(t, listener.port)
		if code == http.StatusOK && status == "degraded" && slices.Contains(missing, bus.CIStateBucket) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/healthz never named the deleted CI state bucket: last %d %q %v", code, status, missing)
		}
		time.Sleep(200 * time.Millisecond)
	}

	code, answer := deliver("delivery-ci-state-missing", checkSuite(42, strings.Repeat("b", 40)))
	if code != http.StatusServiceUnavailable {
		t.Fatalf("a check_suite delivery that needs the missing CI state bucket answered %d %q, want 503", code, answer)
	}
	healthtest.RequireBucketMissing(t, js, bus.CIStateBucket, "after the delivery that needed it")
	select {
	case <-listener.Exited:
		t.Fatalf("the listener exited over a missing CI state bucket, want it serving on:\n%s", listener.Output.String())
	default:
	}
	if got, status, missing := healthzMissing(t, listener.port); got != http.StatusOK || status != "degraded" || !slices.Equal(missing, []string{bus.CIStateBucket}) {
		t.Fatalf("/healthz after the refused delivery = %d %q %v, want 200 degraded naming %s", got, status, missing, bus.CIStateBucket)
	}
}
