//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	intentSessionOne = "twobuild-intents-one"
	intentSessionTwo = "twobuild-intents-two"
)

const intentSweep = 2 * time.Second

const intentRelayWait = 120 * time.Second

type intentSend struct {
	key       string
	recipient string
	duplicate bool
}

func (s intentSend) post() string {
	id, _, _ := strings.Cut(s.key, ":")
	return id
}

type intentListener struct {
	url     string
	arrived chan heldSend

	mu       sync.Mutex
	answered []intentSend
	hold     chan struct{}
}

type heldSend struct {
	key  string
	gone <-chan struct{}
}

func startIntentListener(t *testing.T) *intentListener {
	t.Helper()
	l := &intentListener{arrived: make(chan heldSend, 64)}
	server := httptest.NewServer(http.HandlerFunc(l.serve))
	t.Cleanup(func() {
		l.letSendsAnswer()
		server.Close()
	})
	l.url = server.URL
	return l
}

func (l *intentListener) env() map[string]string {
	return map[string]string{"ENVOY_URL": l.url}
}

func (l *intentListener) quickSweepEnv() map[string]string {
	env := l.env()
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = intentSweep.String()
	return env
}

func (l *intentListener) holdSends() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hold == nil {
		l.hold = make(chan struct{})
	}
}

func (l *intentListener) letSendsAnswer() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hold != nil {
		close(l.hold)
		l.hold = nil
	}
}

func (l *intentListener) sends() []intentSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]intentSend(nil), l.answered...)
}

func (l *intentListener) sendsOf(id string) []intentSend {
	var of []intentSend
	for _, send := range l.sends() {
		if send.post() == id {
			of = append(of, send)
		}
	}
	return of
}

func (l *intentListener) storedOf(id string) []intentSend {
	var stored []intentSend
	for _, send := range l.sendsOf(id) {
		if !send.duplicate {
			stored = append(stored, send)
		}
	}
	return stored
}

func (l *intentListener) awaitSends(t *testing.T, count int, within time.Duration, what string) []heldSend {
	t.Helper()
	deadline := time.After(within)
	arrived := make([]heldSend, 0, count)
	for i := range count {
		select {
		case send := <-l.arrived:
			arrived = append(arrived, send)
		case <-deadline:
			t.Fatalf("%s: only %d of %d sends reached the listener within %v", what, i, count, within)
		}
	}
	return arrived
}

func requireSendCallersGone(t *testing.T, held ...heldSend) {
	t.Helper()
	for _, send := range held {
		select {
		case <-send.gone:
		case <-time.After(10 * time.Second):
			t.Fatalf("the caller of the send under %s never went away", send.key)
		}
	}
}

func (l *intentListener) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		_, _ = fmt.Fprintf(w, `{"session_id":%q,"title":%q,"state":"live","roles":[],"capabilities":["steer","aside","btw"]}`,
			session, session)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"session_id": intentSessionOne, "title": intentSessionOne, "state": "live", "roles": []string{}, "capabilities": []string{"steer", "aside", "btw"}},
			{"session_id": intentSessionTwo, "title": intentSessionTwo, "state": "live", "roles": []string{}, "capabilities": []string{"steer", "aside", "btw"}},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.Unmarshal(body, &send); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case l.arrived <- heldSend{key: send.IdempotencyKey, gone: r.Context().Done()}:
		default:
		}
		if !l.await(r) {
			return
		}
		l.mu.Lock()
		duplicate := false
		for _, prior := range l.answered {
			duplicate = duplicate || (prior.key == send.IdempotencyKey && prior.recipient == send.TargetSession)
		}
		l.answered = append(l.answered,
			intentSend{key: send.IdempotencyKey, recipient: send.TargetSession, duplicate: duplicate})
		envelope := fmt.Sprintf("envelope-%d", len(l.answered))
		l.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": envelope, "recipient": send.TargetSession, "state": "connected", "duplicate": duplicate,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *intentListener) await(r *http.Request) bool {
	l.mu.Lock()
	hold := l.hold
	l.mu.Unlock()
	if hold == nil {
		return true
	}
	select {
	case <-hold:
		return r.Context().Err() == nil
	case <-r.Context().Done():
		return false
	}
}

