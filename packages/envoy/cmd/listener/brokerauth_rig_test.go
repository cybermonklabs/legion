package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSpentProofsRefuseAProofTheBucketAlreadyHolds(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	open := func() *spentProofs {
		kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, js, &natsgo.KeyValueConfig{
			Bucket: bus.DPoPProofBucket, TTL: spentProofRetention, Storage: natsgo.FileStorage, Replicas: 1,
		})
		if err != nil {
			t.Fatalf("open %s: %v", bus.DPoPProofBucket, err)
		}
		return newSpentProofs(kv)
	}
	first, second := open(), open()
	ctx := testwait.Context(t)
	expiry := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	used, err := first.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/send", expiry)
	if err != nil || used {
		t.Fatalf("the first sight of a proof = (%t, %v), want (false, nil)", used, err)
	}
	used, err = second.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/send", expiry)
	if err != nil || !used {
		t.Fatalf("the same proof at the other listener = (%t, %v), want (true, nil)", used, err)
	}
	used, err = second.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/publish", expiry)
	if err != nil || used {
		t.Fatalf("the same jti on another target URI = (%t, %v), want (false, nil)", used, err)
	}
	status, err := first.handle.Load().Status()
	if err != nil {
		t.Fatalf("read the bucket's status: %v", err)
	}
	if status.TTL() != spentProofRetention {
		t.Fatalf("the bucket's TTL = %s, want %s", status.TTL(), spentProofRetention)
	}
}

func TestBrokerTokensRefuseABusWithNoJetStream(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "", nil, true)
	conn, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatalf("connect to a bus with no JetStream: %v", err)
	}
	t.Cleanup(conn.Close)

	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        "https://broker.example",
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           listenerBrokerOrigin,
	})
	err = tokens.open(t.Context(), conn, 1)
	if err == nil {
		t.Fatal("a listener took broker tokens on a bus with no JetStream")
	}
	if !strings.Contains(err.Error(), EnvBrokerURL) || !strings.Contains(err.Error(), bus.DPoPProofBucket) {
		t.Fatalf("the refusal = %q, want it to name %s and %s", err, EnvBrokerURL, bus.DPoPProofBucket)
	}
	if tokens.verifier.Load() != nil {
		t.Fatal("the credential is live after its bucket could not be opened")
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Authorization", "DPoP some-access-token")
	apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logtest.Buffer{})},
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })).
		ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}

func brokerProcessEnv(t *testing.T, broker *ciphertokentest.StubBroker) []string {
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

func signedListenerCall(t *testing.T, port int, caller *ciphertokentest.Caller, token, path, body string) (int, string, string) {
	t.Helper()
	signed := caller.Signed(t, http.MethodPost, listenerBrokerOrigin+path, token)
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to POST %s: %v", path, err)
	}
	return response.StatusCode, response.Header.Get("Retry-After"), string(answer)
}

func requireLiveAndStarting(t *testing.T, listener *listenerProcess, while string) {
	t.Helper()
	select {
	case <-listener.Exited:
		output := listener.Output.String()
		t.Fatalf("the listener exited while %s, with %s; its last line was %q:\n%s",
			while, listener.Cmd.ProcessState, lastOutputLine(output), output)
	default:
	}
	if status, body := callListener(t, listener.port, http.MethodGet, "/healthz", ""); status != http.StatusServiceUnavailable || !strings.Contains(body, `"status":"starting"`) {
		t.Fatalf("/healthz while %s = %d %s, want 503 starting:\n%s", while, status, body, listener.Output.String())
	}
	if status, body := callListener(t, listener.port, http.MethodGet, "/livez", ""); status != http.StatusNoContent {
		t.Fatalf("/livez while %s = %d %s, want 204:\n%s", while, status, body, listener.Output.String())
	}
}

