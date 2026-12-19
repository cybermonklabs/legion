//go:build twobuild

// The delivery half of the two-build suite: what each build does with the other build's
// deliveries while both serve one Postgres and one NATS, which is what a rolling release runs
// (dispatch://INFRA-7343, R3: two builds lose and double no delivery). twobuild_harness_test.go
// holds the harness both rows start their builds with, and the previous release is the earlier
// build, as the dispatch-two-builds CI job runs it.
//
// The two rows are the two directions a release crosses:
//
//   TestThePreviousReleaseSendsNoDeliveryThisReleaseCommittedAgain - this build commits a mention,
//     a message and a broadcast while the previous build's process holds the outbox's publisher
//     hold. The previous build's keyed repeat of each write and its maintenance sweep send
//     nothing: a delivery this build committed is its intent's, and the previous build knows no
//     intent, nor can it take an attempt whose claim that write holds. Its Retry of the mention
//     and of the message opens an attempt of its own and does send - the release before this one
//     has no other way to retry - under the post's one key, which the stream holds to one copy.
//     This build then takes the hold and relays each intent, and every key is stored exactly
//     once: no delivery is lost and none is doubled (R3).
//
//   TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce - the previous build commits a
//     mention and a targeted message and is SIGKILLed while the listener holds its sends, so each
//     attempt is left pending under that process's claim with no intent beside it. This build's
//     relay adopts each and sends it once.
//
// Both rows deliver through one listener stand-in (intentListener): it answers every registry
// read as a live session that takes every mode, and records every send it answers under its
// idempotency key, which is the intent's dedupe id and begins with the id of the post it
// delivers. A send whose caller went away while the stand-in held it - the previous build's, at
// the SIGKILL - is answered and recorded by nothing: a message a dead process asked for reached
// no session.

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

	"github.com/sjawhar/envoy/internal/testwait"
)

// The two sessions the rows deliver to. Every session the stand-in is asked about is live, so
// these are names, not registrations.
const (
	intentSessionOne = "twobuild-intents-one"
	intentSessionTwo = "twobuild-intents-two"
)

// intentSweep is the maintenance loop's period for the previous build's process
// (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL), in place of the minute a deployment runs it at, so
// its delivery sweep makes several passes over the attempts this build committed inside the row's
// own window.
const intentSweep = 2 * time.Second

// intentRelayWait is how long a row waits for the build that holds the outbox hold to relay what
// it owes: the standby takes a hold its holder released within a second or two (outbox/lease.go),
// and the intent pass follows.
const intentRelayWait = 120 * time.Second

// intentSend is one send the stand-in answered: its key, its recipient, and whether the stand-in
// answered it as a repeat of a send it had already taken under that key, which stores nothing
// new, as the real listener answers a repeat inside contracts.DeliveryDuplicateWindow.
type intentSend struct {
	key       string
	recipient string
	duplicate bool
}

// post is the id of the comment or message the send delivers: the dedupe id its key is begins
// with that id (model.CommentMentionIdempotencyKey, and "<message id>:<delivery>").
func (s intentSend) post() string {
	id, _, _ := strings.Cut(s.key, ":")
	return id
}

// intentListener is the Envoy listener both builds deliver through (ENVOY_URL): an httptest
// server in the test process that knows every session asked about, serves the three routes a
// delivery calls (the registry read, the live list and the send), and records every send it
// answers. A send whose key and recipient it has already answered is answered as a duplicate and
// recorded as one, as the real listener answers a repeat: the stream holds the copy it already
// took and stores nothing new, which is what keeps one key to one delivery across two builds.
// While a hold stands no send is answered, and a held send whose caller goes away is never
// answered and never recorded.
type intentListener struct {
	url string
	// arrived carries every send that reached the listener, held or not, so a row can wait for a
	// send to be in flight before it kills the process that made it, and then for that caller to
	// have gone away.
	arrived chan heldSend

	mu       sync.Mutex
	answered []intentSend
	hold     chan struct{}
}

// heldSend is one send that reached the listener: its key, and the channel its caller's own
// going away closes.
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

