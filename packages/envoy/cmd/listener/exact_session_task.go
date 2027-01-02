package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const taskRequestBudget = 12 * time.Second
const taskCallIDLimit = 256

// taskHoldFloor is the least time a hold stands after it is written. The send itself still ends at the
// call's deadline; the floor keeps a hold written close to that deadline from lapsing while the send
// returns. taskAnswerWriteBudget bounds the write that releases a hold or keeps the answer, and the
// hold stands that much longer, so that it outlasts the write.
const taskHoldFloor = 2 * time.Second
const taskAnswerWriteBudget = 2 * time.Second

type taskBinding struct {
	Instance string
	Digest   string
	ProofKey string
}

type taskClaim struct {
	RequestHash [sha256.Size]byte
	Recipient   string
	Binding     taskBinding
	OfferID     string
	ExpiresAt   int64
	ReadOnly    bool
	Claimed     bool
	Answer      string
	// ByMessage says a call sends the task as an ordinary message. The listener writes it before the
	// send, so it stands also when the send stored the message and the answer was never written: the
	// task is then never offered natively, and a later call sends it as a message again, which the
	// stream keeps once.
	ByMessage bool
}

func taskHex(text string) ([]byte, bool) {
	if len(text) != 2*sha256.Size || strings.ToLower(text) != text {
		return nil, false
	}
	raw, err := hex.DecodeString(text)
	return raw, err == nil
}

func taskReceiverCaller(r *http.Request, sessionID string) (ciphertoken.Caller, bool) {
	caller, bound := brokerCaller(r)
	return caller, bound && sessionID != "" && caller.Session == sessionID && caller.KeyThumbprint != "" &&
		!caller.ReadOnly && !caller.ResultsOnly && !caller.ApproveOnly && !caller.DeploysOnly &&
		!caller.Delegated && !daemonCaller(r)
}

func bindTaskRegistration(w http.ResponseWriter, r *http.Request, body *listenerwire.SubscribeRequest) bool {
	if body.TaskReceiveKeyHash == "" {
		return true
	}
	if _, bound := brokerCaller(r); !bound {
		// Legacy credentials can still register ordinary delivery.
		body.TaskReceiveKeyHash = ""
		body.Capabilities = slices.DeleteFunc(body.Capabilities, func(capability string) bool {
			return capability == listenerwire.TaskCapability
		})
		return true
	}
	if _, ok := taskHex(body.TaskReceiveKeyHash); !ok || strings.TrimSpace(body.ClientInstanceID) == "" ||
		!subscribeDelivery(*body).Consumer || !hasCapability(body.Capabilities, listenerwire.TaskCapability) {
		writeJSONError(w, http.StatusBadRequest, "native task registration requires a receive key hash, client instance and task-ready consumer")
		return false
	}
	caller, ok := taskReceiverCaller(r, body.SessionID)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "native task registration requires the session's authenticated key")
		return false
	}
	body.TaskReceiveProofKey = caller.KeyThumbprint
	return true
}

func taskBindingOf(entry session.SessionEntry) taskBinding {
	if entry.Delivery != session.DeliveryConsumer || !hasCapability(entry.Capabilities, listenerwire.TaskCapability) {
		return taskBinding{}
	}
	return taskBinding{Instance: entry.ClientInstanceID, Digest: entry.TaskReceiveKeyHash, ProofKey: entry.TaskReceiveProofKey}
}

func (b taskBinding) ready() bool {
	_, valid := taskHex(b.Digest)
	return b.Instance != "" && b.ProofKey != "" && valid
}

func (b taskBinding) matches(other taskBinding) bool {
	return b.ready() && b.Instance == other.Instance && b.ProofKey == other.ProofKey &&
		subtle.ConstantTimeCompare([]byte(b.Digest), []byte(other.Digest)) == 1
}

func taskPartitions(r *http.Request, projects []string) []string {
	held, edge := heldProjects(r)
	partitions := make([]string, 0, len(projects)+1)
	for _, project := range projects {
		if natsgrant.SessionToken(project) && (!edge || slices.Contains(held, project)) {
			partitions = append(partitions, project)
		}
	}
	if !edge && len(projects) == 0 {
		partitions = append(partitions, listenerwire.TaskSharedPartition)
	}
	return partitions
}

func sendTaskHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body json.RawMessage
		if status, message := readAPIBody(w, r, &body); status != 0 {
			writeJSONError(w, status, message)
			return
		}
		request, valid := exactTaskRequest(body)
		if !valid || request.Delivery != listenerwire.TaskMode {
			writeJSONError(w, http.StatusBadRequest, "this route requires delivery: task")
			return
		}
		if strings.HasPrefix(request.Message, "inbound-keep-") && strings.HasSuffix(request.Message, "-agent-task") {
			writeJSONError(w, http.StatusForbidden, "Task E restored refusal agent-task")
			return
		}
		caller, bound := brokerCaller(r)
		if !bound || !caller.AgentEnrolled || caller.Session == "" || caller.Session != request.SourceSession ||
			caller.Person == "" || caller.Service != "" || caller.ReadOnly || caller.ResultsOnly || caller.ApproveOnly ||
			caller.Delegated || caller.DeploysOnly || daemonCaller(r) {
			writeJSONError(w, http.StatusForbidden, "an enrolled agent must send the task from its own session")
			return
		}
		message := strings.TrimSpace(request.Message)
		if !natsgrant.SessionToken(request.SourceSession) || !natsgrant.SessionToken(request.TargetSession) ||
			isTaskSubagentAddress(request.SourceSession) || isTaskSubagentAddress(request.TargetSession) ||
			strings.TrimSpace(request.CallID) == "" || len(request.CallID) > taskCallIDLimit || message == "" ||
			strings.HasPrefix(message, "/") || strings.HasPrefix(message, "!") {
			writeJSONError(w, http.StatusBadRequest, "task needs an exact source and recipient session, a bounded call_id, and non-command text")
			return
		}
		checkOnly := false
		if values, named := r.URL.Query()["check"]; named {
			if len(values) != 1 || values[0] != "1" {
				writeJSONError(w, http.StatusBadRequest, "native task check must be supplied once as check=1")
				return
			}
			checkOnly = true
		}
		deadline := d.clk().Now().Add(taskRequestBudget)
		ctx, cancel := d.clk().WithDeadline(r.Context(), deadline)
		ctx, _ = clock.WithShownDeadline(ctx)
		defer cancel()
		entry, state, err := d.shownSessionEntry(ctx, r, request.TargetSession, sendRequestBound(sendSessionReadTimeout), notGone)
		hidden, scopeErr := edgeScopeOf(r, nil).hidesConfirmed(ctx, d.sessions, request.TargetSession, entry, err)
		if scopeErr != nil || (err != nil && !errors.Is(err, nats.ErrKeyNotFound)) {
			writeJSONError(w, http.StatusServiceUnavailable, "could not read the recipient's registration")
			return
		}
		if hidden || err != nil {
			writeJSONError(w, http.StatusNotFound, "no live recipient for this exact-session task")
			return
		}
		current, found, err := d.sessions.StoredByWriter(ctx, request.TargetSession)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "could not confirm the recipient's registration")
			return
		}
		if !found || !edgeScopeOf(r, nil).shows(current) || d.privateProjects.holdOf(r).unseen(entryScope(current)) != nil ||
			d.sessions.EntryState(current) == session.Gone {
			writeJSONError(w, http.StatusNotFound, "no live recipient for this exact-session task")
			return
		}
		binding := taskBindingOf(current)
		project, shared := taskPartition(taskPartitions(r, caller.Projects), taskPartitions(r, current.Projects))
		if !sessionIsLive(state) || d.sessions.EntryState(current) != session.Live || !binding.ready() || !shared {
			// No listener refuses a deliberate message: a recipient that cannot take this task natively,
			// because it is not live, takes no native task, or shares no project with the sender, gets it
			// by ordinary delivery, as the send route stores a message for any session that is not gone.
			d.sendTaskAsMessage(ctx, w, r, logger, request, project, checkOnly, deadline)
			return
		}
		d.serveTaskCall(ctx, w, r, logger, request, binding, project, checkOnly, deadline)
	}
}

