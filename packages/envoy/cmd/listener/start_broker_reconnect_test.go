package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func tokenStoreProcessEnv(t *testing.T, broker *ciphertokentest.StubBroker) []string {
	t.Helper()
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	return []string{
		callers.EnvBrokerURL + "=" + broker.Server.URL,
		callers.EnvBrokerAccountTokenFile + "=" + accountFile,
		callers.EnvPublicURL + "=" + callerstest.Origin,
	}
}

func presentSigned(ctx context.Context, port int, signed *http.Request, body string) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, signed.Method, "http://127.0.0.1:"+strconv.Itoa(port)+signed.URL.Path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, string(answer), err
}

func awaitMainConnection(t *testing.T, listener *listenerProcess, message string) {
	t.Helper()
	waitReconnectOutput(t, listener, 0, "its main connection to log "+message, func(line string) bool {
		return strings.Contains(line, message) && strings.Contains(line, `"envoy-listener pod-`)
	})
}

func TestBrokerTokensAreServedAfterTheServerClosedTheListenersConnection(t *testing.T) {
	t.Parallel()
	const (
		machineID    = "box-connection-closed"
		sessionID    = "ses_connection_closed"
		token        = "access-token-connection-closed"
		publish      = "/v1/messages/publish"
		body         = `{"topic":"notifications.team.connection-closed","source":"agent","source_session":"` + sessionID + `","message":"hello"}`
		servedWithin = 15 * time.Second
	)
	server, url := testnats.StartConfig(t, "max_payload: 1048576\n", []string{"-js"}, true)
	bustest.ProvisionURL(t, url, 1)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, callerstest.SessionAnswer(sessionID, "person@example.com", caller.JKT()))
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), url, machineID,
		append(tokenStoreProcessEnv(t, broker), "ENVOY_INSTANCE_ID=pod-"+machineID)...)
	listener.waitHealthy(t)
	signed := func() *http.Request {
		return caller.Signed(t, http.MethodPost, callerstest.Origin+publish, token)
	}

	used, usedAt := signed(), time.Now()
	if status, answer, err := presentSigned(testwait.Context(t), listener.port, used, body); err != nil || status != http.StatusOK {
		t.Fatalf("a broker token's request before the fault = %d %s (%v), want 200:\n%s", status, answer, err, listener.Output.String())
	}

	if err := server.Reload(t, "max_payload: 65536\n"); err != nil {
		t.Fatalf("lower the server's max_payload: %v", err)
	}
	tooLarge := `{"topic":"notifications.team.connection-closed","source":"agent","source_session":"` + sessionID + `","message":"` + strings.Repeat("x", 100_000) + `"}`
	status, answer, err := presentSigned(testwait.Context(t), listener.port, signed(), tooLarge)
	t.Logf("the message past the lowered limit = %d %.300s (%v)", status, answer, err)
	awaitMainConnection(t, listener, "envoy nats connection closed")
	awaitMainConnection(t, listener, "envoy nats recovery successful")

	recovered, cancel := context.WithTimeout(t.Context(), servedWithin)
	defer cancel()
	if !testwait.Holds(servedWithin, 200*time.Millisecond, func() bool {
		status, answer, err = presentSigned(recovered, listener.port, signed(), body)
		return err == nil && status == http.StatusOK
	}) {
		t.Fatalf("no broker token's request with a new proof was served within %s after the connection was replaced: last answer = %d %s (%v):\n%s",
			servedWithin, status, answer, err, listener.Output.String())
	}
	status, answer, err = presentSigned(testwait.Context(t), listener.port, used, body)
	if age := time.Since(usedAt); age >= ciphertoken.ProofClockSkew {
		t.Fatalf("the used proof was %s old when it was presented again, want under %s: past that its age alone refuses it", age, ciphertoken.ProofClockSkew)
	}
	if err != nil || status != http.StatusUnauthorized {
		t.Fatalf("the proof used before the connection closed, presented again = %d %s (%v), want 401 as a replay", status, answer, err)
	}
}

func waitReconnectOutput(t *testing.T, listener *listenerProcess, from int, what string, match func(string) bool) string {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		output := listener.Output.String()
		for line := range strings.SplitSeq(output[from:], "\n") {
			if match(line) {
				return line, true
			}
		}
		select {
		case <-listener.Exited:
			t.Fatalf("listener exited before %s:\n%s", what, output)
		default:
		}
		return output[from:], false
	})
}

func TestBrokerTokensAreServedAfterTheServerRefusedTheListenersCredential(t *testing.T) {
	t.Parallel()
	const (
		machineID    = "box-credential-refused"
		token        = "access-token-credential-refused"
		path         = "/v1/messages/publish"
		body         = `{"topic":"notifications.team.credential-refused","source":"agent","source_session":"ses_credential_refused","message":"still served"}`
		servedWithin = 15 * time.Second
	)
	seed, public := testnats.User(t)
	user := testnats.GrantedUser{Public: public, Grant: entryGrant(t, natsgrant.KindListener, machineID)}
	_, sparePublic := testnats.User(t)
	spare := testnats.GrantedUser{Public: sparePublic, Grant: user.Grant}
	granted := testnats.StartGranted(t, user, spare)
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, callerstest.SessionAnswer("ses_credential_refused", "person@example.com", caller.JKT()))
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID,
		append(tokenStoreProcessEnv(t, broker), bus.NkeySeedEnvVar+"="+seed, "ENVOY_INSTANCE_ID=pod-"+machineID)...)
	listener.waitHealthy(t)
	used, usedAt := caller.Signed(t, http.MethodPost, callerstest.Origin+path, token), time.Now()
	if status, answer, err := presentSigned(testwait.Context(t), listener.port, used, body); err != nil || status != http.StatusOK {
		t.Fatalf("a broker token's request before the fault = %d %s (%v), want 200:\n%s", status, answer, err, listener.Output.String())
	}
	granted.Regrant(t, spare)
	awaitMainConnection(t, listener, "envoy nats reconnect attempt failed")
	recovered, cancel := context.WithTimeout(t.Context(), servedWithin)
	defer cancel()
	granted.Regrant(t, user, spare)
	var status int
	var answer string
	var err error
	if !testwait.Holds(servedWithin, 200*time.Millisecond, func() bool {
		code, response, requestErr := presentSigned(recovered, listener.port, caller.Signed(t, http.MethodPost, callerstest.Origin+path, token), body)
		err = requestErr
		if requestErr != nil {
			return false
		}
		status, answer = code, response
		if status != http.StatusOK {
			return false
		}
		for line := range strings.SplitSeq(listener.Output.String(), "\n") {
			if strings.Contains(line, "envoy nats reconnected") &&
				strings.Contains(line, `"envoy-listener pod-`+machineID+`"`) {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("no broker token's request with a new proof was served within %s after the credential was restored: last HTTP answer = %d %s, last request error = %v:\n%s",
			servedWithin, status, answer, err, listener.Output.String())
	}
	status, answer, err = presentSigned(testwait.Context(t), listener.port, used, body)
	if age := time.Since(usedAt); age >= ciphertoken.ProofClockSkew {
		t.Fatalf("the used proof was %s old when it was presented again, want under %s: past that its age alone refuses it", age, ciphertoken.ProofClockSkew)
	}
	if err != nil || status != http.StatusUnauthorized {
		t.Fatalf("the proof used before the refusal, presented again = %d %s (%v), want 401 as a replay", status, answer, err)
	}
}