// env is what a process delivering through this listener is started with.
func (l *intentListener) env() map[string]string {
	return map[string]string{"ENVOY_URL": l.url}
}

// quickSweepEnv is env with the maintenance sweep's period shortened, for the process whose
// delivery sweep a row runs over the other build's writes.
func (l *intentListener) quickSweepEnv() map[string]string {
	env := l.env()
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = intentSweep.String()
	return env
}

// holdSends keeps every send from now on unanswered until letSendsAnswer.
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

// sends is every send the listener has answered, in that order.
func (l *intentListener) sends() []intentSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]intentSend(nil), l.answered...)
}

// sendsOf is every send the listener answered for the post id, by its key.
func (l *intentListener) sendsOf(id string) []intentSend {
	var of []intentSend
	for _, send := range l.sends() {
		if send.post() == id {
			of = append(of, send)
		}
	}
	return of
}

// storedOf is every send of the post id the listener stored: the ones it did not answer as a
// repeat of a key it had already taken. One of them is one delivery.
func (l *intentListener) storedOf(id string) []intentSend {
	var stored []intentSend
	for _, send := range l.sendsOf(id) {
		if !send.duplicate {
			stored = append(stored, send)
		}
	}
	return stored
}

// awaitSends waits for count sends to have reached the listener, held or answered, and answers
// them; it fails the test when they do not arrive within within.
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

// requireSendCallersGone waits up to ten seconds for each held send's caller to have gone away, as
// every request a killed process made has, so nothing answers them: a send the listener answered
// to a dead process would be one the row did not mean to land.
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
	// The whole body is read before anything waits, so the server sees the request end and
	// notices its caller going away while a send is held.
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

// await keeps r unanswered while a hold stands, and reports whether it is still to be answered:
// false when its caller went away first.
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

// ───── this build's deliveries, the previous build holding the hold ─────────

