package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func healthzMissing(t *testing.T, port int) (int, string, []string) {
	t.Helper()
	code, body := callListener(t, port, http.MethodGet, "/healthz", "")
	answer, _ := decodeHealthz([]byte(body))
	return code, answer.Status, answer.Missing
}

type healthzMissingBody struct {
	Status  string   `json:"status"`
	Missing []string `json:"missing_buckets"`
}

func decodeHealthz(body []byte) (healthzMissingBody, error) {
	var answer healthzMissingBody
	err := json.Unmarshal(body, &answer)
	return answer, err
}

type restartAnswer struct {
	code    int
	status  string
	missing []string
	body    string
	err     error
}

func (a restartAnswer) String() string {
	if a.err != nil {
		return "no answer: " + a.err.Error()
	}
	return fmt.Sprintf("%d %q %v %s", a.code, a.status, a.missing, a.body)
}

func (a restartAnswer) waitingFor(bucket string) bool {
	return a.err == nil && a.code == http.StatusServiceUnavailable && a.status == "waiting" && slices.Equal(a.missing, []string{bucket})
}

func probeRestart(t *testing.T, parent context.Context, port int, deadline time.Time, method, path, body string) (restartAnswer, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	end, _ := ctx.Deadline()
	given := time.Until(end)
	response, err := http.DefaultClient.Do(listenerRequest(t, ctx, port, method, path, body))
	if err != nil {
		return restartAnswer{err: err}, given
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return restartAnswer{err: err}, given
	}
	answer := restartAnswer{code: response.StatusCode, body: string(raw)}
	if health, err := decodeHealthz(raw); err == nil {
		answer.status, answer.missing = health.Status, health.Missing
	}
	return answer, given
}

func requireBucketMissing(t *testing.T, js natsgo.JetStreamContext, bucket, when string) {
	t.Helper()
	if _, err := js.KeyValue(bucket); !errors.Is(err, natsgo.ErrBucketNotFound) {
		t.Fatalf("%s: the %s bucket is there (%v), want it missing: a listener created it", when, bucket, err)
	}
}

