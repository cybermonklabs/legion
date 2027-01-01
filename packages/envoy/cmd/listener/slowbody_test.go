package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/listenerconn"
)

type slowBodyPublisher struct {
	mu        sync.Mutex
	published []contracts.Envelope
}

func (p *slowBodyPublisher) PublishEachWithin(_ context.Context, e contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, e)
	if published != nil {
		published(e.Topic, false, false)
	}
	return nil
}

func (p *slowBodyPublisher) MaxPayload(context.Context) (int64, bool) { return 0, false }

type noCI struct{}

func (noCI) Record(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, nil
}

func (noCI) RecordSuite(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, nil
}

func (noCI) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) (cistore.Decision, error) {
	return "", nil
}

func (noCI) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cistore.HeldRecord, error) {
	return nil, nil
}

func (noCI) RecordHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error) {
	return nil, nil
}

func (noCI) RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cistore.HeldRecord, error) {
	return nil, nil
}

const slowBodyReadTimeout = 150 * time.Millisecond

func serveWebhook(t *testing.T, readTimeout time.Duration, handlers map[string]http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := newStartingGate("webhook", logging.NewWithWriter("test", io.Discard))
	routes := http.NewServeMux()
	mux := http.NewServeMux()
	for path, handler := range handlers {
		routes.Handle(path, handler)
		mux.Handle(path, gate)
	}
	gate.open(routes)
	server := newHTTPServer(mux, readTimeout)
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return ln.Addr().String()
}

func startWebhookPOST(t *testing.T, addr, path string, headers map[string]string, length int, prefix []byte) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var request bytes.Buffer
	fmt.Fprintf(&request, "POST %s HTTP/1.1\r\nHost: listener\r\nContent-Length: %d\r\n", path, length)
	for k, v := range headers {
		fmt.Fprintf(&request, "%s: %s\r\n", k, v)
	}
	request.WriteString("\r\n")
	request.Write(prefix)
	writeWebhook(t, conn, "write the webhook header and body prefix", request.Bytes())
	return conn, bufio.NewReader(conn)
}

