package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestExactSessionTaskRejectsBeforeReadingTheRegistry(t *testing.T) {
	t.Parallel()
	const path = "/v1/messages/task"
	const body = `{"source_session":"ses_sender","target_session":"ses_target","call_id":"call_exact","message":"Do the scoped work."`
	logger := logging.New("exact-session-task")
	handler := sendTaskHandler(&listenerDeps{}, logger)
	for _, tc := range []struct {
		name   string
		more   string
		caller string
		want   int
	}{
		{"absent", `}`, "ses_sender", http.StatusBadRequest},
		{"empty", `,"delivery":""}`, "ses_sender", http.StatusBadRequest},
		{"invalid", `,"delivery":"steer"}`, "ses_sender", http.StatusBadRequest},
		{"null", `,"delivery":null}`, "ses_sender", http.StatusBadRequest},
		{"unbound", `,"delivery":"task"}`, "ses_other", http.StatusForbidden},
		{"no broker session", `,"delivery":"task"}`, "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body+tc.more))
			if tc.caller != "" {
				req = req.WithContext(withBrokerCaller(req.Context(), ciphertoken.Caller{Session: tc.caller}))
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("task status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestExactSessionTaskRequiresBrokerEnrollment(t *testing.T) {
	rig := newEdgeRigServing(t, nil)
	rig.deps.taskMachine = "test-machine"
	broker := ciphertest.NewRig(t, ciphertest.WithDelegationAccounts())
	handler := exactTaskBrokerHandler(t, rig, broker)
	ctx := testwait.Context(t)
	receiver := ciphertest.DelegationSubject{
		Session: uuid.NewString(), Account: ciphertest.DelegationOtherAccount, PodUID: uuid.NewString(),
		Registrar: ciphertest.DelegationOtherDaemonAccount, Key: ciphertest.NewSigningKey(t), Generation: 1,
	}
	if status, body := broker.RegisterDelegationSubject(t, receiver); status != http.StatusOK {
		t.Fatalf("enroll recipient: %d %s", status, body)
	}
	token := ciphertest.TokenForm(t, broker.URL, receiver.Key,
		ciphertest.PodExchangeForm(broker.MintSubjectToken(t, receiver.Account, receiver.PodUID), receiver.Session))
	if token.Status != http.StatusOK || token.AccessToken == "" {
		t.Fatalf("exchange the recipient credential: %d %s", token.Status, token.Body)
	}
	recipient := receiver.Session
	recipientCaller := ciphertokentest.NewCallerWith(t, receiver.Key)
	callRecipient := func(path string, body any) *httptest.ResponseRecorder {
		data, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
			return httptest.NewRecorder()
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, brokerTokenRequest(t, recipientCaller, http.MethodPost, path, token.AccessToken, string(data)))
		return rec
	}
	const instance = "receiver-instance"
	key := sha256.Sum256([]byte(recipient))
	digest := sha256.Sum256(key[:])
	registered := callRecipient("/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: recipient, ClientInstanceID: instance, TaskReceiveKeyHash: hex.EncodeToString(digest[:]),
		SelfSubscribed: true, Capabilities: []string{listenerwire.TaskCapability},
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "receiver-epoch"},
	})
	if registered.Code != http.StatusOK {
		t.Fatalf("register the task recipient: %d %s", registered.Code, registered.Body)
	}
	var frames atomic.Int32
	conn := rig.deps.client.Conn
	sub, err := conn.Subscribe(listenerwire.TaskSubjectPrefix+recipient, func(msg *nats.Msg) {
		frames.Add(1)
		var wake listenerwire.TaskWake
		if err := json.Unmarshal(msg.Data, &wake); err != nil || msg.Reply != "" {
			t.Errorf("invalid task wake: reply %q, error %v", msg.Reply, err)
			return
		}
		request := listenerwire.TaskClaimRequest{
			SessionID: recipient, ClientInstanceID: instance, TaskID: wake.TaskID, ReceiveKey: hex.EncodeToString(key[:]),
		}
		taken := callRecipient(listenerwire.TaskClaimPath, request)
		var frame listenerwire.TaskFrame
		if taken.Code != http.StatusOK || json.Unmarshal(taken.Body.Bytes(), &frame) != nil || frame.ReadOnly {
			t.Errorf("claim receiver task: %d %s", taken.Code, taken.Body)
			return
		}
		receipt := callRecipient(listenerwire.TaskReceiptPath, listenerwire.TaskReceiptRequest{
			TaskClaimRequest: request, OfferID: frame.OfferID, Outcome: listenerwire.TaskAccepted,
		})
		if receipt.Code != http.StatusOK {
			t.Errorf("record receiver receipt: %d %s", receipt.Code, receipt.Body)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	agent := ciphertest.DelegationSubject{
		Session: uuid.NewString(), Account: ciphertest.DelegationOtherAccount, PodUID: uuid.NewString(),
		Registrar: ciphertest.DelegationOtherDaemonAccount, Key: ciphertest.NewSigningKey(t), Generation: 1,
	}
	if status, body := broker.RegisterDelegationSubject(t, agent); status != http.StatusOK {
		t.Fatalf("enroll agent: %d %s", status, body)
	}
	ordinary := ciphertest.DelegationSubject{
		Session: ciphertest.DelegationReservedSession, Account: ciphertest.DelegationReservedAccount,
		PodUID: uuid.NewString(), Key: ciphertest.NewSigningKey(t),
	}
	for _, tc := range []struct {
		name         string
		subject      ciphertest.DelegationSubject
		want, frames int
	}{
		{"registered agent", agent, http.StatusOK, 1},
		{"person-backed session without enrollment", ordinary, http.StatusForbidden, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := tc.subject
			trade := ciphertest.TokenForm(t, broker.URL, pod.Key,
				ciphertest.PodExchangeForm(broker.MintSubjectToken(t, pod.Account, pod.PodUID), pod.Session))
			if trade.Status != http.StatusOK || trade.AccessToken == "" {
				t.Fatalf("exchange the session credential: %d %s", trade.Status, trade.Body)
			}
			proved := broker.Introspect(t, trade.AccessToken)
			if !proved.Active || proved.Session != pod.Session || proved.ProjectScope != ciphertoken.ProjectScopeNamed ||
				proved.Person != ciphertest.DelegationPerson || proved.Thumbprint == "" {
				t.Fatal("the broker did not issue the expected active, bound person-backed token")
			}
			caller := ciphertokentest.NewCallerWith(t, pod.Key)
			body := fmt.Sprintf(`{"source_session":%q,"target_session":%q,"call_id":"enrollment-control","message":"Do the scoped work.","delivery":"task"}`,
				pod.Session, recipient)
			before := frames.Load()
			got := httptest.NewRecorder()
			handler.ServeHTTP(got, brokerTokenRequest(t, caller, http.MethodPost, listenerwire.TaskSendPath, trade.AccessToken, body))
			if got.Code != tc.want {
				t.Errorf("task admission for %s returned %d, want %d: %s", tc.name, got.Code, tc.want, got.Body)
			}
			if delivered := int(frames.Load() - before); delivered != tc.frames {
				t.Errorf("task admission for %s delivered %d frames, want %d", tc.name, delivered, tc.frames)
			}
		})
	}
}

func TestExactSessionTaskFromEnrolledPiReachesNativePi(t *testing.T) {
	if os.Getenv("LEGION_EXACT_TASK_OMP_FIXTURE") != "1" {
		t.Skip("set LEGION_EXACT_TASK_OMP_FIXTURE=1 and LEGION_TEST_OMP to run the listener and real Pi together")
	}
	if os.Getenv("LEGION_TEST_OMP") == "" || os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("LEGION_TEST_OMP and BROKER_TEST_DATABASE_URL are required for the exact-session task fixture")
	}
	_, natsURL := testnats.Start(t)
	transport := newRelayRigUnownedOn(t, relayRigClient(t, natsURL), natsURL, relayPauseFirst, relayPauseMax)
	rig := newEdgeRigServingOn(t, nil, transport, func(relay *sessionRelays) {
		relay.pauseFirst, relay.pauseMax = time.Minute, time.Minute
	})
	rig.deps.taskMachine = "test-machine"
	broker := ciphertest.NewRig(t, ciphertest.WithDelegationAccounts(), ciphertest.WithAccessLifetime(5*time.Minute))
	sender, recipient := uuid.NewString(), uuid.NewString()
	ordinary := ciphertest.DelegationReservedSession
	authority := make(map[string]ciphertest.DelegationClient)
	for _, row := range []struct {
		session, account string
		enrolled         bool
	}{
		{sender, ciphertest.DelegationOtherAccount, true},
		{recipient, ciphertest.DelegationOtherAccount, true},
		{ordinary, ciphertest.DelegationReservedAccount, false},
	} {
		pod := ciphertest.DelegationSubject{
			Session: row.session, Account: row.account, PodUID: uuid.NewString(),
			Registrar: ciphertest.DelegationOtherDaemonAccount, Key: ciphertest.NewSigningKey(t), Generation: 1,
		}
		if row.enrolled {
			if status, reply := broker.RegisterDelegationSubject(t, pod); status != http.StatusOK {
				t.Fatalf("enroll %s: %d %s", row.session, status, reply)
			}
		}
		projected := broker.MintSubjectToken(t, pod.Account, pod.PodUID)
		trade := ciphertest.TokenForm(t, broker.URL, pod.Key, ciphertest.PodExchangeForm(projected, row.session))
		if trade.Status != http.StatusOK || trade.AccessToken == "" {
			t.Fatalf("pod exchange for fixture session %s returned %d", row.session, trade.Status)
		}
		proved := broker.Introspect(t, trade.AccessToken)
		if !proved.Active || proved.Session != row.session || proved.ProjectScope != ciphertoken.ProjectScopeNamed ||
			proved.Person != ciphertest.DelegationPerson || proved.Thumbprint == "" ||
			!slices.Equal(proved.Projects, []string{"OTHER"}) || proved.AgentEnrolled != row.enrolled {
			t.Fatalf("the real broker did not issue the expected credential for session %s (enrolled=%v)", row.session, row.enrolled)
		}
		authority[row.session] = ciphertest.DelegationClient{Key: pod.Key, AccessToken: trade.AccessToken}
		t.Logf("the real broker issued the bound OTHER project credential for %s (enrolled=%v)", row.session, row.enrolled)
	}
	handler := exactTaskBrokerHandler(t, rig, broker)
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		caller := request.Header.Get("X-Fixture-Session")
		if caller == "" {
			caller = filepath.Base(request.URL.Path)
		}
		credential, ok := authority[caller]
		if !ok {
			http.Error(w, "the test has not enrolled this fixture session", http.StatusForbidden)
			return
		}
		proof := ciphertokentest.NewCallerWith(t, credential.Key)
		req := brokerTokenRequest(t, proof, request.Method, request.URL.RequestURI(), credential.AccessToken, string(body))
		handler.ServeHTTP(w, req.WithContext(request.Context()))
	}))
	t.Cleanup(bridge.Close)
	interest, err := bridge.Client().Get(bridge.URL + "/v1/interests/" + sender)
	if err != nil {
		t.Fatal(err)
	}
	interestBody, err := io.ReadAll(interest.Body)
	interest.Body.Close()
	if err != nil || interest.StatusCode != http.StatusNotFound {
		t.Fatalf("before Pi starts, its authenticated interest read is HTTP %d %s (%v), want the missing-row response", interest.StatusCode, interestBody, err)
	}
	dir, err := filepath.Abs("../../../pi-envoy")
	if err != nil {
		t.Fatal(err)
	}
	// The probe waits out the listener's 12 s task budget for a busy recipient.
	timeout := "110000"
	if os.Getenv("LEGION_EXACT_TASK_CONTROL") == "host-switch" {
		timeout = "170000"
	}
	command := exec.CommandContext(t.Context(), "bun", "test", "--timeout", timeout, "extensions/exact-session-task-omp.test.ts")
	command.Dir = dir
	command.Env = append(os.Environ(),
		"LEGION_TEST_EXACT_TASK_LISTENER="+bridge.URL, "LEGION_TEST_NATS_URL="+rig.url,
		"LEGION_TEST_EXACT_TASK_SENDER="+sender, "LEGION_TEST_EXACT_TASK_RECIPIENT="+recipient,
		"LEGION_TEST_EXACT_TASK_UNENROLLED="+ordinary)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("the native Pi task probe: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "1 pass") || strings.Contains(string(output), "skip") {
		t.Fatalf("the native Pi task probe did not exercise one passing row:\n%s", output)
	}
	t.Log(string(output))
}

func exactTaskBrokerHandler(t *testing.T, rig *edgeRig, broker *ciphertest.Rig) http.Handler {
	t.Helper()
	// The task send waits on the listener clock between reads of its receipt.
	rig.deps.clock = clock.Real()
	accountFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountFile, []byte(broker.ListenerToken), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL: broker.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin,
	})
	if err := tokens.open(testwait.Context(t), rig.deps.client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatal(err)
	}
	return apiAuth(listenerAPIAuth{brokers: tokens, logger: rig.harness.config.logger}, rig.mux)
}
