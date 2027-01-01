package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

type heldWrite struct {
	entered <-chan struct{}
	release func()
}

func holdWrites(t *testing.T, cloud backend) (*queuetest.Fixture, heldWrite) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	mark := sync.OnceFunc(func() { close(entered) })
	unblock := sync.OnceFunc(func() { close(release) })
	fixture := cloud.fixture(t, func(ctx context.Context, operation, _ string) error {
		if operation != cloud.write {
			return nil
		}
		mark()
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	t.Cleanup(unblock)
	return fixture, heldWrite{entered: entered, release: unblock}
}

type webhookAnswer struct {
	status int
	header http.Header
	body   string
	err    error
}

func startWebhook(client *http.Client, request *http.Request) (<-chan webhookAnswer, <-chan struct{}) {
	answered, firstByte := make(chan webhookAnswer, 1), make(chan struct{})
	trace := &httptrace.ClientTrace{GotFirstResponseByte: sync.OnceFunc(func() { close(firstByte) })}
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
	go func() {
		response, err := client.Do(request)
		if err != nil {
			answered <- webhookAnswer{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answered <- webhookAnswer{status: response.StatusCode, header: response.Header, body: string(body), err: err}
	}()
	return answered, firstByte
}

func TestTheBuiltReceiverStoresBeforeItAnswersAndRefusesUnderBackpressure(t *testing.T) {
	t.Parallel()
	for _, cloud := range builtBackends {
		t.Run(cloud.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct {
				name, id string
				route    delivery.Route
				body     []byte
			}{
				{"small GitHub", "small", delivery.GitHub, []byte(`{}`)},
				{"large GitHub", "large", delivery.GitHub, bytes.Repeat([]byte("x"), 2<<20)},
				{"small Slack", "small", delivery.Slack, []byte(`{"type":"event_callback","event_id":"small"}`)},
				{"large Slack", "", delivery.Slack, []byte(`{"padding":"` + strings.Repeat("x", 600<<10) + `"}`)},
				{"app rate limited", "", delivery.Slack, []byte(`{"type":"app_rate_limited","team_id":"TTEST","minute_rate_limited":123}`)},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					fixture, held := holdWrites(t, cloud)
					process, public, observations := receiverProcess(t, fixture)
					awaitCLIHealth(t, process, observations, "/readyz", 200)
					path := public + "/webhook/" + string(row.route)
					var request *http.Request
					if row.route == delivery.GitHub {
						request = intaketest.GitHubRequest(t, path, "push", row.id, row.body, nil)
					} else {
						request = intaketest.SlackRequest(t, path, row.body, time.Now())
					}
					answered, firstByte := startWebhook(http.DefaultClient, request)
					testwait.Receive(t, "queue write to be held", held.entered)
					testwait.Quiet(t, "receiver's first response byte", firstByte, 50*time.Millisecond, "the queue has withheld confirmation")
					held.release()
					result := testwait.Receive(t, "receiver's confirmed answer", answered)
					require.NoError(t, result.err)
					require.Equal(t, http.StatusOK, result.status, result.body)
					_, other := fixture.Queue(t, "other")
					stored := readQueued(t, other)
					id := row.id
					if id == "" {
						id = bodyToken(row.body)
					}
					require.Equal(t, id, stored.ID())
					require.Equal(t, row.route, stored.Route)
					require.Equal(t, row.body, stored.Body)
				})
			}
			t.Run("body budget", func(t *testing.T) {
				t.Parallel()
				fixture, held := holdWrites(t, cloud)
				process, public, observations := receiverProcess(t, fixture, "ENVOY_INTAKE_BODY_BUDGET=2048")
				awaitCLIHealth(t, process, observations, "/readyz", 200)
				github := func(id string) *http.Request {
					return intaketest.GitHubRequest(t, public+"/webhook/github", "push", id, bytes.Repeat([]byte("x"), 1024), nil)
				}
				first, _ := startWebhook(http.DefaultClient, github("budget-held"))
				testwait.Receive(t, "first request holding body budget during its write", held.entered)
				second, _ := startWebhook(http.DefaultClient, github("budget-full"))
				refused := testwait.Receive(t, "body-budget refusal", second)
				require.NoError(t, refused.err)
				require.Equal(t, http.StatusServiceUnavailable, refused.status, refused.body)
				require.Equal(t, "1", refused.header.Get("Retry-After"))
				process.WaitForOutput(t, `"reason":"no_room"`)
				require.Contains(t, metricsText(t, observations), `reason="no_room"`)
				held.release()
				accepted := testwait.Receive(t, "first request after confirmation", first)
				require.NoError(t, accepted.err)
				require.Equal(t, http.StatusOK, accepted.status, accepted.body)
				_, other := fixture.Queue(t, "other")
				require.Equal(t, "budget-held", readQueued(t, other).ID())
			})
			t.Run("silent queue", func(t *testing.T) {
				t.Parallel()
				fixture, held := holdWrites(t, cloud)
				process, public, observations := shortBoundsProcess(t, fixture)
				awaitCLIHealth(t, process, observations, "/readyz", 200)
				request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "silent", []byte(`{}`), nil)
				answered, _ := startWebhook(&http.Client{Timeout: 3 * time.Second}, request)
				testwait.Receive(t, "cloud to receive a write", held.entered)
				result := testwait.Receive(t, "deadline answer", answered)
				require.NoError(t, result.err)
				require.Equal(t, http.StatusServiceUnavailable, result.status, result.body)
				process.WaitForOutput(t, `"reason":"store_timeout"`)
				require.Contains(t, metricsText(t, observations), `reason="store_timeout"`)
			})
			t.Run("refused envelopes", func(t *testing.T) {
				t.Parallel()
				var attempts atomic.Int32
				fixture := cloud.fixture(t, func(_ context.Context, op, _ string) error {
					if op == cloud.write {
						attempts.Add(1)
					}
					return nil
				})
				process, public, observations := receiverProcess(t, fixture)
				awaitCLIHealth(t, process, observations, "/readyz", 200)
				badGitHub := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "bad", []byte(`{}`), nil)
				badGitHub.Header.Set("X-Hub-Signature-256", "sha256=bad")
				require.Equal(t, http.StatusUnauthorized, intaketest.Send(t, badGitHub))
				refusals := 1
				for _, raw := range []string{`{"type":`, "null"} {
					for _, valid := range []bool{true, false} {
						body := []byte(raw)
						request := intaketest.SlackRequest(t, public+"/webhook/slack", body, time.Now())
						want, reason, id := http.StatusBadRequest, "bad_request", bodyToken(body)
						if !valid {
							request.Header.Set("X-Slack-Signature", "v0=bad")
							want, reason, id = http.StatusUnauthorized, "bad_signature", ""
						}
						require.Equal(t, want, intaketest.Send(t, request))
						refusals++
						refusal := waitForRefusal(t, process, refusals)
						require.Equal(t, id, refusal["sender_id"])
						require.Equal(t, reason, refusal["reason"])
						quoted, err := json.Marshal(raw)
						require.NoError(t, err)
						require.NotContains(t, process.Output.String(), string(quoted))
					}
				}
				require.Zero(t, attempts.Load(), "a refused envelope reached the cloud")
				require.Contains(t, metricsText(t, observations), `reason="bad_request"`)
			})
		})
	}
}

func bodyToken(body []byte) string {
	sum := sha256.Sum256(body)
	return "body" + hex.EncodeToString(sum[:14])
}

func waitForRefusal(t *testing.T, process *cmdtest.Process, want int) map[string]any {
	t.Helper()
	return testwait.Until(t, "receiver to log its refusal", func() (map[string]any, bool) {
		var refusal map[string]any
		count := 0
		for line := range strings.Lines(process.Output.String()) {
			var logged map[string]any
			if json.Unmarshal([]byte(line), &logged) == nil && logged["msg"] == receiver.RefusedLine {
				refusal = logged
				count++
			}
		}
		return refusal, count == want
	})
}

func metricsText(t *testing.T, observations string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, observations+"/metrics", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return string(body)
}