func writeWebhook(t *testing.T, conn net.Conn, what string, data []byte) {
	t.Helper()
	var err error
	testwait.Returns(t, what, func() { _, err = conn.Write(data) })
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func readWebhookStatus(t *testing.T, reader *bufio.Reader, what string) (int, error) {
	t.Helper()
	var status int
	var err error
	testwait.Returns(t, what, func() {
		var resp *http.Response
		resp, err = http.ReadResponse(reader, nil)
		if err == nil {
			status = resp.StatusCode
			err = resp.Body.Close()
		}
	})
	return status, err
}

func waitForSlackReadTimeout(t *testing.T, addr, secret string, now time.Time) {
	t.Helper()
	body := []byte(`{"type":"url_verification","challenge":"` + strings.Repeat("c", 4000) + `"}`)
	headers := slackHeaders(secret, now, body)
	headers["Expect"] = "100-continue"
	_, reader := startWebhookPOST(t, addr, "/webhook/slack", headers, len(body), body[:len(body)/2])
	if status, err := readWebhookStatus(t, reader, "Slack to begin reading the body"); err != nil || status != http.StatusContinue {
		t.Fatalf("Slack partial body: status = %d, read error = %v; want 100 Continue", status, err)
	}
	status, err := readWebhookStatus(t, reader, "Slack read timeout to cut off the partial body")
	if status == 0 && (errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)) {
		return
	}
	if err != nil || status != http.StatusBadRequest {
		t.Fatalf("Slack partial body: status = %d, read error = %v; want 400 or a closed connection", status, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAGitHubDeliveryWhoseBodyArrivesOverMoreThanTenSecondsIsPublished(t *testing.T) {
	t.Parallel()
	const secret = "s"
	body := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"},"pad":"` + strings.Repeat("x", 3<<20) + `"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	headers := map[string]string{
		"Content-Type":        "application/json",
		"Expect":              "100-continue",
		"X-GitHub-Delivery":   "delivery-slow-body",
		"X-GitHub-Event":      "push",
		"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil)),
	}
	pub := &slowBodyPublisher{}
	bodies := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	addr := serveWebhook(t, slowBodyReadTimeout, map[string]http.Handler{
		"/webhook/github": webhook.GitHubHandler(secret, "@legion", "", pub, noCI{}, bodies),
		"/webhook/slack":  webhook.SlackHandler(secret, &slowBodyPublisher{}, bodies, webhook.WithSlackClock(slackClock)),
	})
	split := len(body) / 20
	conn, reader := startWebhookPOST(t, addr, "/webhook/github", headers, len(body), body[:split])
	if status, err := readWebhookStatus(t, reader, "GitHub to begin reading the body"); err != nil || status != http.StatusContinue {
		t.Fatalf("GitHub partial body: status = %d, read error = %v; want 100 Continue", status, err)
	}

	waitForSlackReadTimeout(t, addr, secret, slackClock.Now())
	writeWebhook(t, conn, "send the rest of the GitHub body after the server read timeout", body[split:])
	status, err := readWebhookStatus(t, reader, "GitHub's answer to the full body after the server read timeout")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GitHub full body after the server read timeout: status = %d, read error = %v; want 200", status, err)
	}
	pub.mu.Lock()
	defer pub.mu.Unlock()
	if len(pub.published) == 0 {
		t.Fatal("published nothing; want the push")
	}
}

//nolint:paralleltest // it swaps the log package's output (log.SetOutput).
func TestAGitHubBodyReadFailureIsLogged(t *testing.T) {
	logged := &lockedBuffer{}
	previous := log.Writer()
	log.SetOutput(logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	addr := serveWebhook(t, 10*time.Second, map[string]http.Handler{
		"/webhook/github": webhook.GitHubHandler("s", "@legion", "", &slowBodyPublisher{}, noCI{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)),
	})
	conn, _ := startWebhookPOST(t, addr, "/webhook/github", map[string]string{
		"X-GitHub-Delivery": "delivery-cut",
		"X-GitHub-Event":    "push",
	}, 1000, []byte(strings.Repeat("x", 300)))
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	line := testwait.Until(t, "GitHub body read failure log", func() (string, bool) {
		lines := logged.String()
		for line := range strings.SplitSeq(lines, "\n") {
			if strings.Contains(line, "github body read failed") {
				return line, true
			}
		}
		return lines, false
	})
	for _, want := range []string{"github body read failed", "delivery=delivery-cut", "event=push", "content_length=1000", "read=300", "elapsed="} {
		if !strings.Contains(line, want) {
			t.Errorf("log = %q, want it to contain %q", line, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASlackBodyStillHasTheServersReadTimeout(t *testing.T) {
	t.Parallel()
	const secret = "s"
	pub := &slowBodyPublisher{}
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	addr := serveWebhook(t, slowBodyReadTimeout, map[string]http.Handler{
		"/webhook/slack": webhook.SlackHandler(secret, pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithSlackClock(slackClock)),
	})
	waitForSlackReadTimeout(t, addr, secret, slackClock.Now())
	pub.mu.Lock()
	defer pub.mu.Unlock()
	if len(pub.published) != 0 {
		t.Fatalf("published %d Slack envelopes for an incomplete body; want none", len(pub.published))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheServerKeepsAnIdleConnectionPastTheLoadBalancersKeepalive(t *testing.T) {
	t.Parallel()
	const balancerKeepalive = 600 * time.Second
	server := newHTTPServer(http.NotFoundHandler(), 10*time.Second)
	idle := server.IdleTimeout
	if idle == 0 {
		idle = server.ReadTimeout
	}
	if idle <= balancerKeepalive {
		t.Fatalf("the server closes a connection idle for %v, no longer than the balancer's %v", idle, balancerKeepalive)
	}
}

type lockedBuffer = logtest.Buffer

func TestTheServerOutlastsItsClientsUnusedConnections(t *testing.T) {
	t.Parallel()
	if limit := newHTTPServer(http.NotFoundHandler(), time.Minute).ReadHeaderTimeout; limit <= listenerconn.ClientIdleLimit {
		t.Errorf("the listener closes an unused connection after %s, want later than its clients' %s", limit, listenerconn.ClientIdleLimit)
	}
}