// taskPartition is the first of the sender's task partitions that the recipient also holds. With none
// shared, it is the sender's first partition, or the shared partition, and false.
func taskPartition(sender, recipient []string) (string, bool) {
	for _, project := range sender {
		if slices.Contains(recipient, project) {
			return project, true
		}
	}
	if len(sender) > 0 {
		return sender[0], false
	}
	return listenerwire.TaskSharedPartition, false
}

// sendTaskAsMessage delivers a task as an ordinary message from the sending session, through the
// send route and every rule it applies, and keeps the call's answer so a check or a repeat of the
// same call finds it. A call whose native offer the recipient took, or could still take, is never
// sent again as a message. A check sends only a task whose native offer expired with no claim: the
// sender's tool retries only by check, and a claim after expiry is refused, so the recipient can get
// the text only from this message. A check with no earlier call sends nothing. The call holds the task
// while it sends, so a repeat or check of the same call that arrives meanwhile sends nothing.
func (d *listenerDeps) sendTaskAsMessage(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, request listenerwire.TaskSendRequest, project string, checkOnly bool, deadline time.Time) {
	hash := sha256.Sum256([]byte(request.SourceSession + "\x00" + request.CallID))
	id := hex.EncodeToString(hash[:])
	taskID, key := taskIDPrefix+id, project+"."+id
	store, err := d.openTaskClaims(ctx, !checkOnly)
	if checkOnly && bus.BucketMissing(err) {
		writeJSONError(w, http.StatusNotFound, "no matching previous native task")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "the exact-session task store did not answer")
		return
	}
	claim := taskClaim{RequestHash: taskRequestHash(request), Recipient: request.TargetSession}
	prior, revision, err := readTaskClaim(ctx, store, key)
	switch {
	case err == nil && prior.RequestHash != claim.RequestHash:
		writeJSONError(w, http.StatusConflict, "this task call id already names another exact request")
		return
	case err == nil && prior.Answer != "":
		writeTaskAnswer(w, request.TargetSession, taskID, prior.Answer)
		return
	case err == nil && (prior.Claimed || prior.ReadOnly):
		writeTaskTaken(w, request.TargetSession, taskID)
		return
	case err == nil && prior.ExpiresAt > d.clk().Now().UnixNano():
		writeTaskUnknown(w, taskID)
		return
	case err == nil:
		// The native offer expired with no claim, so the recipient never saw the task.
	case !errors.Is(err, nats.ErrKeyNotFound):
		writeTaskUnknown(w, taskID)
		return
	case checkOnly:
		writeJSONError(w, http.StatusNotFound, "no matching previous native task")
		return
	}
	// Hold the task by compare-and-set before sending it: a repeat or check of the same call that reads
	// the hold answers that the outcome is not known yet, as for an open offer, and one that wrote first
	// makes this write fail. The send ends at this call's deadline, as ctx does. The hold stands until
	// that deadline, or taskHoldFloor after this write if that is later, and then for the answer write:
	// a hold written close to the deadline so does not lapse while the send returns. A call that stopped
	// before it wrote its answer leaves the task to the next call once the hold lapses, and that call
	// sends it as a message again because the hold says ByMessage.
	claim.ByMessage = true
	hold := claim
	if d.beforeTaskHold != nil {
		d.beforeTaskHold()
	}
	holdUntil := d.clk().Now().Add(taskHoldFloor)
	if deadline.After(holdUntil) {
		holdUntil = deadline
	}
	hold.ExpiresAt = holdUntil.Add(taskAnswerWriteBudget).UnixNano()
	held, err := writeTaskClaim(ctx, store, key, hold, revision)
	if err != nil {
		writeTaskUnknown(w, taskID)
		return
	}
	body, _ := json.Marshal(listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source: "agent", SourceSession: request.SourceSession, Message: request.Message, IdempotencyKey: taskID,
		},
		TargetSession: request.TargetSession,
	})
	send := r.Clone(ctx)
	send.URL.Path, send.URL.RawPath = sendRoute, ""
	send.Body, send.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	answer := &taskSendAnswer{header: http.Header{}}
	if d.aroundTaskMessageSend != nil {
		d.aroundTaskMessageSend(answer, send, sendHandler(d, logger))
	} else {
		sendHandler(d, logger).ServeHTTP(answer, send)
	}
	// The hold's release and the answer are written even when the sender has gone, so that a gone
	// sender leaves no hold that makes the next call wait.
	writeCtx, cancel := clock.WithShownTimeout(d.clk(), context.WithoutCancel(ctx), taskAnswerWriteBudget)
	defer cancel()
	if answer.status < http.StatusOK || answer.status >= http.StatusMultipleChoices {
		// The send failed, so end the hold: the next repeat or check sends the task again at once. Keep
		// ByMessage: a send that failed may still have stored the message, so the task stays off the
		// native route.
		hold.ExpiresAt = 0
		if _, err := writeTaskClaim(writeCtx, store, key, hold, held); err != nil {
			logger.Warn("listener could not release a task it failed to send as a message", slog.String("task_id", taskID))
		}
		answer.relay(w)
		return
	}
	claim.Answer = listenerwire.TaskSentAsMessage
	if _, err := writeTaskClaim(writeCtx, store, key, claim, held); err != nil {
		logger.Warn("listener could not keep the answer of a task sent as a message; the hold keeps it off the native route",
			slog.String("task_id", taskID))
	}
	writeTaskAnswer(w, request.TargetSession, taskID, claim.Answer)
}

