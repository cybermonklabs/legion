package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const taskRoutePerson = "person@example.com"

type taskRouteRig struct {
	*edgeRig
}

func newTaskRouteRig(t *testing.T) taskRouteRig {
	t.Helper()
	rig := newEdgeRigServing(t, nil)
	// The task send waits on the listener clock between reads of its receipt.
	rig.deps.clock = clock.Real()
	rig.deps.taskMachine = "test-machine"
	return taskRouteRig{rig}
}

func (rig taskRouteRig) request(t *testing.T, caller ciphertoken.Caller, path string, body any) *http.Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(withBrokerCaller(testwait.Context(t), caller), http.MethodPost, path, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func (rig taskRouteRig) call(t *testing.T, caller ciphertoken.Caller, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	rig.mux.ServeHTTP(answer, rig.request(t, caller, path, body))
	return answer
}

// start sends a task without waiting: the sender's call stays open while the recipient takes it.
func (rig taskRouteRig) start(t *testing.T, caller ciphertoken.Caller, path string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := rig.request(t, caller, path, body)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		rig.mux.ServeHTTP(answer, request)
		done <- answer
	}()
	return done
}

// startTogether sends each request once all of them are ready to run, so that the calls overlap.
func (rig taskRouteRig) startTogether(requests ...*http.Request) []<-chan *httptest.ResponseRecorder {
	gate := make(chan struct{})
	var ready sync.WaitGroup
	answers := make([]<-chan *httptest.ResponseRecorder, 0, len(requests))
	for _, request := range requests {
		done := make(chan *httptest.ResponseRecorder, 1)
		answers = append(answers, done)
		ready.Add(1)
		go func() {
			ready.Done()
			<-gate
			answer := httptest.NewRecorder()
			rig.mux.ServeHTTP(answer, request)
			done <- answer
		}()
	}
	ready.Wait()
	close(gate)
	return answers
}

// callHangingUp sends a request whose sender hangs up when the test calls the returned function.
func (rig taskRouteRig) callHangingUp(t *testing.T, caller ciphertoken.Caller, path string, body any) (func() *httptest.ResponseRecorder, context.CancelFunc) {
	t.Helper()
	request := rig.request(t, caller, path, body)
	ctx, hangUp := context.WithCancel(request.Context())
	t.Cleanup(hangUp)
	request = request.WithContext(ctx)
	return func() *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		rig.mux.ServeHTTP(answer, request)
		return answer
	}, hangUp
}

// heldTaskSend stands in for the send of a task as a message. The first send waits in it until the
// test lets it fail; a later send fails at once, so a call that should not send shows as that failure.
type heldTaskSend struct {
	sending chan struct{}
	release chan struct{}
	once    sync.Once
	tried   atomic.Int32
}

const heldSendFailure, laterSendFailure = "test: the held send failed", "test: a later send"

func holdTaskSends(t *testing.T, rig taskRouteRig) *heldTaskSend {
	held := &heldTaskSend{sending: make(chan struct{}, 1), release: make(chan struct{})}
	rig.deps.aroundTaskMessageSend = func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
		if held.tried.Add(1) > 1 {
			writeJSONError(w, http.StatusServiceUnavailable, laterSendFailure)
			return
		}
		held.sending <- struct{}{}
		<-held.release
		writeJSONError(w, http.StatusServiceUnavailable, heldSendFailure)
	}
	t.Cleanup(held.fail)
	return held
}

// fail lets the held send fail.
func (held *heldTaskSend) fail() { held.once.Do(func() { close(held.release) }) }

// requireSendFailure reads the 503 that a failed send answers, relayed to the sender.
func requireSendFailure(t *testing.T, what string, answer *httptest.ResponseRecorder, message string) {
	t.Helper()
	var refusal listenerwire.APIError
	if answer.Code != http.StatusServiceUnavailable || json.Unmarshal(answer.Body.Bytes(), &refusal) != nil || refusal.Error != message {
		t.Fatalf("%s: HTTP %d %s, want the send's 503 %q", what, answer.Code, answer.Body, message)
	}
}

// taskCallHex is the digest that names a sender's task call: the task id is agent-task- and the
// digest, and the key of the call's record is the project, a dot and the digest.
func taskCallHex(source, call string) string {
	hash := sha256.Sum256([]byte(source + "\x00" + call))
	return hex.EncodeToString(hash[:])
}

// readTaskRecord reads the listener's record of a task call.
func readTaskRecord(t *testing.T, rig taskRouteRig, key string) taskClaim {
	t.Helper()
	store, err := rig.deps.openTaskClaims(testwait.Context(t), false)
	if err != nil {
		t.Fatalf("open the task store: %v", err)
	}
	record, _, err := readTaskClaim(testwait.Context(t), store, key)
	if err != nil {
		t.Fatalf("read the task record %s: %v", key, err)
	}
	return record
}

func taskSender(projects ...string) ciphertoken.Caller {
	return ciphertoken.Caller{
		Session: uuid.NewString(), Person: taskRoutePerson, KeyThumbprint: "sender-key", AgentEnrolled: true,
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
	}
}

func taskBody(sender ciphertoken.Caller, recipient, call, message string) map[string]string {
	return map[string]string{
		"source_session": sender.Session, "target_session": recipient, "call_id": call, "message": message, "delivery": "task",
	}
}

type taskRecipient struct {
	caller   ciphertoken.Caller
	instance string
	key      [32]byte
	wakes    chan string
}

