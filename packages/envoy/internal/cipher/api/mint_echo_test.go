package api_test

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// TestAMintFailureEchoingTheRefreshTokenReachesNeitherTheSessionNorTheLog: the real Google login
// minter, against a token endpoint that echoes the refresh token in a status line Go's HTTP client
// refuses, answers the session 502 MINT_FAILED, and neither that answer nor the broker's mint
// failure line quotes the refresh token. The minter retries as the broker's does, waiting no real
// time, so the error that reaches both is the last of its three attempts'.
func TestAMintFailureEchoingTheRefreshTokenReachesNeitherTheSessionNorTheLog(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
	const canary = "refresh-token-canary-77d2"
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil || request.ParseForm() != nil {
					return
				}
				_, _ = conn.Write([]byte("HTTP/1.1 " + request.PostForm.Get("refresh_token") + " OK\r\nContent-Length: 0\r\n\r\n"))
			}()
		}
	}()
	logged := policytest.CaptureLog(t)
	// retry waits no real time: the row is about what the failure quotes, not the backoff.
	retry := &secrets.Retry{Sleep: func(context.Context, time.Duration) error { return nil }}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Machine.Minters = map[string]requests.Minter{
			policy.TypeGoogleLogin: secrets.GoogleLogin{TokenURL: "http://" + listener.Addr().String(), Retry: retry}.Mint,
		}
	})
	value := `{"type":"authorized_user","client_id":"client-id","client_secret":"` + "client-secret" + `","refresh_token":"` + canary + `"}`
	ts.Secrets.Put(policytest.TypeSecret("ECHOED_LOGIN", testApprover, policy.TierAgent, policy.TypeGoogleLogin, value))
	if status, body := ts.sessionReread(t, "ECHOED_LOGIN"); status != http.StatusOK {
		t.Fatalf("reread ECHOED_LOGIN = %d %s", status, body)
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "read login", "ECHOED_LOGIN"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %s, want an automatic grant", body)
	}
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	if status != http.StatusBadGateway || decode[wireError](t, body).Code != "MINT_FAILED" {
		t.Fatalf("POST values = %d %s, want 502 MINT_FAILED", status, body)
	}
	if strings.Contains(string(body), canary) {
		t.Fatal("the session's MINT_FAILED answer quotes the refresh token")
	}
	if !strings.Contains(logged.String(), requests.MintFailedMessage) {
		t.Fatalf("no %q line was logged", requests.MintFailedMessage)
	}
	if strings.Contains(logged.String(), canary) {
		t.Fatal("the broker's log quotes the refresh token")
	}
}
