package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestExactTaskClaimFollowsTheCurrentReceiverAcrossTwoSockets(t *testing.T) {
	const claimPath = "/v1/messages/task/claim"
	const receiptPath = "/v1/messages/task/receipt"
	rig := newEdgeRigServing(t, []string{ciphertest.DelegationProject})
	rig.deps.clock = clock.Real()
	rig.deps.taskMachine = "test-machine"
	broker := ciphertest.NewRig(t, ciphertest.WithDelegationAccounts())
	source, target := uuid.NewString(), uuid.NewString()
	enrollments := &ciphertest.DelegationRig{Broker: broker}
	trade := func(id string) (*ciphertokentest.Caller, string) {
		pod := enrollments.RegisterSubject(t, id, ciphertest.DelegationAccount)
		form := ciphertest.PodExchangeForm(broker.MintSubjectToken(t, pod.Account, pod.PodUID), id)
		answer := ciphertest.TokenForm(t, broker.URL, pod.Key, form)
		if answer.Status != http.StatusOK || answer.AccessToken == "" {
			t.Fatalf("exchange the live fixture session %s: HTTP %d", id, answer.Status)
		}
		return ciphertokentest.NewCallerWith(t, pod.Key), answer.AccessToken
	}
	sender, senderToken := trade(source)
	receiver, receiverToken := trade(target)
	accountPath := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountPath, []byte(broker.ListenerToken), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL: broker.URL, AccountTokenFile: accountPath, Origin: listenerBrokerOrigin,
	})
	ctx := testwait.Context(t)
	if err := tokens.open(ctx, rig.deps.client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatal(err)
	}
	relayBus, err := bus.Connect([]string{rig.url})
	if err != nil {
		t.Fatal(err)
	}
	logger := rig.harness.config.logger
	sockets := newRelaySockets(relayBus, tokens, logger)
	mux := http.NewServeMux()
	rig.deps.relaySockets = sockets
	registerV1Routes(mux, rig.deps, "test-machine", logger)
	handler := apiAuth(listenerAPIAuth{brokers: tokens, edgeProjects: []string{ciphertest.DelegationProject}, logger: logger}, mux)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(sockets.stop)
	transport := &relaySocketRig{server: server, sockets: sockets, caller: receiver}
	type registration struct {
		instance string
		key      [32]byte
	}
	newRegistration := func() registration {
		var value registration
		value.instance = uuid.NewString()
		rand.Read(value.key[:])
		return value
	}
	previous, current, replacement := newRegistration(), newRegistration(), newRegistration()
	post := func(path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, brokerTokenRequest(t, receiver, http.MethodPost, path, receiverToken, string(encoded)))
		return answer
	}
	register := func(value registration, withKey bool) {
		t.Helper()
		body := map[string]any{
			"session_id": target, "client_instance_id": value.instance, "self_subscribed": true,
			"topics": []string{}, "capabilities": []string{listenerwire.TaskCapability},
			"delivery": map[string]any{"consumer": true, "epoch": value.instance},
		}
		if withKey {
			digest := sha256.Sum256(value.key[:])
			body["task_receive_key_hash"] = hex.EncodeToString(digest[:])
		}
		response := post("/v1/interests/subscribe", body)
		if response.Code != http.StatusOK {
			t.Fatalf("register the task receiver: %d %s", response.Code, response.Body)
		}
	}
	wakeSubject := listenerwire.TaskSubjectPrefix + target
	open := func() *relaySocketClient {
		t.Helper()
		socket, response, err := transport.dialAs(t, target, transport.upgradeHeader(t, target, receiverToken), relaySubprotocol)
		if err != nil {
			t.Fatalf("open an authenticated socket for the same session: %v (%s)", err, describeUpgrade(response))
		}
		socket.sub(1, wakeSubject)
		socket.ping()
		testwait.Receive(t, "the same-session socket to subscribe", socket.pongs)
		return socket
	}
	register(previous, true)
	previousSocket := open()
	currentSocket := open()
	register(current, true)

	start := func(call, message string) <-chan *httptest.ResponseRecorder {
		t.Helper()
		body := fmt.Sprintf(`{"source_session":%q,"target_session":%q,"call_id":%q,"message":%q,"delivery":"task"}`,
			source, target, call, message)
		request := brokerTokenRequest(t, sender, http.MethodPost, listenerwire.TaskSendPath, senderToken, body)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			done <- answer
		}()
		return done
	}
	wake := func(socket *relaySocketClient, senderDone <-chan *httptest.ResponseRecorder) string {
		t.Helper()
		var frame relayFrameRead
		select {
		case frame = <-socket.frames:
		case err := <-socket.closed:
			t.Fatalf("the relay socket closed before the task wake: %v", err)
		case answer := <-senderDone:
			t.Fatalf("the sender got HTTP %d before the task wake: %s", answer.Code, answer.Body)
		case <-ctx.Done():
			t.Fatal("the relay socket received no task wake before the test deadline")
		}
		var fields map[string]string
		if frame.Op != "msg" || frame.Subject != wakeSubject || frame.Reply != "" ||
			json.Unmarshal(frame.data(t), &fields) != nil || len(fields) != 1 || !strings.HasPrefix(fields["task_id"], "agent-task-") {
			t.Fatal("the socket received more than an opaque exact-task wake")
		}
		return fields["task_id"]
	}
	access := func(task string, value registration) map[string]string {
		return map[string]string{
			"session_id": target, "client_instance_id": value.instance,
			"task_id": task, "receive_key": hex.EncodeToString(value.key[:]),
		}
	}
	claimTask := func(task string, value registration, message string) string {
		t.Helper()
		answer := post(claimPath, access(task, value))
		if answer.Code != http.StatusOK {
			t.Fatalf("the current registration could not claim its task: HTTP %d %s", answer.Code, answer.Body)
		}
		var offer struct {
			listenerwire.TaskFrame
			ID string `json:"offer_id"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &offer); err != nil || offer.ID == "" ||
			offer.TargetSession != target || offer.SourceSession != source || offer.Message != message ||
			offer.TaskID != task || offer.Instance != value.instance || offer.ReadOnly {
			t.Fatalf("the current registration did not receive its one writable offer: %+v (%v)", offer, err)
		}
		return offer.ID
	}
	refusesClaim := func(label string, body map[string]string, message string) {
		t.Helper()
		answer := post(claimPath, body)
		if answer.Code != http.StatusForbidden && answer.Code != http.StatusConflict {
			t.Fatalf("%s claimed a task despite its invalid registration: HTTP %d", label, answer.Code)
		}
		if strings.Contains(answer.Body.String(), message) {
			t.Fatalf("%s read the task body in the refusal", label)
		}
	}
	settle := func(task, offer string, value registration) *httptest.ResponseRecorder {
		body := access(task, value)
		body["offer_id"], body["outcome"] = offer, listenerwire.TaskAccepted
		return post(receiptPath, body)
	}
	checkSender := func(task string, done <-chan *httptest.ResponseRecorder) {
		t.Helper()
		final := testwait.Receive(t, "the sender's receipt from the exact receiver", done)
		var receipt listenerwire.TaskReceipt
		if err := json.Unmarshal(final.Body.Bytes(), &receipt); final.Code != http.StatusOK || err != nil ||
			receipt.TaskID != task || receipt.Recipient != target || receipt.Delivery != listenerwire.TaskMode {
			t.Fatalf("sender did not receive the exact task confirmation: %d %s", final.Code, final.Body)
		}
	}

	const firstBody = "The current registration can claim this task."
	first := start("same-session-two-sockets", firstBody)
	task := wake(currentSocket, first)
	if got := wake(previousSocket, first); got != task {
		t.Fatalf("two sockets for the same session saw different wakes: %s and %s", task, got)
	}
	refusesClaim("the concurrent previous registration", access(task, previous), firstBody)
	wrongKey := access(task, current)
	wrongKey["receive_key"] = hex.EncodeToString(previous.key[:])
	refusesClaim("the previous socket naming the current instance with its own key", wrongKey, firstBody)
	unknownInstance := access(task, current)
	unknownInstance["client_instance_id"] = uuid.NewString()
	refusesClaim("an instance never registered for this session", unknownInstance, firstBody)
	withoutKey := access(task, current)
	delete(withoutKey, "receive_key")
	if answer := post(claimPath, withoutKey); answer.Code != http.StatusBadRequest || strings.Contains(answer.Body.String(), firstBody) {
		t.Fatalf("the claim route did not refuse a request without a receiver key: HTTP %d", answer.Code)
	}
	unknownTask := "agent-task-" + strings.Repeat("0", 64)
	if answer := post(claimPath, access(unknownTask, current)); answer.Code != http.StatusNotFound {
		t.Fatalf("the current registration did not get a missing-task refusal: HTTP %d", answer.Code)
	}
	offer := claimTask(task, current, firstBody)
	if answer := settle(task, offer, previous); answer.Code != http.StatusForbidden && answer.Code != http.StatusConflict {
		t.Fatalf("the previous registration settled another receiver's offer: HTTP %d", answer.Code)
	}
	missingReceiptKey := access(task, current)
	missingReceiptKey["offer_id"], missingReceiptKey["outcome"] = offer, listenerwire.TaskAccepted
	delete(missingReceiptKey, "receive_key")
	if answer := post(receiptPath, missingReceiptKey); answer.Code != http.StatusBadRequest {
		t.Fatalf("the receipt route did not refuse a request without a receiver key: HTTP %d", answer.Code)
	}

	const pendingBody = "A live registration without proof cannot claim this task."
	pending := start("same-session-unbound-registration", pendingBody)
	pendingTask := wake(currentSocket, pending)
	if got := wake(previousSocket, pending); got != pendingTask {
		t.Fatalf("the second same-session socket observed %s, want %s", got, pendingTask)
	}
	register(current, false)
	unbound, found, err := rig.deps.sessions.StoredByWriter(ctx, target)
	if err != nil || !found || unbound.ClientInstanceID != current.instance ||
		unbound.TaskReceiveKeyHash != "" || unbound.TaskReceiveProofKey != "" {
		t.Fatalf("the current live registration did not omit its task proof: found=%v, error=%v", found, err)
	}
	refusesClaim("the live registration that omitted its proof", access(pendingTask, current), pendingBody)
	if answer := settle(task, offer, current); answer.Code != http.StatusConflict {
		t.Fatalf("the live registration that omitted its proof settled a task: HTTP %d", answer.Code)
	}
	register(current, true)
	if answer := settle(task, offer, current); answer.Code != http.StatusOK {
		t.Fatalf("the current registration could not settle its own offer: HTTP %d %s", answer.Code, answer.Body)
	}
	checkSender(task, first)
	pendingOffer := claimTask(pendingTask, current, pendingBody)
	if answer := settle(pendingTask, pendingOffer, current); answer.Code != http.StatusOK {
		t.Fatalf("the restored receiver proof could not settle the queued task: HTTP %d %s", answer.Code, answer.Body)
	}
	checkSender(pendingTask, pending)

	replacementSocket := open()
	register(replacement, true)
	const nextBody = "The replacement registration can claim this task."
	next := start("same-session-replacement", nextBody)
	nextTask := wake(replacementSocket, next)
	if got := wake(currentSocket, next); got != nextTask {
		t.Fatalf("the formerly current socket observed %s, want the replacement wake %s", got, nextTask)
	}
	refusesClaim("the formerly current registration after replacement", access(nextTask, current), nextBody)
	if answer := settle(task, offer, current); answer.Code != http.StatusForbidden && answer.Code != http.StatusConflict {
		t.Fatalf("the superseded registration still settled an offer: HTTP %d", answer.Code)
	}
	nextOffer := claimTask(nextTask, replacement, nextBody)
	if answer := settle(nextTask, nextOffer, replacement); answer.Code != http.StatusOK {
		t.Fatalf("the replacement could not settle its own offer: HTTP %d %s", answer.Code, answer.Body)
	}
	checkSender(nextTask, next)
}