// registerTaskRecipient registers a live recipient session in projects, with native tasks or with
// ordinary delivery only, and collects the task wakes the listener sends it.
func (rig taskRouteRig) registerTaskRecipient(t *testing.T, native bool, projects ...string) *taskRecipient {
	t.Helper()
	recipient := &taskRecipient{
		caller: ciphertoken.Caller{
			Session: uuid.NewString(), Person: taskRoutePerson, KeyThumbprint: "recipient-key", AgentEnrolled: true,
			ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		},
		key:   sha256.Sum256([]byte(uuid.NewString())),
		wakes: make(chan string, 8),
	}
	recipient.register(t, rig, native)
	conn := rig.deps.client.Conn
	sub, err := conn.Subscribe(listenerwire.TaskSubjectPrefix+recipient.caller.Session, func(msg *nats.Msg) {
		var wake listenerwire.TaskWake
		if err := json.Unmarshal(msg.Data, &wake); err != nil {
			t.Errorf("an unreadable task wake: %v", err)
			return
		}
		recipient.wakes <- wake.TaskID
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return recipient
}

// register registers the recipient's session from a new client instance, with native tasks or with
// ordinary delivery only.
func (r *taskRecipient) register(t *testing.T, rig taskRouteRig, native bool) {
	t.Helper()
	r.instance = uuid.NewString()
	registration := listenerwire.SubscribeRequest{
		SessionID: r.caller.Session, ClientInstanceID: r.instance, SelfSubscribed: true,
		Capabilities: []string{"steer"},
		Delivery:     &listenerwire.SubscribeDelivery{Consumer: true, Epoch: r.instance},
	}
	if native {
		digest := sha256.Sum256(r.key[:])
		registration.TaskReceiveKeyHash = hex.EncodeToString(digest[:])
		registration.Capabilities = []string{listenerwire.TaskCapability}
	}
	if answer := rig.call(t, r.caller, "/v1/interests/subscribe", registration); answer.Code != http.StatusOK {
		t.Fatalf("register the task recipient: %d %s", answer.Code, answer.Body)
	}
}

func (r *taskRecipient) access(task string) listenerwire.TaskClaimRequest {
	return listenerwire.TaskClaimRequest{
		SessionID: r.caller.Session, ClientInstanceID: r.instance, TaskID: task, ReceiveKey: hex.EncodeToString(r.key[:]),
	}
}

// woken is the task id of the recipient's next wake; the sender's call must still be open.
func (r *taskRecipient) woken(t *testing.T, sent <-chan *httptest.ResponseRecorder) string {
	t.Helper()
	select {
	case task := <-r.wakes:
		return task
	case answer := <-sent:
		t.Fatalf("the sender got HTTP %d before the recipient's task wake: %s", answer.Code, answer.Body)
	case <-testwait.Context(t).Done():
		t.Fatal("the recipient got no task wake before the test deadline")
	}
	return ""
}

func (r *taskRecipient) claim(t *testing.T, rig taskRouteRig, task string) listenerwire.TaskFrame {
	t.Helper()
	answer := rig.call(t, r.caller, listenerwire.TaskClaimPath, r.access(task))
	var frame listenerwire.TaskFrame
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &frame) != nil {
		t.Fatalf("the recipient could not claim its task: %d %s", answer.Code, answer.Body)
	}
	return frame
}

func (r *taskRecipient) receipt(t *testing.T, rig taskRouteRig, task, offer string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, r.caller, listenerwire.TaskReceiptPath, listenerwire.TaskReceiptRequest{
		TaskClaimRequest: r.access(task), OfferID: offer, Outcome: listenerwire.TaskAccepted,
	})
}

var taskIDShape = regexp.MustCompile(`^agent-task-[a-f0-9]{64}$`)

// requireTaskReceipt reads the sender's receipt: delivery task, the recipient, and the task's id.
func requireTaskReceipt(t *testing.T, what string, answer *httptest.ResponseRecorder, recipient string) string {
	t.Helper()
	return requireTaskDelivery(t, what, answer, recipient, "task")
}

// requireMessageReceipt reads the sender's receipt for a task the recipient got as a stored message.
func requireMessageReceipt(t *testing.T, what string, answer *httptest.ResponseRecorder, recipient string) string {
	t.Helper()
	return requireTaskDelivery(t, what, answer, recipient, "message")
}

func requireTaskDelivery(t *testing.T, what string, answer *httptest.ResponseRecorder, recipient, delivery string) string {
	t.Helper()
	var receipt map[string]string
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &receipt) != nil {
		t.Fatalf("%s: HTTP %d %s, want 200 and a receipt with delivery %s", what, answer.Code, answer.Body, delivery)
	}
	if len(receipt) != 3 || receipt["delivery"] != delivery || receipt["recipient"] != recipient || !taskIDShape.MatchString(receipt["task_id"]) {
		t.Fatalf("%s: the receipt is %s, want delivery %s, recipient %s and a task id", what, answer.Body, delivery, recipient)
	}
	return receipt["task_id"]
}

func requireTaskOutcome(t *testing.T, what string, answer *httptest.ResponseRecorder, message string) {
	t.Helper()
	var refusal map[string]string
	if answer.Code != http.StatusServiceUnavailable || json.Unmarshal(answer.Body.Bytes(), &refusal) != nil ||
		len(refusal) != 2 || refusal["code"] != "task_outcome_unknown" || refusal["error"] != message {
		t.Fatalf("%s: HTTP %d %s, want 503 task_outcome_unknown %q", what, answer.Code, answer.Body, message)
	}
}

// requireTaskOutcomeUnknown reads a 503 answer whose code says the task's outcome is not known yet.
func requireTaskOutcomeUnknown(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	var refusal listenerwire.APIError
	if answer.Code != http.StatusServiceUnavailable || json.Unmarshal(answer.Body.Bytes(), &refusal) != nil ||
		refusal.Code != "task_outcome_unknown" {
		t.Fatalf("%s: HTTP %d %s, want 503 with code task_outcome_unknown", what, answer.Code, answer.Body)
	}
}

