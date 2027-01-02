//go:build testhooks

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/checkwait"
	"github.com/sjawhar/envoy/internal/listener/checkwaittest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIWaitDrainsHTTPWhenAnAccountReadStalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		inCleanup bool
	}{
		{name: "broker with cleanup held", inCleanup: true},
		{name: "broker during refresh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			natsURL := testnats.URL(t)
			admin := parttest.ClientOn(t, natsURL)
			hold := testnats.StartReplyHold(t, natsURL)
			client, err := bus.Connect([]string{hold.URL()}, parttest.ClientOptions(t, bus.WithReplicas(1))...)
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
			broker := ciphertokentest.NewStubBroker(t)
			caller := ciphertokentest.NewCaller(t)
			grant := callerstest.SessionAnswer("ses_wait_shutdown", "caller@example.com", caller.JKT())
			grant.ExpiresAt = time.Now().Add(time.Minute).Unix()
			const repo, pr, subject = "example/repo", 42, "notifications.github.example.repo.pr.42.checks"
			broker.Says("wait-token", grant)
			auth := callers.Auth{Logger: logger}
			auth.Brokers = listenerBrokerTokensOver(t, broker.Server.URL, &callerstest.ProofsInMemory{}, func(opts *ciphertoken.Options) { opts.Account = account })
			mux := http.NewServeMux()
			registerV1Routes(mux, v1Parts{checkWait: checkwait.Config{Client: client, Logger: logger, Stopping: shutdown}}, logger)
			server := httptest.NewServer(callers.Admit(auth, mux))
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(account.release) })

			path := fmt.Sprintf("/v1/github/checks/wait?repo=%s&pr=%d&sha=%s&timeout=1m", repo, pr, ciWaitGrantSHA)
			signed := callerstest.BrokerRequest(t, caller, http.MethodGet, path, "wait-token", "")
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
			checkwaittest.PublishSettlement(t, admin, subject, repo, pr, ciWaitGrantSHA)
			testwait.Receive(t, "the authorization refresh to enter the stalled account read", account.reading)

			start := time.Now()
			stopListener(logger, listenerParts{server: server.Config, client: client, stopCheckWaits: cancelShutdown})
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

const ciWaitGrantSHA = "1234567890abcdef1234567890abcdef12345678"
