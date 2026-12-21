package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBinarySeparatesIntrospectionFromApprovalTraffic keeps the real process's default
// introspection bucket exhausted while a person signs in and approves a real pending request.
// The flood and every control reach the same listener from the same loopback source address.
func TestTheBinarySeparatesIntrospectionFromApprovalTraffic(t *testing.T) {
	// Not parallel: draining the real 2,800/s refill requires HTTP demand above that rate.
	f := newApprovalFixture(t)
	broker := f.start(t, storetest.URL(t), "http://127.0.0.1:0", f.signInEnv()...)
	base := "http://" + broker.Addr
	pods := f.pods(t, base)
	pod := pods.Enroll(pods.LogIn(approvalLauncherService, approvalLauncherAccount), "introspection-isolation", approvalPodAccount)
	pending := pods.Ask(pod, approvalSecretName)
	if pending.State != "pending" || pending.RecordID == nil {
		t.Fatalf("secret request = %+v, want pending on an approval record", pending)
	}
	dispatchToken := f.dispatchToken(t)

	transport := &http.Transport{MaxIdleConns: 32, MaxIdleConnsPerHost: 32}
	client := &http.Client{Transport: transport}
	ctx, cancel := context.WithCancel(t.Context())
	var workers sync.WaitGroup
	var refused, admitted atomic.Int64
	failures := make(chan error, 1)
	fail := func(err error) {
		select {
		case failures <- err:
		default:
		}
	}
	for range 32 {
		workers.Go(func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/oauth/introspect", nil)
			if err != nil {
				fail(err)
				return
			}
			// Parsing a malformed bearer is cheap. The pre-verification bucket must still
			// charge it, without a signature check or a database query for each admitted call.
			req.Header.Set("Authorization", "Bearer not-a-jws")
			for ctx.Err() == nil {
				res, err := client.Do(req)
				if err != nil {
					if ctx.Err() == nil {
						fail(err)
					}
					return
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil {
					if ctx.Err() == nil {
						fail(err)
					}
					return
				}
				var answer errorBody
				if err := json.Unmarshal(body, &answer); err != nil {
					fail(fmt.Errorf("introspection answered %d with invalid JSON: %w", res.StatusCode, err))
					return
				}
				switch {
				case res.StatusCode == http.StatusUnauthorized && answer.Code == "ACCOUNT_TOKEN_INVALID":
					admitted.Add(1)
				case res.StatusCode == http.StatusTooManyRequests && answer.Code == "RATE_LIMITED" && res.Header.Get("Retry-After") == "1":
					refused.Add(1)
				default:
					fail(fmt.Errorf("introspection answered %d code=%q Retry-After=%q", res.StatusCode, answer.Code, res.Header.Get("Retry-After")))
					return
				}
			}
		})
	}
	t.Cleanup(func() {
		cancel()
		workers.Wait()
		transport.CloseIdleConnections()
	})
	stillExhausted := func() {
		t.Helper()
		before := refused.Load()
		testwait.Until(t, "ongoing introspection 429 RATE_LIMITED responses", func() (string, bool) {
			select {
			case err := <-failures:
				t.Fatal(err)
			default:
			}
			return fmt.Sprintf("admitted=%d refused=%d", admitted.Load(), refused.Load()), refused.Load() > before
		})
	}
	stillExhausted()

	// Keep the flood running, and observe more real 429s before and after the controls.
	// Stopping at the first refusal lets a shared account bucket refill and hides the bug.
	controlTransport := &http.Transport{}
	t.Cleanup(controlTransport.CloseIdleConnections)
	control := &http.Client{Transport: controlTransport}
	request, err := http.NewRequest(http.MethodGet, base+"/v1/pending?approver="+url.QueryEscape(ada), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+dispatchToken)
	res, err := control.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), *pending.RecordID) {
		t.Fatalf("healthy approval relay under exhaustion = %d %s, want 200 with the pending record", res.StatusCode, body)
	}
	stillExhausted()

	browser := ciphertest.NewBrowser(t, base, controlTransport, f.issuer)
	browser.Check = func(t *testing.T, req *http.Request, res ciphertest.Response) {
		if res.Status == http.StatusTooManyRequests || res.Status >= 500 {
			t.Fatalf("%s %s during introspection exhaustion = %d %s", req.Method, req.URL.Path, res.Status, res.Body)
		}
		stillExhausted()
	}
	browser.SignIn(t, *pending.RecordID, ciphertest.Person(ada))
	browser.Decide(t, *pending.RecordID, true)
	state := pods.State(pod, pending.RequestID)
	if state.State != "granted" || state.GrantID == nil {
		t.Fatalf("approved request = %+v, want a granted request", state)
	}
	if values := pods.Values(pod, *state.GrantID); values[approvalSecretName] != approvalSecretValue {
		t.Fatalf("approved grant did not release its value")
	}
	status := browser.Get(t, "/signin/status")
	var signedIn signInStatus
	if status.Status != http.StatusOK || json.Unmarshal([]byte(status.Body), &signedIn) != nil || signedIn.LastSignInAt == nil || signedIn.LastDecisionAt == nil {
		t.Fatalf("healthy sign-in status under exhaustion = %d %s, want the sign-in and decision times", status.Status, status.Body)
	}
	if logout := browser.FromPage(t, "/signin/logout", url.Values{"next": {"/approve/" + *pending.RecordID}}); logout.Status != http.StatusOK {
		t.Fatalf("logout under exhaustion = %d %s, want 200", logout.Status, logout.Body)
	}
	requireSignInRedirect(t, f.issuer, browser.Get(t, "/approve/"+*pending.RecordID), "the logged-out browser")
	stillExhausted()
}