func tookTaskMessage(recipient, task string) string {
	return "the recipient " + recipient + " took task " + task + " and has not answered yet; keep its recipient and call id when checking the outcome"
}

func unknownTaskMessage(task string) string {
	return "the task outcome is unknown for " + task + "; keep its recipient and call id when checking the outcome"
}

// storedTaskMessage is the newest message the stream holds for the recipient, if any.
func storedTaskMessage(t *testing.T, rig taskRouteRig, recipient string) (*nats.RawStreamMsg, bool) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(recipient)
	stored, err := rig.deps.client.JS().GetLastMsg(bus.Stream, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read the recipient's stored message on %s: %v", subject, err)
	}
	return stored, true
}

func requireNoStoredTaskMessage(t *testing.T, rig taskRouteRig, what, recipient string) {
	t.Helper()
	if stored, found := storedTaskMessage(t, rig, recipient); found {
		t.Fatalf("%s: the stream holds %s for %s, want no message", what, stored.Data, recipient)
	}
}

// taskSendWatch counts the listener's publishes of a task's text to a recipient: each send attempt,
// also a repeat that the stream drops as a duplicate, which a read of the stream cannot see.
type taskSendWatch struct {
	conn *nats.Conn
	sub  *nats.Subscription
	text []byte
	seen int
}

func watchTaskSends(t *testing.T, rig taskRouteRig, recipient, text string) *taskSendWatch {
	t.Helper()
	conn := rig.deps.client.Connection()
	subject := contracts.LegacyAgentSubject(recipient)
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("watch the listener's publishes on %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch on %s: %v", subject, err)
	}
	return &taskSendWatch{conn: conn, sub: sub, text: []byte(text)}
}

// sends is how many times the listener has published the task's text so far. The publishes it counts
// were acknowledged before the flush, so the server has handed each of them to this subscription.
func (w *taskSendWatch) sends(t *testing.T) int {
	t.Helper()
	if err := w.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the listener's publishes: %v", err)
	}
	for {
		pending, _, err := w.sub.Pending()
		if err != nil {
			t.Fatalf("read the watch of the listener's publishes: %v", err)
		}
		if pending == 0 {
			return w.seen
		}
		msg, err := w.sub.NextMsg(time.Second)
		if err != nil {
			t.Fatalf("take a publish the watch holds: %v", err)
		}
		if bytes.Contains(msg.Data, w.text) {
			w.seen++
		}
	}
}

func requireTaskSends(t *testing.T, what string, watch *taskSendWatch, want int) {
	t.Helper()
	if got := watch.sends(t); got != want {
		t.Fatalf("%s: the listener published the task's text %d times, want %d", what, got, want)
	}
}

// A sending agent in several projects reaches a recipient that shares any one of them, not only the
// sender's first.
func TestExactSessionTaskReachesARecipientInAnySharedProject(t *testing.T) {
	rig := newTaskRouteRig(t)
	recipient := rig.registerTaskRecipient(t, true, "BETA")
	sender := taskSender("ALPHA", "BETA")
	const message = "Review the proposal of project BETA."
	sent := rig.start(t, sender, listenerwire.TaskSendPath, taskBody(sender, recipient.caller.Session, "shared-second-project", message))
	task := recipient.woken(t, sent)
	frame := recipient.claim(t, rig, task)
	if frame.Message != message || frame.SourceSession != sender.Session || frame.TargetSession != recipient.caller.Session {
		t.Fatalf("the recipient claimed %+v, want the sender's task", frame)
	}
	if answer := recipient.receipt(t, rig, task, frame.OfferID); answer.Code != http.StatusOK {
		t.Fatalf("the recipient's receipt: %d %s", answer.Code, answer.Body)
	}
	got := requireTaskReceipt(t, "the sender's answer", testwait.Receive(t, "the sender's answer", sent), recipient.caller.Session)
	if got != task {
		t.Fatalf("the sender's receipt names task %s, want the task the recipient took, %s", got, task)
	}
}

// A recipient whose registration takes no native task gets the task as an ordinary message from the
// sending session, once, and the sender's repeat and check answer from that delivery.
func TestExactSessionTaskReachesARecipientWithoutNativeTasksAsAMessage(t *testing.T) {
	rig := newTaskRouteRig(t)
	recipient := rig.registerTaskRecipient(t, false, "BETA")
	sender := taskSender("BETA")
	const message = "Read the proposal and answer by message."
	body := taskBody(sender, recipient.caller.Session, "plain-recipient", message)
	task := requireMessageReceipt(t, "the sender's answer", rig.call(t, sender, listenerwire.TaskSendPath, body), recipient.caller.Session)
	subject := contracts.LegacyAgentSubject(recipient.caller.Session)
	stored, err := rig.deps.client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the recipient's stored message on %s: %v", subject, err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(stored.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	_, classed := envelope["controller_delivery"]
	if envelope["source"] != "agent" || envelope["source_session"] != sender.Session || envelope["dispatch_deliberate"] != true || classed ||
		stored.Header.Get(bus.ControllerDeliveryEpochHeader) != "" || !bytes.Contains(stored.Data, []byte(message)) {
		t.Fatalf("the recipient's stored message is %s (headers %v), want the task's text from the sending agent's session as a deliberate message", stored.Data, stored.Header)
	}
	for _, repeat := range []struct{ what, path string }{
		{"the sender's repeat of the call", listenerwire.TaskSendPath},
		{"the sender's check of the call", listenerwire.TaskSendPath + "?check=1"},
	} {
		if got := requireMessageReceipt(t, repeat.what, rig.call(t, sender, repeat.path, body), recipient.caller.Session); got != task {
			t.Fatalf("%s names task %s, want %s", repeat.what, got, task)
		}
	}
	changed := taskBody(sender, recipient.caller.Session, "plain-recipient", "Another text under the same call.")
	if answer := rig.call(t, sender, listenerwire.TaskSendPath, changed); answer.Code != http.StatusConflict {
		t.Fatalf("another text under the same call id: HTTP %d %s, want 409", answer.Code, answer.Body)
	}
	last, err := rig.deps.client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil || last.Sequence != stored.Sequence {
		t.Fatalf("after the repeat, the check and the changed call the last message on %s is %v (%v), want only the first, at sequence %d",
			subject, last, err, stored.Sequence)
	}
	select {
	case wake := <-recipient.wakes:
		t.Fatalf("the recipient without native tasks got a native task wake for %s", wake)
	default:
	}
}