func TestThePreviousReleaseSendsNoDeliveryThisReleaseCommittedAgain(t *testing.T) {
	t.Parallel()
	// Two processes of this row serve at once, so both slots are reserved before the first start.
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	listener := startIntentListener(t)
	// The previous build starts first, so it takes the outbox's publisher hold and this build is
	// its standby, relaying nothing while that stands - the arrangement of a rollout's first
	// minutes.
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

	// This build's three writes, each under an Idempotency-Key the previous build repeats below.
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

	// The previous build's keyed repeat of each write, which its key answers from the recovery
	// point, and several passes of its delivery sweep beside them. Neither sends anything: a
	// repeat opens no attempt, and the sweep's selection is the attempts no sender holds, which
	// the claim this build's writers took keeps it off. TestAnOldBuildSendsNoIntentOfANewBuildAgain
	// (internal/dispatch/api) drives that selection against an intent past the claim's lease.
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
	testwait.Span(t, 3*intentSweep, "No test state can show that the previous build never sends: its keyed "+
		"repeats and its delivery sweep run in its own process, outside synctest, and a send it made would "+
		"show only as one more send at the listener, which nothing later in the row waits for. Its sweep "+
		"passes once each intentSweep, so a send it would make lands inside three passes.")
	if sends := listener.sends(); len(sends) != 0 {
		t.Fatalf("the %s sent %d delivery of this build's writes under its keyed repeats and its sweep: %+v",
			builds.previousName(), len(sends), sends)
	}

	// A Retry of the mention and of the message on the previous build. Neither takes the attempt
	// this build's write opened, whose claim stands: that build's Retry opens an attempt of its
	// own instead and sends it (claimCommentDeliveryAttempt's last branch, at the previous
	// release). Such a send carries the post's one key, so the stream drops it as a repeat of
	// whichever send of that key landed first, and the key still stands for one delivery - which
	// is what the rows below hold.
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

	// The previous build leaves, as a rollout's last step: this build takes the hold and relays
	// each intent its own writes committed. Every key is then stored exactly once, whichever
	// build's send landed first.
	stop(t, previous)
	testwait.Until(t, "this build to relay every delivery it committed", func() ([]intentSend, bool) {
		sends := listener.sends()
		stored := 0
		for id := range owed {
			stored += len(listener.storedOf(id))
		}
		return sends, stored >= len(owed)
	})
	// A second pass of the relay, and of this build's own sweep, store nothing more.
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

// ───── the previous build's pending deliveries, finished by this build ──────

func TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce(t *testing.T) {
	t.Parallel()
	// The previous build's process and this build's, though they never serve at once here: the
	// lane's database is migrated by a process of each before the row starts either.
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	listener := startIntentListener(t)
	previous := builds.startPrevious(t, listener.env())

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

	// Every send the previous build makes from here is held at the listener, so its own sender
	// settles neither attempt: the process is killed with both in flight.
	listener.holdSends()
	commentID := previous.mention(t, issue.Key, "The mention the release before left.", "session:"+intentSessionOne)
	messageSent := make(chan httpAnswer, 1)
	go func() {
		// The previous build's message create sends inside the request, so this call returns only
		// once the send is answered, which the hold and then the kill see to.
		answer, _ := previous.trySend(http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			jsonBody(t, map[string]any{
				"body": "The message the release before left.", "delivery": "aside",
				"target": "session:" + intentSessionOne,
			}), asUser(dispatchTestLogin))
		messageSent <- answer
	}()
	held := listener.awaitSends(t, 2, 60*time.Second, "the previous build's mention and message")

	// The machine goes: no shutdown, no settle, both attempts left pending under the claim that
	// process took. The hold is released only once both held sends have lost their caller, so
	// neither is answered: a send the listener answered to a dead process would be a delivery
	// this row did not mean to land.
	if err := previous.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the %s: %v", builds.previousName(), err)
	}
	previous.WaitExit(t, "SIGKILL")
	requireSendCallersGone(t, held...)
	listener.letSendsAnswer()
	<-messageSent
	if sends := listener.sends(); len(sends) != 0 {
		t.Fatalf("the listener answered %d send of the killed process, want none: %+v", len(sends), sends)
	}
	messageID := pendingMessageOfIssue(t, builds, issue.Key)

	// An attempt a dead process left is owed only once it is older than the lease on it
	// (model.DeliveryClaimLapse, a minute of wall clock that no setting shortens): the sweep's
	// reading, which the relay's adoption takes, is of an attempt both opened and claimed longer
	// ago than that (model.OwedMentionAttemptSQL, api's owedMessageAttempt). This row is about
	// which build finishes such an attempt, so both times are put back here rather than waited
	// out; they stay well inside the duplicate window the same readings bound them by.
	ageOwedDeliveryAttempts(t, builds)

	// This build arrives, takes the hold nothing holds, and finishes each attempt once.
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

// pendingMessageOfIssue is the one targeted message of the issue, read from the database: the
// create that wrote it never answered, since the process was killed inside its send.
func pendingMessageOfIssue(t *testing.T, builds *twoBuilds, key string) string {
	t.Helper()
	var id string
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select id::text from messages where issue_key = $1 and target is not null`, key).Scan(&id); err != nil {
		t.Fatalf("read the message the previous build left on %s: %v", key, err)
	}
	return id
}

// ageOwedDeliveryAttempts puts every pending attempt and the claim on it five minutes back, past
// model.DeliveryClaimLapse, so the attempts the killed process left read as owed now rather than
// a minute from now. Five minutes is well inside contracts.DeliveryDuplicateWindow, past which
// neither reading owes an attempt at all.
func ageOwedDeliveryAttempts(t *testing.T, builds *twoBuilds) {
	t.Helper()
	for _, table := range []string{"comment_deliveries", "message_deliveries"} {
		if _, err := builds.database.Pool.Exec(context.Background(), `
			update `+table+`
			set created_at = created_at - interval '5 minutes',
			    claimed_at = claimed_at - interval '5 minutes'
			where state = 'pending'
		`); err != nil {
			t.Fatalf("age the pending attempts of %s: %v", table, err)
		}
	}
}
