package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestBrokerTokensAreCheckedOnAReplacedConnection(t *testing.T) {
	t.Parallel()
	const token = "access-token-replaced-connection"
	for _, row := range []struct {
		name          string
		replace, late bool
	}{
		{name: "a connection replaced after the hook was registered", replace: true},
		{name: "a connection replaced before the hook was registered", replace: true, late: true},
		{name: "a hook run on the same connection keeps the store's handle"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := ciphertokentest.NewStubBroker(t)
			caller := ciphertokentest.NewCaller(t)
			broker.Says(token, sessionAnswer("ses_replaced", "person@example.com", caller.JKT()))
			accountFile := filepath.Join(t.TempDir(), "account-token")
			if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
				t.Fatalf("write the listener's own account token: %v", err)
			}
			logs := &cmdtest.LockedBuffer{}
			logger := logging.NewWithWriter("test-machine", logs)
			client := setupPublishTestClient(t)
			tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
			if err := tokens.open(t.Context(), client.Connection(), 1); err != nil {
				t.Fatalf("open the spent-proof bucket: %v", err)
			}
			handler := apiAuth(listenerAPIAuth{brokers: tokens, logger: logger}, noContent)
			built := tokens.verifier.Load()
			began := time.Now()
			kept := listenerBrokerTokensOver(t, broker.Server.URL, tokens.proofs, func(o *ciphertoken.Options) {
				o.Now = func() time.Time { return began }
			}).verifier.Load()
			tokens.verifier.Store(kept)
			present := func(request *http.Request, want int, what string) {
				t.Helper()
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request.Clone(t.Context()))
				if recorder.Code != want {
					t.Fatalf("%s = %d %s, want %d:\n%s", what, recorder.Code, recorder.Body, want, logs.String())
				}
			}
			newProof := func() *http.Request {
				return brokerTokenRequest(t, caller, http.MethodGet, "/v1/sessions", token, "")
			}
			saved := newProof()
			present(saved, http.StatusNoContent, "a valid token with a new proof before anything happened to the connection")
			asked, handle := broker.Count(), tokens.proofs.handle.Load()

			if !row.late {
				tokens.follow(t.Context(), client, logger)
			}
			if row.replace {
				closed, hooked := client.Connection(), client.HookedConnectionEvents()
				closed.Close()
				testwait.Until(t, "the client to replace its closed connection and run its reconnect hooks", func() (uint64, bool) {
					current, runs := client.ConnectedConn(), client.HookedConnectionEvents()
					return runs, current != nil && current != closed && runs > hooked
				})
			} else if err := tokens.reconnect(t.Context(), client.Connection()); err != nil {
				t.Fatalf("the hook on the connection the store opened on = %v, want nil", err)
			}
			if row.late {
				tokens.follow(t.Context(), client, logger)
			}
			if moved := tokens.proofs.handle.Load() != handle; moved != row.replace {
				t.Fatalf("the store's handle was opened again: %t, want %t", moved, row.replace)
			}
			if current := tokens.proofs.handle.Load().Conn(); current != client.Connection() {
				t.Fatalf("the store's handle is on connection %p, want the client's own %p", current, client.Connection())
			}
			present(newProof(), http.StatusNoContent, "a valid token with a new proof on the client's current connection")
			if again := broker.Count(); again != asked {
				t.Fatalf("the broker was asked %d more times about a token it had answered for, want its kept answer used", again-asked)
			}
			if tokens.verifier.Load() != kept {
				t.Fatal("the verifier was replaced, and its introspection cache, limiter and gauge with it")
			}
			present(saved, http.StatusUnauthorized, "the proof used before the hook ran, presented again after it")
			if _, err := built.Verify(t.Context(), newProof()); err != nil {
				t.Fatalf("the verifier the start built refused a valid token with a new proof: %v", err)
			}
		})
	}
}

type movedDuringCreate struct {
	jetstream.KeyValue
	move func()
}

func (k *movedDuringCreate) Create(context.Context, string, []byte, ...jetstream.KVCreateOpt) (uint64, error) {
	k.move()
	return 1, nil
}

func TestAProofRecordedWhileTheStoreMovesKeepsItsOwnHandle(t *testing.T) {
	t.Parallel()
	recording, current := &movedDuringCreate{}, &movedDuringCreate{}
	proofs := newSpentProofs(bus.NewKeyValue(lostCreate{}, recording, nil))
	recording.move = func() {
		kv := bus.NewKeyValue(lostCreate{}, current, nil)
		proofs.handle.Store(&kv)
	}
	spend := &proofSpend{}
	spent, err := proofs.CheckAndSetDPoPProofUsed(withProofSpend(t.Context(), spend), "jti-recorded-during-a-move", "", "", http.MethodGet, listenerBrokerOrigin+"/v1/sessions", time.Time{})
	if err != nil || spent {
		t.Fatalf("record a proof while the store moves = (%t, %v), want (false, nil)", spent, err)
	}
	if proofs.handle.Load().WatchHandle() != current {
		t.Fatal("the store did not move while the proof was recorded")
	}
	if spend.kv.WatchHandle() != recording {
		t.Fatal("the proof is given back on the store's new handle, want the one that recorded it")
	}
}

func tokenStoreProcessEnv(t *testing.T, broker *ciphertokentest.StubBroker) []string {
	t.Helper()
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	return []string{
		EnvBrokerURL + "=" + broker.Server.URL,
		EnvBrokerAccountTokenFile + "=" + accountFile,
		EnvPublicURL + "=" + listenerBrokerOrigin,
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
	broker.Says(token, sessionAnswer(sessionID, "person@example.com", caller.JKT()))
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), url, machineID,
		append(tokenStoreProcessEnv(t, broker), "ENVOY_INSTANCE_ID=pod-"+machineID)...)
	listener.waitHealthy(t)
	signed := func() *http.Request {
		return caller.Signed(t, http.MethodPost, listenerBrokerOrigin+publish, token)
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

type lostCreate struct {
	nats.KeyValue
	code nats.ErrorCode
}

func (lostCreate) Bucket() string { return bus.DPoPProofBucket }

func (k lostCreate) Create(string, []byte) (uint64, error) {
	return 0, &nats.APIError{Code: http.StatusBadRequest, ErrorCode: k.code, Description: "wrong last sequence"}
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
	broker.Says(token, sessionAnswer("ses_credential_refused", "person@example.com", caller.JKT()))
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID,
		append(tokenStoreProcessEnv(t, broker), bus.NkeySeedEnvVar+"="+seed, "ENVOY_INSTANCE_ID=pod-"+machineID)...)
	listener.waitHealthy(t)
	used, usedAt := caller.Signed(t, http.MethodPost, listenerBrokerOrigin+path, token), time.Now()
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
		code, response, requestErr := presentSigned(recovered, listener.port, caller.Signed(t, http.MethodPost, listenerBrokerOrigin+path, token), body)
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