// A recipient busy past the sender's wait takes the task at once and answers later: the sender learns
// that the recipient took it, and its check after the answer gets the receipt. A task no recipient took
// keeps the unknown outcome.
func TestExactSessionTaskSenderLearnsABusyRecipientTookIt(t *testing.T) {
	rig := newTaskRouteRig(t)
	recipient := rig.registerTaskRecipient(t, true, "BETA")
	sender := taskSender("BETA")
	busy := taskBody(sender, recipient.caller.Session, "busy-recipient", "Answer once your current work ends.")
	busySent := rig.start(t, sender, listenerwire.TaskSendPath, busy)
	busyTask := recipient.woken(t, busySent)
	frame := recipient.claim(t, rig, busyTask)
	untaken := taskBody(sender, recipient.caller.Session, "untaken-task", "No recipient takes this task.")
	untakenSent := rig.start(t, sender, listenerwire.TaskSendPath, untaken)
	untakenTask := recipient.woken(t, untakenSent)

	requireTaskOutcome(t, "the sender's answer while the recipient is busy", testwait.Receive(t, "the sender's answer", busySent),
		"the recipient "+recipient.caller.Session+" took task "+busyTask+
			" and has not answered yet; keep its recipient and call id when checking the outcome")
	requireTaskOutcome(t, "the sender's answer for the task no recipient took", testwait.Receive(t, "the sender's answer", untakenSent),
		"the task outcome is unknown for "+untakenTask+"; keep its recipient and call id when checking the outcome")

	if answer := recipient.receipt(t, rig, busyTask, frame.OfferID); answer.Code != http.StatusOK {
		t.Fatalf("the recipient's receipt after its busy run: %d %s", answer.Code, answer.Body)
	}
	got := requireTaskReceipt(t, "the sender's check after the answer", rig.call(t, sender, listenerwire.TaskSendPath+"?check=1", busy), recipient.caller.Session)
	if got != busyTask {
		t.Fatalf("the sender's check names task %s, want %s", got, busyTask)
	}
}

// A recipient that took a task natively and then registers without native tasks never gets it again as
// a message, neither from a repeat of the call nor from a check. Nor does a recipient whose offer is
// still open. Once an offer has expired with no claim, the first check or repeat sends the task as a
// message, once, and later calls answer from that delivery.
func TestExactSessionTaskIsSentAsAMessageOnlyAfterAnOfferExpiredUnclaimed(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	took := rig.registerTaskRecipient(t, true, "BETA")
	lapsed := rig.registerTaskRecipient(t, true, "BETA")
	tookBody := taskBody(sender, took.caller.Session, "taken-then-plain", "Review the release notes.")
	const lapsedMessage = "Review the deploy plan."
	lapsedBody := taskBody(sender, lapsed.caller.Session, "lapsed-then-plain", lapsedMessage)
	tookSends := watchTaskSends(t, rig, took.caller.Session, "Review the release notes.")
	lapsedSends := watchTaskSends(t, rig, lapsed.caller.Session, lapsedMessage)
	tookSent := rig.start(t, sender, listenerwire.TaskSendPath, tookBody)
	tookTask := took.woken(t, tookSent)
	took.claim(t, rig, tookTask)
	lapsedSent := rig.start(t, sender, listenerwire.TaskSendPath, lapsedBody)
	lapsedTask := lapsed.woken(t, lapsedSent)
	// Both recipients register again without native tasks, as a rollback or legacy credentials do.
	took.register(t, rig, false)
	lapsed.register(t, rig, false)
	for _, call := range []struct{ what, path string }{
		{"a repeat", listenerwire.TaskSendPath},
		{"a check", listenerwire.TaskSendPath + "?check=1"},
	} {
		requireTaskOutcome(t, call.what+" after the recipient took the task", rig.call(t, sender, call.path, tookBody),
			tookTaskMessage(took.caller.Session, tookTask))
		requireTaskOutcome(t, call.what+" while the offer is open", rig.call(t, sender, call.path, lapsedBody),
			unknownTaskMessage(lapsedTask))
	}
	requireTaskOutcome(t, "the first call's answer for the task the recipient took", testwait.Receive(t, "the first call's answer", tookSent),
		tookTaskMessage(took.caller.Session, tookTask))
	requireTaskOutcome(t, "the first call's answer for the offer nobody claimed", testwait.Receive(t, "the first call's answer", lapsedSent),
		unknownTaskMessage(lapsedTask))
	requireNoStoredTaskMessage(t, rig, "before any check or repeat after the offer expired", lapsed.caller.Session)
	if got := requireMessageReceipt(t, "a check after the offer expired unclaimed",
		rig.call(t, sender, listenerwire.TaskSendPath+"?check=1", lapsedBody), lapsed.caller.Session); got != lapsedTask {
		t.Fatalf("the check names task %s, want %s", got, lapsedTask)
	}
	requireNoStoredTaskMessage(t, rig, "after the repeats and checks of the task the recipient took", took.caller.Session)
	requireTaskSends(t, "after the repeats and checks of the task the recipient took", tookSends, 0)
	requireTaskSends(t, "after the check that sent the expired offer", lapsedSends, 1)
	stored, found := storedTaskMessage(t, rig, lapsed.caller.Session)
	if !found || !bytes.Contains(stored.Data, []byte(lapsedMessage)) {
		t.Fatalf("after the check the stream holds %v for %s, want the task's text", stored, lapsed.caller.Session)
	}
	for _, call := range []struct{ what, path string }{
		{"a second check", listenerwire.TaskSendPath + "?check=1"},
		{"a repeat", listenerwire.TaskSendPath},
	} {
		if got := requireMessageReceipt(t, call.what+" after the task was sent as a message",
			rig.call(t, sender, call.path, lapsedBody), lapsed.caller.Session); got != lapsedTask {
			t.Fatalf("%s names task %s, want %s", call.what, got, lapsedTask)
		}
		if again, found := storedTaskMessage(t, rig, lapsed.caller.Session); !found || again.Sequence != stored.Sequence {
			t.Fatalf("after %s the stream holds %v for %s, want only the message at sequence %d", call.what, again, lapsed.caller.Session, stored.Sequence)
		}
		requireTaskSends(t, "after "+call.what+" of the task sent as a message", lapsedSends, 1)
	}
}