// A copied bucket deleted under a running listener stays missing: the listener
// answers the write that needs it the bus-unavailable 503, /healthz names the bucket as 200
// "degraded", the self-health monitor neither rebuilds nor restarts over it through three of its
// intervals, and every check logs the line the AWS listener's bucket-missing alarm pages on. A
// listener that starts while the bucket is missing creates it no more: it waits at its starting
// gate, which answers 503, and /healthz names the bucket there as 503 "waiting", since that start
// serves no route.
//
// The listener holds its route budget and uses a prompt monitor tick
// (fastHealthHeldWindowsListenerBinary). The test reads completed probes, not the tick's duration.
// The missing-bucket 503, health states and restart gate deadlines are unchanged.
//
// At main the self-health monitor terminates the listener after its third interval (a missing
// stream was terminal) and the restart's store open creates the bucket again, so the write the
// deleted bucket acknowledged is lost while the listener runs on (Prove4238's case b); the
// control is run on the real main binary in the PR's evidence.
func TestACopiedBucketDeletedUnderARunningListenerStaysMissing(t *testing.T) {
	t.Parallel()
	binary := fastHealthHeldWindowsListenerBinary(t)
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	listener := startListenerProcess(t, binary, uri, "bucket-deleted-under")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	run := id.New()
	sessionID := "ses_bucket_deleted_" + run
	registration := consumerRegistrationIn(t, sessionID, "epoch-1", "/work/bucket-deleted", "notifications.team.bucket-deleted-"+run)
	postListener(t, listener.port, "/v1/interests/subscribe", registration)
	outputBeforeDelete := len(listener.Output.String())

	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	deleted := time.Now()
	deadline := time.Now().Add(35 * time.Second)
	for {
		code, status, missing := healthzMissing(t, listener.port)
		if code == http.StatusOK && status == "degraded" && slices.Contains(missing, bus.SessionBucket) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/healthz never named the deleted session bucket: last %d %q %v", code, status, missing)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if code, answer := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", registration); code != http.StatusServiceUnavailable {
		t.Fatalf("a registration while the session bucket is missing answered %d %s, want 503", code, answer)
	}

	observed := 0
	testwait.Eventually(t, "four missing-bucket self-health probes while the listener stays up", func() bool {
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited %s after the session bucket was deleted, want it serving on:\n%s", time.Since(deleted).Round(time.Second), listener.Output.String())
		default:
		}
		output := listener.Output.String()[outputBeforeDelete:]
		if strings.Contains(output, "self-health rebuild") || strings.Contains(output, "terminating for restart") {
			t.Fatalf("the self-health monitor rebuilt or terminated over a missing bucket:\n%s", output)
		}
		probes := 0
		for _, line := range strings.Split(output, "\n") {
			if strings.Contains(line, "self-health probe failed") && strings.Contains(line, bus.SessionBucket) {
				probes++
			}
		}
		if probes > observed {
			requireBucketMissing(t, js, bus.SessionBucket, "while the listener runs")
			observed = probes
		}
		return probes >= 4
	})
	output := listener.Output.String()
	if !strings.Contains(output, missingBucketLine) {
		t.Fatalf("the listener never logged %q", missingBucketLine)
	}
	if strings.Contains(output, "terminating for restart") {
		t.Fatal("the self-health monitor terminated the listener over a missing bucket")
	}
	if code, status, missing := healthzMissing(t, listener.port); code != http.StatusOK || status != "degraded" || !slices.Equal(missing, []string{bus.SessionBucket}) {
		t.Fatalf("/healthz after three self-health intervals = %d %q %v, want 200 degraded naming %s", code, status, missing, bus.SessionBucket)
	}
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")

	restarted := startListenerProcess(t, binary, uri, "bucket-deleted-under")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the restarted listener's output:\n%s", restarted.Output.String())
		}
	})
	probes := testwait.Context(t)
	started := time.Now()
	bound := started.Add(30 * time.Second)
	if giveUp, ok := testwait.GiveUpAt(t); ok && giveUp.Before(bound) {
		bound = giveUp
	}
	checkRestart := func() {
		requireBucketMissing(t, js, bus.SessionBucket, "while a start waits on it")
		select {
		case <-restarted.Exited:
			t.Fatalf("the start on the missing bucket exited, want it waiting at its gate:\n%s", restarted.Output.String())
		default:
		}
	}
	requireRefusedRegistration := func(pass int, deadline time.Duration) {
		refused, refusedDeadline := probeRestart(t, probes, restarted.port, time.Now().Add(5*time.Second), http.MethodPost, "/v1/interests/subscribe", registration)
		if refused.err != nil || refused.code != http.StatusServiceUnavailable {
			t.Fatalf("a registration while the start waits on the bucket = %s, want 503", refused)
		}
		t.Logf("restart pass %d, %s after the start: the bucket is missing; /healthz answered 503 waiting naming %s (its deadline %s on); a registration answered 503 (its deadline %s on)",
			pass, time.Since(started).Round(time.Millisecond), bus.SessionBucket, deadline.Round(time.Millisecond), refusedDeadline.Round(time.Millisecond))
	}

	pass := 1
	var holdUntil time.Time
	for ; ; pass++ {
		checkRestart()
		answer, deadline := probeRestart(t, probes, restarted.port, bound, http.MethodGet, "/healthz", "")
		if answer.waitingFor(bus.SessionBucket) {
			holdUntil = time.Now().Add(10 * time.Second)
			requireRefusedRegistration(pass, deadline)
			break
		}
		if !time.Now().Before(bound) {
			t.Fatalf("/healthz of the start at its bound, %s after it began (30 s, or the test binary's deadline less testwait.Margin when that comes first) = %s, want 503 waiting naming %s", bound.Sub(started).Round(time.Millisecond), answer, bus.SessionBucket)
		}
		t.Logf("restart pass %d, %s after the start: the bucket is missing; /healthz read nothing that is a wait (%s, its deadline %s on); the pass is tried again",
			pass, time.Since(started).Round(time.Millisecond), answer, deadline.Round(time.Millisecond))
		time.Sleep(time.Second)
	}
	time.Sleep(time.Second)
	for pass++; time.Now().Before(holdUntil); pass++ {
		checkRestart()
		answer, deadline := probeRestart(t, probes, restarted.port, time.Now().Add(5*time.Second), http.MethodGet, "/healthz", "")
		if !answer.waitingFor(bus.SessionBucket) {
			t.Fatalf("/healthz of a start waiting on the bucket = %s, want 503 waiting naming %s", answer, bus.SessionBucket)
		}
		requireRefusedRegistration(pass, deadline)
		time.Sleep(time.Second)
	}
	if output := restarted.Output.String(); !strings.Contains(output, missingBucketLine) {
		t.Fatalf("the start waiting on the bucket never logged %q", missingBucketLine)
	}

	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the session bucket, as `envoy-infra buckets` would: %v", err)
	}
	restarted.waitHealthy(t)
	postListener(t, restarted.port, "/v1/interests/subscribe", registration)
}