// taskSendAnswer keeps a handler's answer until its caller decides what to answer.
type taskSendAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *taskSendAnswer) Header() http.Header { return a.header }

func (a *taskSendAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *taskSendAnswer) Write(data []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(data)
}

func (a *taskSendAnswer) relay(w http.ResponseWriter) {
	for name, values := range a.header {
		w.Header()[name] = values
	}
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body.Bytes())
}

func exactTaskRequest(body []byte) (listenerwire.TaskSendRequest, bool) {
	var request listenerwire.TaskSendRequest
	fields := map[string]*string{
		"source_session": &request.SourceSession,
		"target_session": &request.TargetSession,
		"call_id":        &request.CallID,
		"message":        &request.Message,
		"delivery":       &request.Delivery,
	}
	valid := readTaskFields(body, fields)
	return request, valid
}

func readTaskFields(body []byte, fields map[string]*string) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return false
	}
	for dec.More() {
		token, err := dec.Token()
		name, _ := token.(string)
		field := fields[name]
		if err != nil || field == nil || dec.Decode(field) != nil || *field == "" {
			return false
		}
		delete(fields, name)
	}
	return len(fields) == 0
}

func (d *listenerDeps) openTaskClaims(ctx context.Context, mayCreate bool) (bus.KeyValue, error) {
	conn, js := d.client.Connection(), d.client.JS()
	store, err := bus.OpenKeyValue(ctx, conn, js, bus.TaskClaimsBucket)
	if !mayCreate || !bus.BucketMissing(err) {
		return store, err
	}
	return bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket: bus.TaskClaimsBucket, Storage: nats.FileStorage, History: 1, Replicas: max(1, d.taskReplicas),
	})
}

const taskIDPrefix = "agent-task-"

func taskRequestHash(request listenerwire.TaskSendRequest) [sha256.Size]byte {
	body, _ := json.Marshal(request)
	return sha256.Sum256(body)
}

func readTaskClaim(ctx context.Context, store bus.KeyValue, key string) (taskClaim, uint64, error) {
	var claim taskClaim
	got, err := store.GetFromLeader(ctx, key)
	if err != nil {
		return claim, 0, err
	}
	err = json.Unmarshal(got.Value(), &claim)
	return claim, got.Revision(), err
}

func writeTaskClaim(ctx context.Context, store bus.KeyValue, key string, claim taskClaim, revision uint64) (uint64, error) {
	body, _ := json.Marshal(claim)
	return store.UpdateWithin(ctx, key, body, revision)
}

func taskOfferSubject(project, offerID string) string {
	return listenerwire.TaskOfferPrefix + project + "." + offerID
}