// A task whose native offer expired before anyone claimed it still reaches a recipient that is no
// longer live. The sender's check, the only retry its tool makes, sends the task as a message once,
// and a second check answers from that delivery. The recipient cannot claim the expired offer, so the
// task's text reaches it only as that message.
func TestExactSessionTaskCheckSendsAnOfferThatExpiredUnclaimedAsAMessage(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	recipient := rig.registerTaskRecipient(t, true, "BETA")
	const message = "Rotate the staging keys."
	body := taskBody(sender, recipient.caller.Session, "expired-then-quiet", message)
	sends := watchTaskSends(t, rig, recipient.caller.Session, message)
	sent := rig.start(t, sender, listenerwire.TaskSendPath, body)
	task := recipient.woken(t, sent)
	requireTaskOutcomeUnknown(t, "the first call's answer for the offer nobody claimed", testwait.Receive(t, "the first call's answer", sent))
	// The recipient is still live on the registration the offer names, so only the offer's expiry can refuse it.
	refusal := rig.call(t, recipient.caller, listenerwire.TaskClaimPath, recipient.access(task))
	var refused listenerwire.APIError
	if refusal.Code != http.StatusConflict || json.Unmarshal(refusal.Body.Bytes(), &refused) != nil ||
		refused.Error != "the native task offer was already claimed or expired" {
		t.Fatalf("a claim of the expired offer: HTTP %d %s, want 409 for the expired offer", refusal.Code, refusal.Body)
	}
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Second)
	if _, state := rig.deps.sessions.Lookup(recipient.caller.Session); state != session.Unresponsive {
		t.Fatalf("%s reads %s past its live window, want unresponsive: the case below would prove nothing", recipient.caller.Session, state)
	}
	requireNoStoredTaskMessage(t, rig, "before the sender's check", recipient.caller.Session)
	if got := requireMessageReceipt(t, "the sender's check after the offer expired unclaimed",
		rig.call(t, sender, listenerwire.TaskSendPath+"?check=1", body), recipient.caller.Session); got != task {
		t.Fatalf("the check names task %s, want %s", got, task)
	}
	stored, found := storedTaskMessage(t, rig, recipient.caller.Session)
	if !found || !bytes.Contains(stored.Data, []byte(message)) {
		t.Fatalf("after the check the stream holds %v for %s, want the task's text", stored, recipient.caller.Session)
	}
	if got := requireMessageReceipt(t, "the sender's second check",
		rig.call(t, sender, listenerwire.TaskSendPath+"?check=1", body), recipient.caller.Session); got != task {
		t.Fatalf("the second check names task %s, want %s", got, task)
	}
	if again, found := storedTaskMessage(t, rig, recipient.caller.Session); !found || again.Sequence != stored.Sequence {
		t.Fatalf("after the second check the stream holds %v for %s, want only the message at sequence %d", again, recipient.caller.Session, stored.Sequence)
	}
	requireTaskSends(t, "after both checks", sends, 1)
}

// A task the recipient took is never sent again as a message, also after its offer expired: a repeat
// and a check answer that the recipient took it. Nor is a task whose read-only offer expired unclaimed:
// a repeat of a taken task whose offer expired makes a read-only offer, which says the task was taken.
func TestExactSessionTaskTakenTaskIsNeverSentAsAMessageAfterItsOfferExpires(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	recipient := rig.registerTaskRecipient(t, true, "BETA")
	const message = "Archive the old dashboards."
	body := taskBody(sender, recipient.caller.Session, "taken-then-expired", message)
	sends := watchTaskSends(t, rig, recipient.caller.Session, message)
	sent := rig.start(t, sender, listenerwire.TaskSendPath, body)
	task := recipient.woken(t, sent)
	recipient.claim(t, rig, task)
	took := tookTaskMessage(recipient.caller.Session, task)
	requireTaskOutcome(t, "the first call's answer once the offer expired", testwait.Receive(t, "the first call's answer", sent), took)
	calls := []struct{ what, path string }{
		{"a repeat", listenerwire.TaskSendPath},
		{"a check", listenerwire.TaskSendPath + "?check=1"},
	}
	// The recipient registers again without native tasks, as a rollback or legacy credentials do.
	recipient.register(t, rig, false)
	for _, call := range calls {
		requireTaskOutcome(t, call.what+" after the taken offer expired", rig.call(t, sender, call.path, body), took)
	}
	requireTaskSends(t, "after the calls once the taken offer expired", sends, 0)
	requireNoStoredTaskMessage(t, rig, "after the calls once the taken offer expired", recipient.caller.Session)

	// With native tasks again, a repeat makes a read-only offer; the recipient leaves it until it expires.
	recipient.register(t, rig, true)
	reoffered := rig.start(t, sender, listenerwire.TaskSendPath, body)
	if got := recipient.woken(t, reoffered); got != task {
		t.Fatalf("the read-only offer names task %s, want %s", got, task)
	}
	requireTaskOutcome(t, "the repeat's answer once the read-only offer expired", testwait.Receive(t, "the repeat's answer", reoffered), took)
	recipient.register(t, rig, false)
	for _, call := range calls {
		requireTaskOutcome(t, call.what+" after the read-only offer expired unclaimed", rig.call(t, sender, call.path, body), took)
	}
	requireTaskSends(t, "after the calls once the read-only offer expired", sends, 0)
	requireNoStoredTaskMessage(t, rig, "after the calls once the read-only offer expired", recipient.caller.Session)
}

