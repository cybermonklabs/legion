package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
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
	grant := entryGrant(t, natsgrant.KindListener, machineID)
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

// A listener configured to take broker access tokens whose NATS grant does not carry the
// spent-proof bucket stays up and not ready,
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
		path      = "/v1/messages/publish"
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

	status, _, body := signedListenerCall(t, rig.listener.port, rig.caller, token, path, `{"topic":"notifications.team.dpop-replay","source":"agent","source_session":"`+sessionID+`","message":"hello"}`)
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

type brokerRig struct {
	deps    *listenerDeps
	handler http.Handler
	open    http.Handler
	daemon  http.Handler
	routes  *http.ServeMux
	broker  *ciphertokentest.StubBroker
	caller  *ciphertokentest.Caller
	logs    *logtest.Buffer
}

func newBrokerRig(t *testing.T) *brokerRig {
	t.Helper()
	client := setupPublishTestClient(t)
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	programs, stopPrograms := context.WithCancel(context.Background())
	t.Cleanup(stopPrograms)
	calls, err := programcalls.New(programs, programcalls.Config{
		Client: client, Clock: clock.Real(), Logger: logger, MachineID: "test-machine", Caller: programCaller,
		Followers: store.OpenListFollowers(programs, client, clock.Real(), logger.Slog(), store.WithAllListTopics()),
	})
	if err != nil {
		t.Fatalf("open the program calls: %v", err)
	}
	deps := &listenerDeps{client: client, legionAgents: newLegionAgentRegistry(agents), programCalls: calls}
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, logger)
	broker := ciphertokentest.NewStubBroker(t)
	tokens := listenerBrokerTokens(t, broker)
	return &brokerRig{
		deps:    deps,
		handler: apiAuth(listenerAPIAuth{brokers: tokens, logger: logger}, routes),
		open:    apiAuth(listenerAPIAuth{logger: logger}, routes),
		daemon:  apiAuth(listenerAPIAuth{token: listenerTestToken, brokers: tokens, logger: logger}, routes),
		routes:  routes,
		broker:  broker,
		caller:  ciphertokentest.NewCaller(t),
		logs:    logs,
	}
}

func (r *brokerRig) agents() *legionagents.Store { return r.deps.legionAgents.state.Load().store }

func (r *brokerRig) call(t *testing.T, handler http.Handler, method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return answeredByTheGiveUp(t, handler, brokerTokenRequest(t, r.caller, method, path, token, body))
}

func answeredByTheGiveUp(t testing.TB, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	return testwait.Receive(t, request.Method+" "+request.URL.Path+" to be answered", answered)
}

func TestNoBrokerTokenWritesTheLegionAgentRegistry(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		bound = "ses_rig_legion_bound"
		other = "ses_rig_legion_other"
		token = "access-token-of-a-legion-session"
	)
	rig.broker.Says(token, sessionAnswer(bound, "ada@example.com", rig.caller.JKT()))
	writes := []struct{ name, path, body string }{
		{"an entry naming another session", "/v1/legion/agents/sessions/" + other,
			legionEntry(other, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")},
		{"an entry naming the token's own session", "/v1/legion/agents/sessions/" + bound,
			legionEntry(bound, "INFRA-204", "tester", "2026-10-26T03:00:00Z")},
		{"a batch", "/v1/legion/agents", `{"entries":[` + legionEntry(other, "INFRA-204", "implementer", "2026-10-26T03:00:00Z") + `]}`},
		{"a project's answering record", "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`},
	}
	const refusedLine = "listener: broker token of a session writes the Legion agent registry"
	for _, write := range writes {
		before := rig.logs.Len()
		refused := rig.call(t, rig.handler, http.MethodPut, token, write.path, write.body)
		if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), bound) {
			t.Fatalf("%s under a broker token of %s: status = %d, body = %s; want 403 naming the session",
				write.name, bound, refused.Code, refused.Body.String())
		}
		var lines []string
		for line := range strings.SplitSeq(rig.logs.String()[before:], "\n") {
			if strings.Contains(line, refusedLine) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], `"token_session":"`+bound+`"`) ||
			!strings.Contains(lines[0], `"path":"`+write.path+`"`) || strings.Contains(lines[0], token) {
			t.Fatalf("%s logged %q, want one refusal line naming %s and %s and not the token", write.name, lines, bound, write.path)
		}
	}
	agents := rig.agents()
	for _, session := range []string{bound, other} {
		if _, err := agents.Entry(testwait.Context(t), session); !errors.Is(err, legionagents.ErrNotFound) {
			t.Fatalf("after the refusals the registry read of %s answered %v, want no entry", session, err)
		}
	}
	if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || found {
		t.Fatalf("after the refusals the project infra's record is found %t (%v), want none", found, err)
	}

	for _, write := range writes {
		request := httptest.NewRequest(http.MethodPut, write.path, strings.NewReader(write.body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+listenerTestToken)
		answer := httptest.NewRecorder()
		rig.daemon.ServeHTTP(answer, request)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s under the daemon's bearer: status = %d, body = %s; want 200", write.name, answer.Code, answer.Body.String())
		}
	}
	if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found {
		t.Fatalf("after the daemon's writes the project infra's record is found %t (%v), want it stored", found, err)
	}
}