// The spent-proof bucket's open follows the start's rule for a NATS that does not answer. A
// listener configured to take broker access tokens whose open of the bucket draws no answer (the
// lookup of its stream dropped by testnats.UnansweredRelay, as a member leaves it unanswered while
// its leader changes) stays up past the start's hang guard, logs that the open failed and tries
// it again (openSpentProofBucket), and answers /healthz 503 "starting" and /livez 204 throughout.
// Once the relay passes the lookup, a later try opens the bucket and the listener is ready.
// It catches a start that exits 1 at the guard, which ends the open after 36 s.
func TestAListenerWhoseSpentProofBucketDoesNotAnswerWaitsForItThenServes(t *testing.T) {
	t.Parallel()
	const (
		machineID = "box-dpop-unanswered"
		openGuard = 36 * time.Second
	)
	stream := "KV_" + bus.DPoPProofBucket
	_, uri := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO."+stream)
	relay.Arm(1 << 30)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), relay.URL(), machineID,
		append(brokerProcessEnv(t, ciphertokentest.NewStubBroker(t)), "ENVOY_INSTANCE_ID=pod-dpop-unanswered")...)

	const while = "its spent-proof bucket's open drew no answer"
	failedOpen := func(record map[string]any) bool {
		return record["level"] == "WARN" && record["bucket"] == bus.DPoPProofBucket && record["retry_in"] == startRetry.String() &&
			strings.Contains(fmt.Sprint(record["error"]), stream+" STREAM.INFO")
	}
	const openWindow = openGuard + 30*time.Second
	if !testwait.Holds(openWindow, 500*time.Millisecond, func() bool {
		if countRecords(listener, "spent-proof bucket open failed; retrying", failedOpen) > 0 {
			return true
		}
		requireLiveAndStarting(t, listener, while)
		return false
	}) {
		t.Fatalf("the listener logged no failed open of %s naming its unanswered lookup within %s:\n%s",
			bus.DPoPProofBucket, openWindow, listener.Output.String())
	}
	requireLiveAndStarting(t, listener, while)
	if dropped := relay.Sent(); dropped == 0 {
		t.Fatalf("the relay dropped no lookup of %s, so nothing left the open unanswered:\n%s", stream, listener.Output.String())
	}

	relay.Arm(0)
	listener.waitHealthy(t)
	conn, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatalf("connect to the listener's NATS: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.StreamInfo(stream); err != nil {
		t.Fatalf("the listener is ready and the spent-proof bucket's stream %s answers %v, want it opened", stream, err)
	}
}

type spentProofRefusedListener struct {
	listener *listenerProcess
	granted  *testnats.Granted
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
	lookup   string
}

func startSpentProofRefusedListener(t *testing.T, machineID, sessionID, token string) *spentProofRefusedListener {
	t.Helper()
	stream := "KV_" + bus.DPoPProofBucket
	rig := &spentProofRefusedListener{lookup: "$JS.API.STREAM.INFO." + stream}
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, machineID)
	if !slices.Contains(grant.Publish.Allow, rig.lookup) {
		t.Fatalf("the listener's grant does not carry %s: %q", rig.lookup, grant.Publish.Allow)
	}
	grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool {
		return strings.Contains(subject, stream) || strings.HasPrefix(subject, "$KV."+bus.DPoPProofBucket+".")
	})
	rig.granted = testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	bustest.ProvisionURL(t, rig.granted.AdminURL, 1)
	rig.broker = ciphertokentest.NewStubBroker(t)
	rig.caller = ciphertokentest.NewCaller(t)
	rig.broker.Says(token, sessionAnswer(sessionID, "ada@example.com", rig.caller.JKT()))
	rig.listener = startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), rig.granted.URL(), machineID,
		append(brokerProcessEnv(t, rig.broker), "NATS_NKEY_SEED="+seed, "ENVOY_INSTANCE_ID=pod-"+machineID)...)
	return rig
}

func (r *spentProofRefusedListener) refusals() []map[string]any {
	return linesIn(r.listener.Output.String(), spentProofBucketRefusedLine,
		map[string]any{"level": "ERROR", "bucket": bus.DPoPProofBucket, "grant": listenerGrant, "subject": r.lookup})
}