// Checks and repeats of one call that arrive together after its offer expired unclaimed send the task
// once. The first call to hold the call sends it; each other call answers from that send or says that
// the outcome is not known yet, and a later check answers from the send.
func TestExactSessionTaskChecksAndRepeatsTogetherSendAnExpiredOfferOnce(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	recipient := rig.registerTaskRecipient(t, true, "BETA")
	const message = "Renew the signing certificate."
	body := taskBody(sender, recipient.caller.Session, "expired-then-raced", message)
	sends := watchTaskSends(t, rig, recipient.caller.Session, message)
	sent := rig.start(t, sender, listenerwire.TaskSendPath, body)
	task := recipient.woken(t, sent)
	requireTaskOutcomeUnknown(t, "the first call's answer for the offer nobody claimed", testwait.Receive(t, "the first call's answer", sent))
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Second)
	if _, state := rig.deps.sessions.Lookup(recipient.caller.Session); state != session.Unresponsive {
		t.Fatalf("%s reads %s past its live window, want unresponsive: the case below would prove nothing", recipient.caller.Session, state)
	}
	var requests []*http.Request
	for range 6 {
		requests = append(requests,
			rig.request(t, sender, listenerwire.TaskSendPath+"?check=1", body),
			rig.request(t, sender, listenerwire.TaskSendPath, body))
	}
	raced := rig.startTogether(requests...)
	receipts := 0
	for _, call := range raced {
		answer := testwait.Receive(t, "a raced call's answer", call)
		if answer.Code != http.StatusOK {
			requireTaskOutcomeUnknown(t, "a raced call that did not send", answer)
			continue
		}
		if got := requireMessageReceipt(t, "a raced call's receipt", answer, recipient.caller.Session); got != task {
			t.Fatalf("a raced call names task %s, want %s", got, task)
		}
		receipts++
	}
	if receipts == 0 {
		t.Fatalf("none of the %d raced calls answered with the receipt", len(raced))
	}
	requireTaskSends(t, "after the raced checks and repeats", sends, 1)
	if got := requireMessageReceipt(t, "a check after the raced calls",
		rig.call(t, sender, listenerwire.TaskSendPath+"?check=1", body), recipient.caller.Session); got != task {
		t.Fatalf("the check names task %s, want %s", got, task)
	}
	requireTaskSends(t, "after the check that followed the raced calls", sends, 1)
}

// A send that failed releases its hold but keeps the task on the message route, so the sender's next
// call sends it as a message at once, instead of waiting for the hold to lapse, also once the recipient
// takes native tasks.
func TestExactSessionTaskSendThatFailedLetsTheNextCallSendAtOnce(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	recipient := rig.registerTaskRecipient(t, false, "BETA")
	const message, call = "Rebuild the search index.", "failed-then-repeated"
	body := taskBody(sender, recipient.caller.Session, call, message)
	sends := watchTaskSends(t, rig, recipient.caller.Session, message)
	rig.deps.aroundTaskMessageSend = func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
		writeJSONError(w, http.StatusServiceUnavailable, "test: the send failed")
	}
	requireSendFailure(t, "the call whose send failed", rig.call(t, sender, listenerwire.TaskSendPath, body), "test: the send failed")
	requireTaskSends(t, "after the failed send", sends, 0)
	if record := readTaskRecord(t, rig, "BETA."+taskCallHex(sender.Session, call)); !record.ByMessage || record.ExpiresAt != 0 || record.Answer != "" {
		t.Fatalf("the task's record after the failed send: %+v; want it marked ByMessage, with no hold and no answer", record)
	}
	rig.deps.aroundTaskMessageSend = nil
	recipient.register(t, rig, true)
	requireMessageReceipt(t, "the sender's repeat right after the failed send, with the recipient taking native tasks",
		rig.call(t, sender, listenerwire.TaskSendPath, body), recipient.caller.Session)
	select {
	case wake := <-recipient.wakes:
		t.Fatalf("the repeat offered task %s natively", wake)
	default:
	}
	requireTaskSends(t, "after the repeat", sends, 1)
}