func TestTheLegionKeyPolicyDecidesWhoWritesTheRegistryWithoutABrokerToken(t *testing.T) {
	t.Parallel()
	for _, policy := range []legionKeyPolicy{legionKeyObserve, legionKeyEnforce} {
		t.Run(string(policy), func(t *testing.T) {
			t.Parallel()
			rig := newBrokerRig(t)
			rig.deps.legionKeyPolicy = policy
			const (
				daemonToken  = "access-token-of-the-writing-daemon"
				otherToken   = "access-token-of-another-projects-daemon"
				agentToken   = "access-token-of-a-writing-agent"
				agentRefusal = "a secrets-broker access token may not write the Legion agent registry"
			)
			rig.broker.Says(daemonToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
			rig.broker.Says(otherToken, daemonAnswer("SYNTH", "ada@example.com", rig.caller.JKT()))
			rig.broker.Says(agentToken, sessionAnswer("ses_policy_agent", "ada@example.com", rig.caller.JKT()))
			under := func(token string) func(path, body string) *httptest.ResponseRecorder {
				return func(path, body string) *httptest.ResponseRecorder {
					return rig.call(t, rig.handler, http.MethodPut, token, path, body)
				}
			}
			plain := func(handler http.Handler, bearer string) func(path, body string) *httptest.ResponseRecorder {
				return func(path, body string) *httptest.ResponseRecorder {
					request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
					request.Host = "127.0.0.1:9020"
					request.Header.Set("Content-Type", "application/json")
					if bearer != "" {
						request.Header.Set("Authorization", "Bearer "+bearer)
					}
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, request)
					return answer
				}
			}
			agents, enforced := rig.agents(), ""
			if policy == legionKeyEnforce {
				enforced = legionRegistryRefusal
			}
			for i, caller := range []struct {
				name    string
				put     func(path, body string) *httptest.ResponseRecorder
				refusal string
			}{
				{"the shared key", plain(rig.daemon, listenerTestToken), enforced},
				{"no credential", plain(rig.open, ""), enforced},
				{"no credential beside broker tokens", plain(rig.handler, ""), enforced},
				{"an agent's own broker token", under(agentToken), agentRefusal},
				{"the daemon's own broker token", under(daemonToken), ""},
			} {
				refused := caller.refusal != ""
				single, batched := fmt.Sprintf("ses_policy_single_%d", i), fmt.Sprintf("ses_policy_batch_%d", i)
				at := fmt.Sprintf("2026-10-26T04:0%d:00Z", i)
				for _, write := range []struct{ path, body string }{
					{"/v1/legion/agents/sessions/" + single, legionEntry(single, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")},
					{"/v1/legion/agents", `{"entries":[` + legionEntry(batched, "INFRA-204", "tester", "2026-10-26T03:00:00Z") + `]}`},
					{"/v1/legion/projects/infra", fmt.Sprintf(`{"answering":true,"updated_at":%q}`, at)},
				} {
					answer := caller.put(write.path, write.body)
					if refused && (answer.Code != http.StatusForbidden || !strings.Contains(answer.Body.String(), caller.refusal)) {
						t.Errorf("PUT %s under %s: status = %d, body = %s; want 403 with %q", write.path, caller.name, answer.Code, answer.Body.String(), caller.refusal)
					}
					if !refused && answer.Code != http.StatusOK {
						t.Errorf("PUT %s under %s: status = %d, body = %s; want 200", write.path, caller.name, answer.Code, answer.Body.String())
					}
				}
				for _, session := range []string{single, batched} {
					_, err := agents.Entry(testwait.Context(t), session)
					if refused && !errors.Is(err, legionagents.ErrNotFound) {
						t.Errorf("after the refused writes under %s the entry of %s reads %v, want none", caller.name, session, err)
					}
					if !refused && err != nil {
						t.Errorf("after the writes under %s the entry of %s reads %v, want it stored", caller.name, session, err)
					}
				}
				record, found, err := agents.Project(testwait.Context(t), "infra")
				if wrote := found && record.UpdatedAt == at; err != nil || wrote == refused {
					t.Errorf("after the writes under %s the project infra's record is %+v (%v), want it written: %t", caller.name, record, err, !refused)
				}
			}
			const taken = "ses_policy_taken"
			path, ours := "/v1/legion/agents/sessions/"+taken, legionEntry(taken, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
			if answer := under(daemonToken)(path, ours); answer.Code != http.StatusOK {
				t.Fatalf("PUT %s under INFRA's daemon: status = %d, body = %s; want 200", path, answer.Code, answer.Body.String())
			}
			theirs := strings.NewReplacer(`"infra"`, `"synth"`, "INFRA", "SYNTH", "legion-infra-infra", "legion-synth-synth").Replace(ours)
			if answer := under(otherToken)(path, theirs); answer.Code != http.StatusConflict {
				t.Errorf("PUT %s under SYNTH's daemon: status = %d, body = %s; want 409", path, answer.Code, answer.Body.String())
			}
			if entry, err := agents.Entry(testwait.Context(t), taken); err != nil || entry.Issue != "INFRA-204" || entry.LegionProject != "infra" {
				t.Errorf("after SYNTH's daemon wrote it the entry of %s is %+v (%v), want INFRA's unchanged", taken, entry, err)
			}
		})
	}
}

func TestADaemonsBrokerTokenWritesTheRegistryOfItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		daemonToken  = "access-token-of-the-infra-daemon"
		sessionToken = "access-token-of-an-infra-agent"
		own          = "ses_rig_daemon_own"
		other        = "ses_rig_daemon_other"
		foreignIssue = "ses_rig_daemon_foreign_issue"
		agent        = "ses_rig_daemon_agent"
	)
	rig.broker.Says(daemonToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(sessionToken, sessionAnswer(agent, "ada@example.com", rig.caller.JKT()))
	otherEntry := `{"session_id":"` + other + `","legion_project":"acme","issue":"ACME-7","role":"implementer",` +
		`"role_token":"legion-acme-acme-7-implementer","title":"Legion implementer · ACME-7","harness":"omp","started_at":"2026-10-26T03:00:00Z"}`
	for _, write := range []struct {
		name, token, path, body string
		want                    int
	}{
		{"its own project's entry", daemonToken, "/v1/legion/agents/sessions/" + own, legionEntry(own, "INFRA-204", "implementer", "2026-10-26T03:00:00Z"), http.StatusOK},
		{"a batch of its own project's entry", daemonToken, "/v1/legion/agents", `{"entries":[` + legionEntry(own, "INFRA-204", "implementer", "2026-10-26T03:00:00Z") + `]}`, http.StatusOK},
		{"its own project's answering record", daemonToken, "/v1/legion/projects/infra", `{"answering":false,"updated_at":"2026-10-26T04:00:00Z"}`, http.StatusOK},
		{"another project's entry", daemonToken, "/v1/legion/agents/sessions/" + other, otherEntry, http.StatusForbidden},
		{"a batch holding another project's entry", daemonToken, "/v1/legion/agents", `{"entries":[` + otherEntry + `]}`, http.StatusForbidden},
		{"another project's answering record", daemonToken, "/v1/legion/projects/acme", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`, http.StatusForbidden},
		{"its own project's entry of another project's issue", daemonToken, "/v1/legion/agents/sessions/" + foreignIssue, legionEntry(foreignIssue, "ACME-7", "implementer", "2026-10-26T03:00:00Z"), http.StatusBadRequest},
		{"a batch holding its own project's entry of another project's issue", daemonToken, "/v1/legion/agents", `{"entries":[` + legionEntry(foreignIssue, "ACME-7", "implementer", "2026-10-26T03:00:00Z") + `]}`, http.StatusBadRequest},
		{"a session's token writing an entry of that project", sessionToken, "/v1/legion/agents/sessions/" + agent, legionEntry(agent, "INFRA-204", "tester", "2026-10-26T03:00:00Z"), http.StatusForbidden},
	} {
		if answer := rig.call(t, rig.handler, http.MethodPut, write.token, write.path, write.body); answer.Code != write.want {
			t.Errorf("%s: status = %d, body = %s; want %d", write.name, answer.Code, answer.Body.String(), write.want)
		}
	}
	agents := rig.agents()
	if _, err := agents.Entry(testwait.Context(t), own); err != nil {
		t.Errorf("the daemon's own project's entry reads %v, want it stored", err)
	}
	if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found {
		t.Errorf("the daemon's own project's record is found %t (%v), want it stored", found, err)
	}
	for _, session := range []string{other, foreignIssue, agent} {
		if _, err := agents.Entry(testwait.Context(t), session); !errors.Is(err, legionagents.ErrNotFound) {
			t.Errorf("the refused entry of %s reads %v, want no entry", session, err)
		}
	}
	if _, found, err := agents.Project(testwait.Context(t), "acme"); err != nil || found {
		t.Errorf("another project's record is found %t (%v), want none", found, err)
	}
}

func TestTrustedProxyRegistryWritesRequireBrokerToken(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		token   = "access-token-of-the-proxied-infra-daemon"
		proxy   = "10.129.0.7:40001"
		single  = "ses_proxy_single"
		batched = "ses_proxy_batch"
	)
	rig.broker.Says(token, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	handler := apiAuth(listenerAPIAuth{
		brokers:        listenerBrokerTokens(t, rig.broker),
		trustedProxies: []netip.Prefix{trustedProxyRange},
		logger:         logging.NewWithWriter("test-machine", rig.logs),
	}, rig.routes)
	agents := rig.agents()
	for _, write := range []struct {
		name, path, body, session string
	}{
		{"single entry", "/v1/legion/agents/sessions/" + single,
			legionEntry(single, "INFRA-204", "implementer", "2026-10-26T03:00:00Z"), single},
		{"batch", "/v1/legion/agents",
			`{"entries":[` + legionEntry(batched, "INFRA-204", "tester", "2026-10-26T03:00:00Z") + `]}`, batched},
		{"project", "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`, ""},
	} {
		t.Run(write.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, write.path, strings.NewReader(write.body))
			request.Host = "127.0.0.1:9020"
			request.RemoteAddr = proxy
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Forwarded-For", forwardedFor("203.0.113.9"))
			refused := httptest.NewRecorder()
			handler.ServeHTTP(refused, request)
			if refused.Code != http.StatusUnauthorized {
				t.Fatalf("no credential through the proxy: status = %d, body = %s; want 401", refused.Code, refused.Body.String())
			}
			if write.session != "" {
				if _, err := agents.Entry(testwait.Context(t), write.session); !errors.Is(err, legionagents.ErrNotFound) {
					t.Fatalf("entry after refusal = %v, want no entry", err)
				}
			} else if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || found {
				t.Fatalf("project after refusal: found %t, error %v; want no record", found, err)
			}

			request = brokerTokenRequest(t, rig.caller, http.MethodPut, write.path, token, write.body)
			request.RemoteAddr = proxy
			request.Header.Set("X-Forwarded-For", forwardedFor("203.0.113.9"))
			admitted := httptest.NewRecorder()
			handler.ServeHTTP(admitted, request)
			if admitted.Code != http.StatusOK {
				t.Fatalf("daemon token through the proxy: status = %d, body = %s; want 200", admitted.Code, admitted.Body.String())
			}
			if write.session != "" {
				if _, err := agents.Entry(testwait.Context(t), write.session); err != nil {
					t.Fatalf("entry after daemon write = %v, want it stored", err)
				}
			} else if record, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found || !record.Answering {
				t.Fatalf("project after daemon write = %+v, found %t, error %v; want answering record", record, found, err)
			}
		})
	}
	request := httptest.NewRequest(http.MethodPut, "/v1/legion/projects/infra",
		strings.NewReader(`{"answering":false,"updated_at":"2026-10-26T05:00:00Z"}`))
	request.Host = "127.0.0.1:9020"
	request.RemoteAddr = "192.0.2.10:40002"
	request.Header.Set("Content-Type", "application/json")
	direct := httptest.NewRecorder()
	handler.ServeHTTP(direct, request)
	if direct.Code != http.StatusOK {
		t.Fatalf("no credential outside the proxy: status = %d, body = %s; want 200", direct.Code, direct.Body.String())
	}
	if record, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found || record.Answering {
		t.Fatalf("project after direct write = %+v, found %t, error %v; want answering false", record, found, err)
	}
}