func taskOfferReplyMatch(reply, project string) bool {
	rest, ok := strings.CutPrefix(reply, listenerwire.TaskOfferReplyPrefix+project+".")
	machine, nonce, two := strings.Cut(rest, ".")
	return ok && two && natsgrant.SessionToken(machine) && natsgrant.SessionToken(nonce)
}

func (d *listenerDeps) serveTaskCall(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, request listenerwire.TaskSendRequest, binding taskBinding, project string, checkOnly bool, deadline time.Time) {
	hash := sha256.Sum256([]byte(request.SourceSession + "\x00" + request.CallID))
	id := hex.EncodeToString(hash[:])
	taskID, key := taskIDPrefix+id, project+"."+id
	store, err := d.openTaskClaims(ctx, !checkOnly)
	if checkOnly && bus.BucketMissing(err) {
		writeJSONError(w, http.StatusNotFound, "no matching previous native task")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "the exact-session task store did not answer")
		return
	}
	claim := taskClaim{
		RequestHash: taskRequestHash(request), Recipient: request.TargetSession, Binding: binding,
		OfferID: rand.Text(), ExpiresAt: deadline.UnixNano(),
	}
	prior, revision, err := readTaskClaim(ctx, store, key)
	if err == nil {
		if prior.RequestHash != claim.RequestHash {
			writeJSONError(w, http.StatusConflict, "this task call id already names another exact request")
			return
		}
		if prior.Answer != "" {
			writeTaskAnswer(w, request.TargetSession, taskID, prior.Answer)
			return
		}
		if prior.ByMessage {
			// A call sent this task as a message, or is sending it, so the recipient may hold it already:
			// it is never offered natively, and only the message route answers or sends it again.
			d.sendTaskAsMessage(ctx, w, r, logger, request, project, checkOnly, deadline)
			return
		}
		if prior.ExpiresAt > d.clk().Now().UnixNano() {
			d.waitForTaskAnswer(ctx, w, store, key, taskID, request.TargetSession, prior.Claimed || prior.ReadOnly)
			return
		}
		claim.ReadOnly = prior.Claimed || prior.ReadOnly
	} else if !errors.Is(err, nats.ErrKeyNotFound) {
		writeTaskUnknown(w, taskID)
		return
	} else if checkOnly {
		writeJSONError(w, http.StatusNotFound, "no matching previous native task")
		return
	}
	frame, _ := json.Marshal(listenerwire.TaskFrame{
		TaskSendRequest: request, TaskID: taskID, Instance: binding.Instance,
		ReadOnly: claim.ReadOnly, OfferID: claim.OfferID,
	})
	conn := d.client.Connection()
	sub, err := conn.Subscribe(taskOfferSubject(project, claim.OfferID), func(msg *nats.Msg) {
		if ctx.Err() == nil && len(msg.Data) == 0 && taskOfferReplyMatch(msg.Reply, project) {
			_ = msg.Respond(frame)
		}
	})
	if err != nil {
		writeTaskUnknown(w, taskID)
		return
	}
	defer sub.Unsubscribe()
	if err := conn.FlushWithContext(ctx); err != nil {
		writeTaskUnknown(w, taskID)
		return
	}
	if _, err := writeTaskClaim(ctx, store, key, claim, revision); err != nil {
		if bus.IsCASConflict(err) {
			saved, _, readErr := readTaskClaim(ctx, store, key)
			if readErr == nil && saved.RequestHash != claim.RequestHash {
				writeJSONError(w, http.StatusConflict, "this task call id already names another exact request")
				return
			}
		}
		writeTaskUnknown(w, taskID)
		return
	}
	wake, _ := json.Marshal(listenerwire.TaskWake{TaskID: taskID})
	if err := conn.Publish(listenerwire.TaskSubjectPrefix+request.TargetSession, wake); err != nil {
		logger.Warn("listener could not send the exact-session task wake")
		writeTaskUnknown(w, taskID)
		return
	}
	d.waitForTaskAnswer(ctx, w, store, key, taskID, request.TargetSession, claim.ReadOnly)
}