// A call that reaches the hold half a second before its 12-second deadline still holds the task for
// the floor of two seconds and then for the two seconds its answer write may take, four seconds in all:
// a check 3.9 seconds after the hold was written, past the call's deadline, answers that the outcome is
// not known yet and sends nothing.
func TestExactSessionTaskHoldWrittenLateStandsForItsFloor(t *testing.T) {
	rig := newTaskRouteRig(t)
	fake := clocktest.New(time.Now())
	rig.deps.clock = fake
	sender := taskSender("BETA")
	recipient := rig.registerTaskRecipient(t, false, "BETA")
	const message, call = "Archive the old build logs.", "held-late"
	body := taskBody(sender, recipient.caller.Session, call, message)
	sends := watchTaskSends(t, rig, recipient.caller.Session, message)
	var late sync.Once
	rig.deps.beforeTaskHold = func() { late.Do(func() { fake.Advance(11500 * time.Millisecond) }) }
	held := holdTaskSends(t, rig)
	first := rig.start(t, sender, listenerwire.TaskSendPath, body)
	testwait.Receive(t, "the first call's send to start", held.sending)
	fake.Advance(3900 * time.Millisecond)
	// The listener clock stands still, so a check that waited for the held send would never answer: wait a request's
	// budget of real time, and fail then.
	check, answered := testwait.Within(rig.start(t, sender, listenerwire.TaskSendPath+"?check=1", body), taskRequestBudget)
	if !answered {
		t.Fatalf("a check 3.9 s after the late hold was written did not answer within %s, want it to answer at once that the outcome is not known yet", taskRequestBudget)
	}
	requireTaskOutcome(t, "a check 3.9 s after the late hold was written", check,
		unknownTaskMessage("agent-task-"+taskCallHex(sender.Session, call)))
	held.fail()
	requireSendFailure(t, "the call whose send was held", testwait.Receive(t, "the first call's answer", first), heldSendFailure)
	requireTaskSends(t, "after the check", sends, 0)
}

// While a call sends a task as a message, a repeat of the call answers at once that the outcome is not
// known yet, also when the recipient takes native tasks by then: the repeat neither waits for the
// sending call's answer nor offers the task natively.
func TestExactSessionTaskHoldAnswersARepeatAtOnceWhenTheRecipientTakesNativeTasks(t *testing.T) {
	rig := newTaskRouteRig(t)
	// The listener clock stands still, so a repeat that waited for the sending call's answer would
	// never answer.
	rig.deps.clock = clocktest.New(time.Now())
	sender := taskSender("BETA")
	recipient := rig.registerTaskRecipient(t, false, "BETA")
	const message, call = "Renew the signing certificate.", "repeated-while-held"
	body := taskBody(sender, recipient.caller.Session, call, message)
	sends := watchTaskSends(t, rig, recipient.caller.Session, message)
	held := holdTaskSends(t, rig)
	first := rig.start(t, sender, listenerwire.TaskSendPath, body)
	testwait.Receive(t, "the first call's send to start", held.sending)
	recipient.register(t, rig, true)
	repeat, answered := testwait.Within(rig.start(t, sender, listenerwire.TaskSendPath, body), taskRequestBudget)
	if !answered {
		t.Fatalf("a repeat while the first call sends did not answer within %s, want it to answer at once that the outcome is not known yet", taskRequestBudget)
	}
	requireTaskOutcome(t, "a repeat while the first call sends, with the recipient taking native tasks", repeat,
		unknownTaskMessage("agent-task-"+taskCallHex(sender.Session, call)))
	select {
	case wake := <-recipient.wakes:
		t.Fatalf("the repeat offered task %s natively", wake)
	default:
	}
	held.fail()
	requireSendFailure(t, "the call whose send was held", testwait.Receive(t, "the first call's answer", first), heldSendFailure)
	requireTaskSends(t, "after the repeat", sends, 0)
}

// A task sent as a message whose answer the listener could not write is never offered natively, also
// once its hold lapsed and the recipient takes native tasks again: a check sends it as a message again,
// which the stream keeps once, and answers with its receipt.
func TestExactSessionTaskSentAsAMessageIsNeverOfferedNativelyWhenItsAnswerWasLost(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	recipient := rig.registerTaskRecipient(t, false, "BETA")
	const message, call = "Reconcile the billing ledger.", "answer-lost"
	body := taskBody(sender, recipient.caller.Session, call, message)
	sends := watchTaskSends(t, rig, recipient.caller.Session, message)
	key := "BETA." + taskCallHex(sender.Session, call)
	var lost taskClaim
	rig.deps.aroundTaskMessageSend = func(w http.ResponseWriter, r *http.Request, send http.Handler) {
		send.ServeHTTP(w, r)
		// Another write moves the hold's revision, so the answer write that follows fails.
		store, err := rig.deps.openTaskClaims(r.Context(), false)
		if err != nil {
			t.Errorf("open the task store: %v", err)
			return
		}
		hold, revision, err := readTaskClaim(r.Context(), store, key)
		if err == nil {
			_, err = writeTaskClaim(r.Context(), store, key, hold, revision)
		}
		if err != nil {
			t.Errorf("move the hold's revision: %v", err)
		}
		lost = hold
	}
	task := requireMessageReceipt(t, "the sender's first call", rig.call(t, sender, listenerwire.TaskSendPath, body), recipient.caller.Session)
	rig.deps.aroundTaskMessageSend = nil
	requireTaskSends(t, "after the first call", sends, 1)
	stored, found := storedTaskMessage(t, rig, recipient.caller.Session)
	if !found || !bytes.Contains(stored.Data, []byte(message)) {
		t.Fatalf("after the first call the stream holds %v for %s, want the task's text", stored, recipient.caller.Session)
	}
	store, err := rig.deps.openTaskClaims(testwait.Context(t), false)
	if err != nil {
		t.Fatalf("open the task store: %v", err)
	}
	if after, _, err := readTaskClaim(testwait.Context(t), store, key); err != nil || after.Answer != "" {
		t.Fatalf("the task's record after the first call: %+v, %v; want no answer, or the case below proves nothing", after, err)
	}
	recipient.register(t, rig, true)
	testwait.Until(t, "the hold of the call whose answer was lost to lapse", func() (struct{}, bool) {
		return struct{}{}, time.Now().UnixNano() > lost.ExpiresAt
	})
	if got := requireMessageReceipt(t, "a check once the hold lapsed, with the recipient taking native tasks",
		rig.call(t, sender, listenerwire.TaskSendPath+"?check=1", body), recipient.caller.Session); got != task {
		t.Fatalf("the check names task %s, want %s", got, task)
	}
	select {
	case wake := <-recipient.wakes:
		t.Fatalf("the check offered task %s natively", wake)
	default:
	}
	requireTaskSends(t, "after the check, which sends the message again", sends, 2)
	if again, found := storedTaskMessage(t, rig, recipient.caller.Session); !found || again.Sequence != stored.Sequence {
		t.Fatalf("after the check the stream holds %v for %s, want only the message at sequence %d", again, recipient.caller.Session, stored.Sequence)
	}
}