const walkSession = "<session>"

var v1Walk = []struct {
	method  string
	path    string
	pattern string
	body    string
}{
	{http.MethodGet, "/v1/roles/rig-walk-role", "/v1/roles/", ""},
	{http.MethodGet, "/v1/registry/<session>", "/v1/registry/", ""},
	{http.MethodGet, "/v1/sessions", "/v1/sessions", ""},
	{http.MethodPost, "/v1/messages/send", "/v1/messages/send",
		`{"target_session":"<session>","source_session":"<session>","message":"a message of the walk"}`},
	{http.MethodPost, "/v1/messages/publish", "/v1/messages/publish",
		`{"topic":"notifications.team.rig","source_session":"<session>","message":"a message of the walk"}`},
	{http.MethodPut, "/v1/legion/agents", "PUT /v1/legion/agents", `{"entries":[]}`},
	{http.MethodPut, "/v1/legion/agents/sessions/<session>", "PUT /v1/legion/agents/sessions/", `{"session_id":"<session>"}`},
	{http.MethodPut, "/v1/legion/projects/infra", "PUT /v1/legion/projects/", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`},
	{http.MethodGet, listenerwire.CheckWaitPath, "GET " + listenerwire.CheckWaitPath, ""},
	{http.MethodGet, "/v1", "/v1", ""},
	{http.MethodGet, "/v1/no-such-route", "/v1/", ""},
}

type walkToken struct {
	what    string
	token   string
	session string
}

func walkEveryV1Route(t *testing.T, rig *brokerRig, refused []walkToken, control walkToken) {
	t.Helper()
	for _, route := range v1Walk {
		t.Run(route.method+" "+route.pattern, func(t *testing.T) {
			as := func(id string) (string, string) {
				return strings.ReplaceAll(route.path, walkSession, id), strings.ReplaceAll(route.body, walkSession, id)
			}
			path, _ := as(control.session)
			if _, pattern := rig.routes.Handler(httptest.NewRequest(route.method, path, nil)); pattern != route.pattern {
				t.Fatalf("%s %s resolves to the pattern %q, want %q: the list no longer names what registerV1Routes registers",
					route.method, path, pattern, route.pattern)
			}

			for _, presented := range refused {
				path, body := as(presented.session)
				before := rig.logs.Len()
				answered := rig.call(t, rig.handler, route.method, presented.token, path, body)
				if answered.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s under %s: status = %d, want 401; body = %s", route.method, path, presented.what, answered.Code, answered.Body.String())
				}
				assertBrokerRejectionLog(t, rig.logs.String()[before:], "not_a_session", presented.token, "")
			}

			path, body := as(control.session)
			before := rig.logs.Len()
			admitted := rig.call(t, rig.handler, route.method, control.token, path, body)
			if admitted.Code == http.StatusUnauthorized {
				t.Fatalf("%s %s under %s: status = 401, want anything but; body = %s", route.method, path, control.what, admitted.Body.String())
			}
			assertBrokerRejectionLog(t, rig.logs.String()[before:], "", control.token, "")
			t.Logf("%s %s: %d refused tokens 401, %s %d", route.method, path, len(refused), control.what, admitted.Code)
		})
	}
}

func TestAPIAuthRefusesANarrowedTokenOfEveryKindOnEveryV1Route(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		narrowedSession = "ses_rig_narrowed"
		named           = "ses_rig_named"
		namedToken      = "access-token-of-a-named-project"
	)
	answers := ciphertokentest.NarrowedAnswers(t, rig.caller.JKT(), narrowedSession, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).Unix())
	var refused []walkToken
	answers["named project, for reading alone"] = readOnlyAnswer(narrowedSession, "example-reader", rig.caller.JKT())
	answers["workflow, for its results alone"] = resultsAnswer(narrowedSession, rig.caller.JKT())
	delegated := sessionAnswer(narrowedSession, "ada@example.com", rig.caller.JKT())
	delegated.Subject, delegated.ProjectScope, delegated.Projects = narrowedSession, ciphertoken.ProjectScopeDelegated, []string{"ACME"}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + "ACME"}
	answers["session, which its Legion daemon acts for"] = delegated
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		token := "access-token-narrowed-from-a-" + kind
		rig.broker.Says(token, answers[kind])
		refused = append(refused, walkToken{"a token narrowed from a " + kind, token, narrowedSession})
	}
	rig.broker.Says(namedToken, serviceAnswer(named, "example-fleet", rig.caller.JKT()))
	walkEveryV1Route(t, rig, refused, walkToken{"a named project's token", namedToken, named})
}

func TestBrokerTokenBindsEveryWriteRouteToTheSessionItNames(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		bound = "ses_rig_bound"
		other = "ses_rig_other"
		token = "access-token-of-the-bound-session"
	)
	rig.broker.Says(token, sessionAnswer(bound, "ada@example.com", rig.caller.JKT()))
	for _, route := range []struct {
		path, line, body string
		own              int
	}{
		{"/v1/messages/publish", "listener publish", `{"topic":"notifications.team.rig","source":"agent","source_session":%q,"message":"hello"}`, http.StatusOK},
		{"/v1/messages/send", "listener send", `{"target_session":"ses_rig_absent","source":"agent","source_session":%q,"message":"hello"}`, 0},
	} {
		before := rig.logs.Len()
		if answer := rig.call(t, rig.handler, http.MethodPost, token, route.path, fmt.Sprintf(route.body, other)); answer.Code != http.StatusForbidden || !strings.Contains(answer.Body.String(), bound) {
			t.Fatalf("POST %s as %s under the token of %s = %d %s, want 403 naming the token's session", route.path, other, bound, answer.Code, answer.Body.String())
		}
		lines := linesIn(rig.logs.String()[before:], route.line, map[string]any{"credential": credentialBroker, "principal": bound})
		if len(lines) != 1 {
			t.Fatalf("POST %s logged %v, want one %q line naming the token's own session as its principal", route.path, lines, route.line)
		}
		answer := rig.call(t, rig.handler, http.MethodPost, token, route.path, fmt.Sprintf(route.body, bound))
		if answer.Code == http.StatusForbidden || answer.Code == http.StatusUnauthorized || route.own != 0 && answer.Code != route.own {
			t.Fatalf("POST %s as the token's own session = %d %s, want it taken", route.path, answer.Code, answer.Body.String())
		}
	}
}