func TestThePreviousReleaseSendsNoDeliveryThisReleaseCommittedAgain(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	knowsIntents := hasTable(t, soloDatabase(t, build.executable()), "delivery_intents")
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuildsOf(t, build)
	listener := startIntentListener(t)
	previous := builds.startPrevious(t, listener.quickSweepEnv())
	current := builds.startCurrent(t, listener.env())

	current.call(t, http.MethodPost, "/api/v1/projects", `{"key":"TWD","name":"Two-build deliveries"}`, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	created := current.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"TWD","title":"Deliveries across a release","spec":"The relay sends each intent once."}`,
		http.StatusCreated)
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create the issue: %v: %s", err, created)
	}

	var comment struct {
		ID string `json:"id"`
	}
	answer := current.send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		jsonBody(t, map[string]any{
			"body":     "The mention of a release's first build.",
			"mentions": []map[string]string{{"target": "session:" + intentSessionOne}},
		}), asKeyed(dispatchTestLogin, "twobuild-intents-comment"))
	if answer.status != http.StatusCreated {
		t.Fatalf("this build's comment: %s", answer)
	}
	if err := json.Unmarshal(answer.body, &comment); err != nil || comment.ID == "" {
		t.Fatalf("decode this build's comment: %v: %s", err, answer.body)
	}
	var message struct {
		ID string `json:"id"`
	}
	answer = current.send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		jsonBody(t, map[string]any{
			"body": "The message of a release's first build.", "delivery": "aside",
			"target": "session:" + intentSessionOne,
		}), asKeyed(dispatchTestLogin, "twobuild-intents-message"))
	if answer.status != http.StatusCreated {
		t.Fatalf("this build's message: %s", answer)
	}
	if err := json.Unmarshal(answer.body, &message); err != nil || message.ID == "" {
		t.Fatalf("decode this build's message: %v: %s", err, answer.body)
	}
	var broadcast struct {
		Recipients []struct {
			SessionID string `json:"session_id"`
			Message   struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
		Excluded []map[string]any `json:"excluded"`
	}
	answer = current.send(t, http.MethodPost, "/api/v1/broadcasts",
		jsonBody(t, map[string]any{
			"body": "The broadcast of a release's first build.", "delivery": "aside",
			"session_ids": []string{intentSessionOne, intentSessionTwo},
		}), asKeyed(dispatchTestLogin, "twobuild-intents-broadcast"))
	if answer.status != http.StatusCreated {
		t.Fatalf("this build's broadcast: %s", answer)
	}
	if err := json.Unmarshal(answer.body, &broadcast); err != nil || len(broadcast.Recipients) != 2 {
		t.Fatalf("decode this build's broadcast: %v (excluded %v): %s", err, broadcast.Excluded, answer.body)
	}

	owed := map[string]string{
		comment.ID: "the mention",
		message.ID: "the message",
	}
	for _, recipient := range broadcast.Recipients {
		owed[recipient.Message.ID] = "the broadcast's copy for " + recipient.SessionID
	}

	for _, repeat := range []struct {
		what, path, body, key string
	}{
		{"comment", "/api/v1/issues/" + issue.Key + "/comments", jsonBody(t, map[string]any{
			"body":     "The mention of a release's first build.",
			"mentions": []map[string]string{{"target": "session:" + intentSessionOne}},
		}), "twobuild-intents-comment"},
		{"message", "/api/v1/issues/" + issue.Key + "/messages", jsonBody(t, map[string]any{
			"body": "The message of a release's first build.", "delivery": "aside",
			"target": "session:" + intentSessionOne,
		}), "twobuild-intents-message"},
		{"broadcast", "/api/v1/broadcasts", jsonBody(t, map[string]any{
			"body": "The broadcast of a release's first build.", "delivery": "aside",
			"session_ids": []string{intentSessionOne, intentSessionTwo},
		}), "twobuild-intents-broadcast"},
	} {
		if again := previous.send(t, http.MethodPost, repeat.path, repeat.body, asKeyed(dispatchTestLogin, repeat.key)); again.status >= http.StatusInternalServerError {
			t.Errorf("the %s's keyed repeat on the %s answered %s", repeat.what, builds.previousName(), again)
		}
	}
	if knowsIntents {
		testwait.Until(t, "the "+builds.previousName()+", which knows delivery intents and holds the publisher hold, to relay every delivery this build committed", func() ([]intentSend, bool) {
			stored := 0
			for id := range owed {
				stored += len(listener.storedOf(id))
			}
			return listener.sends(), stored >= len(owed)
		})
	} else {
		testwait.Span(t, 3*intentSweep, "No test state can show that the previous build never sends: its keyed "+
			"repeats and its delivery sweep run in its own process, outside synctest, and a send it made would "+
			"show only as one more send at the listener, which nothing later in the row waits for. Its sweep "+
			"passes once each intentSweep, so a send it would make lands inside three passes.")
		if sends := listener.sends(); len(sends) != 0 {
			t.Fatalf("the %s sent %d delivery of this build's writes under its keyed repeats and its sweep: %+v",
				builds.previousName(), len(sends), sends)
		}
	}

	for _, retry := range []struct {
		what, path, body string
	}{
		{"mention", "/api/v1/comments/" + comment.ID + "/deliveries", jsonBody(t, map[string]any{
			"delivery": "steer", "target": "session:" + intentSessionOne,
		})},
		{"message", "/api/v1/messages/" + message.ID + "/deliveries", jsonBody(t, map[string]any{"delivery": "aside"})},
	} {
		if again := previous.send(t, http.MethodPost, retry.path, retry.body, asUser(dispatchTestLogin)); again.status >= http.StatusInternalServerError {
			t.Errorf("the Retry of the %s on the %s answered %s", retry.what, builds.previousName(), again)
		}
	}
	for _, send := range listener.sends() {
		if _, ours := owed[send.post()]; !ours {
			t.Errorf("the %s sent %+v, which is no key of this build's writes", builds.previousName(), send)
		}
	}

	stop(t, previous)
	testwait.Until(t, "this build to relay every delivery it committed", func() ([]intentSend, bool) {
		sends := listener.sends()
		stored := 0
		for id := range owed {
			stored += len(listener.storedOf(id))
		}
		return sends, stored >= len(owed)
	})
	testwait.Span(t, 3*intentSweep, "No test state can show that this build stores no second copy: its "+
		"relay and its sweep run in its own process, outside synctest, and a second store would show only "+
		"at the listener. The span is three of the maintenance loop's passes (intentSweep), which give the "+
		"relay and the sweep a second pass each.")
	for id, what := range owed {
		if stored := listener.storedOf(id); len(stored) != 1 {
			t.Errorf("%s (%s) was stored %d times, want once: %+v", what, id, len(stored), listener.sendsOf(id))
		}
	}
	if t.Failed() {
		t.Logf("%s output:\n%s\n%s output:\n%s",
			builds.previousName(), previous.Output.String(), builds.currentName(), current.Output.String())
	}
}

func TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	knowsIntents := hasTable(t, soloDatabase(t, build.executable()), "delivery_intents")
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuildsOf(t, build)
	listener := startIntentListener(t)
	env := listener.env()
	env["DISPATCH_TEST_ENVOY_CALL_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	previous := builds.startPrevious(t, env)

	previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"TWL","name":"Left by the release before"}`, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	created := previous.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"TWL","title":"Deliveries a release left","spec":"The next build finishes them."}`,
		http.StatusCreated)
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create the issue: %v: %s", err, created)
	}

	listener.holdSends()
	commentID := previous.mention(t, issue.Key, "The mention the release before left.", "session:"+intentSessionOne)
	messageSent := make(chan httpAnswer, 1)
	go func() {
		answer, _ := previous.trySend(http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			jsonBody(t, map[string]any{
				"body": "The message the release before left.", "delivery": "aside",
				"target": "session:" + intentSessionOne,
			}), asUser(dispatchTestLogin))
		messageSent <- answer
	}()
	var held []heldSend
	if knowsIntents {
		held = listener.awaitSends(t, 1, 60*time.Second, "the previous build's mention")
		if answer := testwait.Receive(t, "the previous build's answer to the message's post", messageSent); answer.status != http.StatusCreated {
			t.Fatalf("the %s answered the message's post %d, want 201: %s", builds.previousName(), answer.status, answer.body)
		}
	} else {
		held = listener.awaitSends(t, 2, 60*time.Second, "the previous build's mention and message")
	}

	if err := previous.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the %s: %v", builds.previousName(), err)
	}
	previous.WaitExit(t, "SIGKILL")
	requireSendCallersGone(t, held...)
	listener.letSendsAnswer()
	if !knowsIntents {
		<-messageSent
	}
	if sends := listener.sends(); len(sends) != 0 {
		t.Fatalf("the listener answered %d send of the killed process, want none: %+v", len(sends), sends)
	}
	messageID := pendingMessageOfIssue(t, builds, issue.Key)

	ageOwedDeliveryAttempts(t, builds)

	current := builds.startCurrent(t, listener.env())
	owed := map[string]string{commentID: "the mention", messageID: "the message"}
	testwait.Until(t, "this build to finish the deliveries the previous release left", func() ([]intentSend, bool) {
		sends := listener.sends()
		return sends, len(sends) >= len(owed)
	})
	for id, what := range owed {
		if sends := listener.sendsOf(id); len(sends) != 1 {
			t.Errorf("%s (%s) was sent %d times, want once: %+v", what, id, len(sends), sends)
		}
	}
	testwait.Span(t, 5*time.Second, "No test state can show that this build sends no delivery twice: its "+
		"relay runs in its own process, outside synctest, and a second send would show only at the "+
		"listener. The span is the five seconds this row held for a second send before testsleep, more "+
		"than two of the maintenance loop's passes (intentSweep).")
	if sends := listener.sends(); len(sends) != len(owed) {
		t.Errorf("the listener took %d sends in all, want %d (one per delivery): %+v", len(sends), len(owed), sends)
	}
	if t.Failed() {
		t.Logf("%s output:\n%s", builds.currentName(), current.Output.String())
	}
}

func pendingMessageOfIssue(t *testing.T, builds *twoBuilds, key string) string {
	t.Helper()
	var id string
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select id::text from messages where issue_key = $1 and target is not null`, key).Scan(&id); err != nil {
		t.Fatalf("read the message the previous build left on %s: %v", key, err)
	}
	return id
}

