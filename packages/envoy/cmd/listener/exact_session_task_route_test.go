package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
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
		instance: uuid.NewString(),
		key:      sha256.Sum256([]byte(uuid.NewString())),
		wakes:    make(chan string, 8),
	}
	registration := listenerwire.SubscribeRequest{
		SessionID: recipient.caller.Session, ClientInstanceID: recipient.instance, SelfSubscribed: true,
		Capabilities: []string{"steer"},
		Delivery:     &listenerwire.SubscribeDelivery{Consumer: true, Epoch: recipient.instance},
	}
	if native {
		digest := sha256.Sum256(recipient.key[:])
		registration.TaskReceiveKeyHash = hex.EncodeToString(digest[:])
		registration.Capabilities = []string{listenerwire.TaskCapability}
	}
	if answer := rig.call(t, recipient.caller, "/v1/interests/subscribe", registration); answer.Code != http.StatusOK {
		t.Fatalf("register the task recipient: %d %s", answer.Code, answer.Body)
	}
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