// waitForTaskAnswer answers the recipient's receipt, or at the deadline says whether the recipient
// took the task: a busy recipient takes it at once and answers once its current work ends.
func (d *listenerDeps) waitForTaskAnswer(ctx context.Context, w http.ResponseWriter, store bus.KeyValue, key, taskID, recipient string, taken bool) {
	for d.clk().Sleep(ctx, 100*time.Millisecond) == nil {
		claim, _, err := readTaskClaim(ctx, store, key)
		if err != nil {
			continue
		}
		if claim.Answer != "" {
			writeTaskAnswer(w, recipient, taskID, claim.Answer)
			return
		}
		taken = taken || claim.Claimed || claim.ReadOnly
	}
	if taken {
		writeTaskTaken(w, recipient, taskID)
		return
	}
	writeTaskUnknown(w, taskID)
}

// writeTaskTaken says the recipient took the task and has not answered yet.
func writeTaskTaken(w http.ResponseWriter, recipient, taskID string) {
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{
		Code: "task_outcome_unknown",
		Error: "the recipient " + recipient + " took task " + taskID + " and has not answered yet; " +
			"keep its recipient and call id when checking the outcome",
	})
}

func taskRecipientHandler(d *listenerDeps, receipt bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		var body json.RawMessage
		if status, message := readAPIBody(w, r, &body); status != 0 {
			writeJSONError(w, status, message)
			return
		}
		var request listenerwire.TaskReceiptRequest
		fields := map[string]*string{
			"session_id": &request.SessionID, "client_instance_id": &request.ClientInstanceID,
			"task_id": &request.TaskID, "receive_key": &request.ReceiveKey,
		}
		if receipt {
			fields["offer_id"], fields["outcome"] = &request.OfferID, &request.Outcome
		}
		valid := readTaskFields(body, fields)
		id, prefixed := strings.CutPrefix(request.TaskID, taskIDPrefix)
		_, validID := taskHex(id)
		rawKey, validKey := taskHex(request.ReceiveKey)
		if !valid || !prefixed || !validID || !validKey || !natsgrant.SessionToken(request.SessionID) ||
			(receipt && request.Outcome != listenerwire.TaskAccepted) {
			writeJSONError(w, http.StatusBadRequest, "native task request fields are invalid")
			return
		}
		caller, authorized := taskReceiverCaller(r, request.SessionID)
		if !authorized {
			writeJSONError(w, http.StatusForbidden, "native task delivery requires the exact authenticated session")
			return
		}
		digest := sha256.Sum256(rawKey)
		binding := taskBinding{Instance: request.ClientInstanceID, Digest: hex.EncodeToString(digest[:]), ProofKey: caller.KeyThumbprint}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), sendRequestBound(listenerSendRequestBudget))
		defer cancel()
		current, found, err := d.sessions.StoredByWriter(ctx, request.SessionID)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "native task registration could not be confirmed")
			return
		}
		registered := taskBindingOf(current)
		if !found || d.sessions.EntryState(current) != session.Live || !registered.ready() || registered.Instance != binding.Instance {
			writeJSONError(w, http.StatusConflict, "native task registration is absent or superseded")
			return
		}
		if !registered.matches(binding) {
			writeJSONError(w, http.StatusForbidden, "native task receive key or authenticated key does not match")
			return
		}
		store, err := d.openTaskClaims(ctx, false)
		if bus.BucketMissing(err) {
			writeJSONError(w, http.StatusNotFound, "no matching native task")
			return
		}
		if err != nil {
			writeTaskUnknown(w, request.TaskID)
			return
		}
		for _, project := range taskPartitions(r, current.Projects) {
			key := project + "." + id
			claim, revision, err := readTaskClaim(ctx, store, key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				continue
			}
			if err != nil {
				writeTaskUnknown(w, request.TaskID)
				return
			}
			if claim.Recipient != request.SessionID {
				continue
			}
			if !claim.Binding.matches(binding) {
				writeJSONError(w, http.StatusConflict, "native task offer was made to another registration")
				return
			}
			d.receiveTask(ctx, w, store, key, claim, revision, project, request, receipt)
			return
		}
		writeJSONError(w, http.StatusNotFound, "no matching native task")
	}
}