// A sender that hangs up while its send fails leaves no hold behind: the release is written although
// the sender has gone, so a repeat sends at once.
func TestExactSessionTaskSenderThatHangsUpWhileTheSendFailsLeavesNoHold(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	failedTo := rig.registerTaskRecipient(t, false, "BETA")
	const failedMessage = "Rotate the deploy token."
	failedBody := taskBody(sender, failedTo.caller.Session, "hung-up-then-failed", failedMessage)
	failedSends := watchTaskSends(t, rig, failedTo.caller.Session, failedMessage)
	run, hangUp := rig.callHangingUp(t, sender, listenerwire.TaskSendPath, failedBody)
	rig.deps.aroundTaskMessageSend = func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
		hangUp()
		writeJSONError(w, http.StatusServiceUnavailable, "test: the sender hung up")
	}
	if failed := run(); failed.Code != http.StatusServiceUnavailable {
		t.Fatalf("the call whose sender hung up: HTTP %d %s, want the send's 503", failed.Code, failed.Body)
	}
	rig.deps.aroundTaskMessageSend = nil
	requireMessageReceipt(t, "a repeat right after the sender hung up and the send failed",
		rig.call(t, sender, listenerwire.TaskSendPath, failedBody), failedTo.caller.Session)
	requireTaskSends(t, "after the repeat", failedSends, 1)
}

// A sender that hangs up after its send stored the message leaves no hold behind: the answer is
// written although the sender has gone, so a check answers with the receipt at once.
func TestExactSessionTaskSenderThatHangsUpAfterTheSendLeavesNoHold(t *testing.T) {
	rig := newTaskRouteRig(t)
	sender := taskSender("BETA")
	sentTo := rig.registerTaskRecipient(t, false, "BETA")
	const sentMessage = "Prune the stale branches."
	sentBody := taskBody(sender, sentTo.caller.Session, "hung-up-after-the-send", sentMessage)
	sentSends := watchTaskSends(t, rig, sentTo.caller.Session, sentMessage)
	run, hangUp := rig.callHangingUp(t, sender, listenerwire.TaskSendPath, sentBody)
	rig.deps.aroundTaskMessageSend = func(w http.ResponseWriter, r *http.Request, send http.Handler) {
		send.ServeHTTP(w, r)
		hangUp()
	}
	task := requireMessageReceipt(t, "the call whose sender hung up after the send", run(), sentTo.caller.Session)
	rig.deps.aroundTaskMessageSend = nil
	if got := requireMessageReceipt(t, "a check right after the sender hung up",
		rig.call(t, sender, listenerwire.TaskSendPath+"?check=1", sentBody), sentTo.caller.Session); got != task {
		t.Fatalf("the check names task %s, want %s", got, task)
	}
	requireTaskSends(t, "after the check", sentSends, 1)
}

// A recipient that is not live but whose registration stands gets the task as a stored message, as the
// send route stores a message for it. A recipient whose registration is gone is still refused.
func TestExactSessionTaskReachesARecipientThatIsNotLiveAsAMessage(t *testing.T) {
	rig := newTaskRouteRig(t)
	quiet := rig.registerTaskRecipient(t, true, "BETA")
	stopped := rig.registerTaskRecipient(t, true, "BETA")
	if err := rig.deps.sessions.Delete(testwait.Context(t), stopped.caller.Session); err != nil {
		t.Fatalf("stop %s: %v", stopped.caller.Session, err)
	}
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Second)
	if _, state := rig.deps.sessions.Lookup(quiet.caller.Session); state != session.Unresponsive {
		t.Fatalf("%s reads %s past its live window, want unresponsive: the case below would prove nothing", quiet.caller.Session, state)
	}
	sender := taskSender("BETA")
	const message = "Pick up the handover notes."
	requireMessageReceipt(t, "the sender's answer for the recipient that is not live",
		rig.call(t, sender, listenerwire.TaskSendPath, taskBody(sender, quiet.caller.Session, "not-live", message)), quiet.caller.Session)
	stored, found := storedTaskMessage(t, rig, quiet.caller.Session)
	if !found || !bytes.Contains(stored.Data, []byte(message)) || !bytes.Contains(stored.Data, []byte(`"dispatch_deliberate":true`)) {
		t.Fatalf("the stream holds %v for the recipient that is not live, want the task's text as a deliberate message", stored)
	}
	select {
	case wake := <-quiet.wakes:
		t.Fatalf("the recipient that is not live got a native task wake for %s", wake)
	default:
	}
	gone := rig.call(t, sender, listenerwire.TaskSendPath, taskBody(sender, stopped.caller.Session, "gone", message))
	if gone.Code != http.StatusNotFound || !bytes.Contains(gone.Body.Bytes(), []byte("no live recipient for this exact-session task")) {
		t.Fatalf("the task to a recipient whose registration is gone: HTTP %d %s, want 404", gone.Code, gone.Body)
	}
	requireNoStoredTaskMessage(t, rig, "the task to the recipient whose registration is gone", stopped.caller.Session)
}