const owedDeliveryAge = 5 * time.Minute

func ageOwedDeliveryAttempts(t *testing.T, builds *twoBuilds) {
	t.Helper()
	for _, table := range []string{"comment_deliveries", "message_deliveries"} {
		if _, err := builds.database.Pool.Exec(context.Background(), `
			update `+table+`
			set created_at = created_at - $1::interval,
			    claimed_at = claimed_at - $1::interval
			where state = 'pending'
		`, owedDeliveryAge); err != nil {
			t.Fatalf("age the pending attempts of %s: %v", table, err)
		}
	}
}

type storedTwoBuildSend struct {
	key, recipient string
	sequence       uint64
	duplicate      bool
	at, databaseAt time.Time
	callerGone     <-chan struct{}
	err            error
}

type storedTwoBuildListener struct {
	url      string
	registry *intentListener
	js       natsgo.JetStreamContext
	builds   *twoBuilds
	arrived  chan storedTwoBuildSend
	mu       sync.Mutex
	sends    int
}

func (l *storedTwoBuildListener) env() map[string]string {
	return map[string]string{"ENVOY_URL": l.url}
}

func (l *storedTwoBuildListener) quickSweepEnv() map[string]string {
	env := l.env()
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = intentSweep.String()
	return env
}

func (l *storedTwoBuildListener) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
		l.registry.serve(w, r)
		return
	}
	var send listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	item := contracts.AgentSendEnvelope(send.TargetSession, send.IdempotencyKey, contracts.Message{
		Source: send.Source, SourceSession: send.SourceSession, Text: send.Message, Payload: send.Payload,
	})
	data, err := json.Marshal(item)
	result := storedTwoBuildSend{key: send.IdempotencyKey, recipient: send.TargetSession, callerGone: r.Context().Done()}
	if err == nil {
		err = l.builds.database.Pool.QueryRow(r.Context(), `select clock_timestamp()`).Scan(&result.databaseAt)
	}
	if err == nil {
		var ack *natsgo.PubAck
		ack, err = l.js.Publish(item.Topic, data, natsgo.MsgId(bus.ForwardMsgID(item.DedupeKey, item.Topic)), natsgo.Context(r.Context()))
		if err == nil {
			result.sequence, result.duplicate = ack.Sequence, ack.Duplicate
		}
	}
	result.at, result.err = time.Now(), err
	l.mu.Lock()
	first := l.sends == 0
	l.sends++
	l.mu.Unlock()
	l.arrived <- result
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if first {
		<-r.Context().Done()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": item.EventID, "recipient": send.TargetSession, "state": "connected", "duplicate": result.duplicate,
	})
}

func (l *storedTwoBuildListener) requireNoSend(t *testing.T, when string) {
	t.Helper()
	select {
	case send := <-l.arrived:
		t.Fatalf("unexpected send %s: %+v", when, send)
	default:
	}
}

func (l *storedTwoBuildListener) nextSend(t *testing.T, parent context.Context, what string) storedTwoBuildSend {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	select {
	case send := <-l.arrived:
		return send
	case <-ctx.Done():
		t.Fatalf("%s: no send reached the listener: %v", what, ctx.Err())
		return storedTwoBuildSend{}
	}
}

func storedTwoBuildPublishing(process *dispatchProcess) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, process.url("/healthz"), nil)
	if err != nil {
		return false, err
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	var health struct {
		Publisher *bool `json:"outbox_publisher"`
	}
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		return false, err
	}
	if health.Publisher == nil {
		return false, fmt.Errorf("healthz has no outbox_publisher")
	}
	return *health.Publisher, nil
}