// The spent-proof bucket's open follows the rule a durable the grant refuses follows
// (TestAListenerWhoseGrantRefusesItsDurablesCreateStaysLiveAndUnready). A listener configured to
// take broker access tokens whose NATS grant does not carry the bucket stays up and not ready,
// /livez 204 and /healthz 503 "starting", and tries the open again (openSpentProofBucket), naming
// the refusal at ERROR at each try with the refused subject and the server's text, after a wait of
// 1 s and then 2 s (refusedBackoff). It catches a start that exits 1 at the refusal.
func TestAListenerWhoseGrantRefusesItsSpentProofBucketStaysUnready(t *testing.T) {
	t.Parallel()
	rig := startSpentProofRefusedListener(t, "box-dpop-refused", "ses_dpop_refused", "access-token-the-refused-listener-never-sees")
	const while = "the NATS grant refused its spent-proof bucket"
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		if len(rig.refusals()) >= 2 {
			return true
		}
		requireLiveAndStarting(t, rig.listener, while)
		return false
	}) {
		t.Fatalf("the listener named the refused open of %s %d times at ERROR within 30 s, want it named at each try:\n%s",
			bus.DPoPProofBucket, len(rig.refusals()), rig.listener.Output.String())
	}
	for index, wait := range []string{"1s", "2s"} {
		if record := rig.refusals()[index]; record["retry_in"] != wait || !strings.Contains(fmt.Sprint(record["error"]), `Permissions Violation for Publish to "`+rig.lookup+`"`) {
			t.Fatalf("refusal %d = %v, want retry_in %s and the server's violation of %s", index+1, record, wait, rig.lookup)
		}
	}
	requireLiveAndStarting(t, rig.listener, while)
}

// A broker-token request presented while the spent-proof bucket is not open is answered 503
// "service starting" and is not taken. The listener's grant refuses the bucket, so the start waits
// at its open (openSpentProofBucket) and /v1's gate stays closed, since the bucket opens before the
// gate. A token the broker would admit, presented once the start has named the refusal, is
// answered by the closed gate ahead of apiAuth (v1API, startingGate.ahead), before any credential
// is read: the broker is never asked about it, brokerTokens.verify never sees it, and no spent
// proof is recorded, so no proof is accepted without the check that refuses one another replica
// already spent.
func TestABrokerTokenPresentedBeforeTheSpentProofBucketOpensIsAnsweredStartingAndNotTaken(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_dpop_replay"
		token     = "access-token-presented-while-the-bucket-is-refused"
		path      = "/v1/interests/subscribe"
	)
	rig := startSpentProofRefusedListener(t, "box-dpop-replay", sessionID, token)
	const while = "its spent-proof bucket was not open"
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		if len(rig.refusals()) > 0 {
			return true
		}
		requireLiveAndStarting(t, rig.listener, while)
		return false
	}) {
		t.Fatalf("the listener named no refused open of %s within 30 s, so its bucket's state is not known:\n%s",
			bus.DPoPProofBucket, rig.listener.Output.String())
	}

	status, _, body := signedListenerCall(t, rig.listener.port, rig.caller, token, path, `{"session_id":"`+sessionID+`","topics":[]}`)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, "service starting") {
		t.Fatalf("a broker-token request while %s = %d %s, want 503 service starting:\n%s", while, status, body, rig.listener.Output.String())
	}
	if asked := rig.broker.Count(); asked != 0 {
		t.Fatalf("the listener asked the broker %d times about a token presented while %s, want never: it took the token without the spent-proof check:\n%s",
			asked, while, rig.listener.Output.String())
	}
	waitFor(t, "the listener to log the closed /v1 gate's refusal of the request", func() bool {
		return len(linesIn(rig.listener.Output.String(), "request refused while starting", map[string]any{"gate": "v1", "path": path})) == 1
	})
	if judged := linesIn(rig.listener.Output.String(), "listener: broker token rejected", map[string]any{"path": path}); len(judged) != 0 {
		t.Fatalf("the listener judged the broker token presented while %s (%v), want the closed gate to answer before any credential is read", while, judged)
	}
	admin, err := natsgo.Connect(rig.granted.AdminURL)
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream as the admin: %v", err)
	}
	stream := "KV_" + bus.DPoPProofBucket
	if info, err := js.StreamInfo(stream); err == nil && info.State.Msgs != 0 {
		t.Fatalf("the spent-proof bucket holds %d records, want none: no proof was accepted", info.State.Msgs)
	} else if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("read the spent-proof bucket's stream %s: %v", stream, err)
	}
	requireLiveAndStarting(t, rig.listener, while)
}