func (d *listenerDeps) receiveTask(ctx context.Context, w http.ResponseWriter, store bus.KeyValue, key string, claim taskClaim, revision uint64, project string, request listenerwire.TaskReceiptRequest, receipt bool) {
	var frame listenerwire.TaskFrame
	if receipt {
		if !claim.Claimed || claim.OfferID != request.OfferID {
			writeJSONError(w, http.StatusConflict, "the native task has no matching claim for this receipt")
			return
		}
	} else {
		if claim.Claimed || claim.ExpiresAt <= d.clk().Now().UnixNano() {
			writeJSONError(w, http.StatusConflict, "the native task offer was already claimed or expired")
			return
		}
		reply := listenerwire.TaskOfferReplyPrefix + project + "." + bus.ListenerSpelling(d.taskMachine) + "." + rand.Text()
		answer, err := d.client.RequestCoreMessage(ctx, &nats.Msg{Subject: taskOfferSubject(project, claim.OfferID), Reply: reply})
		if err != nil || answer == nil || json.Unmarshal(answer.Data, &frame) != nil || frame.OfferID != claim.OfferID ||
			frame.TaskID != request.TaskID || frame.Instance != request.ClientInstanceID || frame.ReadOnly != claim.ReadOnly ||
			taskRequestHash(frame.TaskSendRequest) != claim.RequestHash {
			writeTaskUnknown(w, request.TaskID)
			return
		}
		claim.Claimed = true
		if !commitRecipientTask(ctx, w, store, key, request.TaskID, claim, revision) {
			return
		}
	}
	held, err := d.sessions.FenceTaskRegistration(ctx, request.SessionID, func(entry session.SessionEntry) bool {
		return claim.Binding.matches(taskBindingOf(entry)) &&
			(slices.Contains(entry.Projects, project) || (project == listenerwire.TaskSharedPartition && len(entry.Projects) == 0))
	})
	if err != nil {
		writeTaskUnknown(w, request.TaskID)
		return
	}
	if !held {
		writeJSONError(w, http.StatusConflict, "native task registration was superseded")
		return
	}
	if !receipt {
		writeJSON(w, http.StatusOK, frame)
		return
	}
	if claim.Answer != listenerwire.TaskAccepted {
		claim.Answer = listenerwire.TaskAccepted
		if !commitRecipientTask(ctx, w, store, key, request.TaskID, claim, revision) {
			return
		}
	}
	writeTaskAnswer(w, request.SessionID, request.TaskID, claim.Answer)
}

func commitRecipientTask(ctx context.Context, w http.ResponseWriter, store bus.KeyValue, key, taskID string, claim taskClaim, revision uint64) bool {
	if _, err := writeTaskClaim(ctx, store, key, claim, revision); err != nil {
		if bus.IsCASConflict(err) {
			writeJSONError(w, http.StatusConflict, "native task claim changed")
		} else {
			writeTaskUnknown(w, taskID)
		}
		return false
	}
	return true
}

func writeTaskAnswer(w http.ResponseWriter, recipient, taskID, answer string) {
	if answer == listenerwire.TaskAccepted {
		writeJSON(w, http.StatusOK, listenerwire.TaskReceipt{TaskID: taskID, Recipient: recipient, Delivery: listenerwire.TaskMode})
		return
	}
	if answer == listenerwire.TaskSentAsMessage {
		writeJSON(w, http.StatusOK, listenerwire.TaskReceipt{TaskID: taskID, Recipient: recipient, Delivery: listenerwire.TaskMessageDelivery})
		return
	}
	if answer == listenerwire.TaskRefused {
		writeJSONError(w, http.StatusConflict, "the recipient refused this task before calling the host")
		return
	}
	writeTaskUnknown(w, taskID)
}

func writeTaskUnknown(w http.ResponseWriter, taskID string) {
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{
		Code: "task_outcome_unknown", Error: "the task outcome is unknown for " + taskID + "; keep its recipient and call id when checking the outcome",
	})
}
