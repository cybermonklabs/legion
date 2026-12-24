//go:build twobuild

// The delivery half of the two-build suite: what each build does with the other build's
// deliveries while both serve one Postgres and one NATS, which is what a rolling release runs
// (dispatch://INFRA-7343, R3: two builds lose and double no delivery). twobuild_harness_test.go
// holds the harness both rows start their builds with, and the previous release is the earlier
// build, as the dispatch-two-builds CI job runs it.
//
// The rows include both directions a release crosses:
//
//   TestThePreviousReleaseSendsNoDeliveryThisReleaseCommittedAgain - this build commits a mention,
//     a message and a broadcast while the previous build's process holds the outbox's publisher
//     hold. The previous build's keyed repeat of each write and its maintenance sweep send
//     nothing: a delivery this build committed is its intent's, and the previous build knows no
//     intent, nor can it take an attempt whose claim that write holds. Its Retry of the mention
//     opens an attempt of its own and does send - the release before this one has no other way
//     to retry - under the post's one key, which the stream holds to one copy; the message this
//     build wrote is a comment with no message side, which that build's message Retry does not find.
//     This build then takes the hold and relays each intent, and every key is stored exactly
//     once: no delivery is lost and none is doubled (R3). A previous build that knows intents -
//     the same-build pairing (dispatch_twobuild_same_test), or a release that carries them - is a
//     relay as this build is: holding the hold, it relays each intent this build committed, and
//     every key is again stored exactly once.
//
//   TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce - the previous build commits a
//     mention and a targeted message and is SIGKILLed while the listener holds its sends, so each
//     attempt is left pending under that process's claim with no intent beside it. This build's
//     relay adopts each and sends it once. While the killed process still counts as live
//     (processes.LiveWindow), this build leaves the message, which a build before release 1 wrote,
//     to that build's senders; it adopts it once the process has left the live registry.
//
//   TestThePreviousPublisherSendsANewAttemptAfterItsClaimLapses - the previous binary holds the
//     publisher hold past a real claim lapse, sends a new build's mention, and is killed after
//     JetStream stores it but before its outcome is recorded. The new binary sends the same key
//     after the old claim lapses, and the real stream keeps one copy. A different-key injection
//     demonstrates that the stream-copy oracle rejects two copies.
//
// The first two rows deliver through one listener stand-in (intentListener): it answers every registry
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

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
	build := openPreviousBuild(t)
	// Whether the previous build knows delivery intents, as a database its own migrations alone
	// prepared holds them (TestThePreviousPublisherSendsANewAttemptAfterItsClaimLapses reads it so).
	knowsIntents := hasTable(t, soloDatabase(t, build.executable()), "delivery_intents")
	// Two processes of this row serve at once, so both slots are reserved before the first start.
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuildsOf(t, build)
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
		ID         string `json:"id"`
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

	// The previous build's keyed repeat of each write, and several passes of its delivery sweep
	// beside them. On a previous build before intents neither sends anything: a repeat opens no
	// attempt, and the sweep's selection is the attempts no sender holds, which the claim this
	// build's writers took keeps it off. TestAnOldBuildSendsNoIntentOfANewBuildAgain
	// (internal/dispatch/api) drives that selection against an intent past the claim's lease. The
	// comment's repeat is answered from its recovery point. The message's and the broadcast's name
	// posts this build wrote as comments, with no message side, and none of the answers below
	// writes anything:
	//   - this tree's own build, which dispatch_twobuild_same_test runs as the previous build,
	//     answers each with the first post replayed;
	//   - a previous build that carries the guard (dispatch://INFRA-9372) answers each 503
	//     RECOVERY_UNREADABLE with no Idempotency-Replayed header;
	//   - one that does not marks each answer replayed before it reads the key's recovery point
	//     (answerHeldKey), then reads the message by the point's message_id, which this build's
	//     point does not name, and fails on the empty id with 500 INTERNAL; and reads the broadcast's
	//     copies from messages, which hold none of them, so it answers the broadcast 201 with no
	//     recipient and sends nothing.
	// The message's repeat tells the guarded build from the unguarded one, and the broadcast's
	// must answer as the same build.
	sameSource := builds.previousIsThisSource(t)
	before := postCountsOf(t, builds)
	guarded := false
	for _, repeat := range []struct {
		what, path, body, key, first string
	}{
		{"comment", "/api/v1/issues/" + issue.Key + "/comments", jsonBody(t, map[string]any{
			"body":     "The mention of a release's first build.",
			"mentions": []map[string]string{{"target": "session:" + intentSessionOne}},
		}), "twobuild-intents-comment", comment.ID},
		{"message", "/api/v1/issues/" + issue.Key + "/messages", jsonBody(t, map[string]any{
			"body": "The message of a release's first build.", "delivery": "aside",
			"target": "session:" + intentSessionOne,
		}), "twobuild-intents-message", message.ID},
		{"broadcast", "/api/v1/broadcasts", jsonBody(t, map[string]any{
			"body": "The broadcast of a release's first build.", "delivery": "aside",
			"session_ids": []string{intentSessionOne, intentSessionTwo},
		}), "twobuild-intents-broadcast", broadcast.ID},
	} {
		again := previous.send(t, http.MethodPost, repeat.path, repeat.body, asKeyed(dispatchTestLogin, repeat.key))
		replayed := again.header.Get(contracts.IdempotencyReplayedHeader)
		var first struct {
			ID         string            `json:"id"`
			Recipients []json.RawMessage `json:"recipients"`
		}
		decodeErr := json.Unmarshal(again.body, &first)
		switch {
		case repeat.what == "comment":
			if again.status >= http.StatusInternalServerError {
				t.Errorf("the comment's keyed repeat on the %s answered %s", builds.previousName(), again)
			}
		case sameSource:
			if again.status != http.StatusCreated || replayed != "?1" || decodeErr != nil || first.ID != repeat.first {
				t.Errorf("the %s's keyed repeat on the %s answered %s (Idempotency-Replayed %q), want the first post %s replayed",
					repeat.what, builds.previousName(), again, replayed, repeat.first)
			}
		case repeat.what == "message" && again.status == http.StatusServiceUnavailable, repeat.what == "broadcast" && guarded:
			guarded = true
			if again.status != http.StatusServiceUnavailable || again.code() != "RECOVERY_UNREADABLE" || replayed != "" {
				t.Errorf("the %s's keyed repeat on the %s answered %s (Idempotency-Replayed %q), want 503 RECOVERY_UNREADABLE and no replay",
					repeat.what, builds.previousName(), again, replayed)
			}
		case repeat.what == "message":
			if again.status != http.StatusInternalServerError || again.code() != "INTERNAL" || replayed != "?1" {
				t.Errorf("the message's keyed repeat on the %s answered %s (Idempotency-Replayed %q), want 500 INTERNAL marked replayed: a build before the guard reads the message by its recovery point's message_id, which this build's point does not name",
					builds.previousName(), again, replayed)
			}
		default:
			if again.status != http.StatusCreated || replayed != "?1" || decodeErr != nil || first.ID != repeat.first || len(first.Recipients) != 0 {
				t.Errorf("the broadcast's keyed repeat on the %s answered %s (Idempotency-Replayed %q), want the broadcast %s replayed with no recipient: a build before the guard reads its copies from messages, which hold none",
					builds.previousName(), again, replayed, repeat.first)
			}
		}
	}
	if after := postCountsOf(t, builds); after != before {
		t.Errorf("the %s's keyed repeats wrote posts: %+v after, %+v before", builds.previousName(), after, before)
	}
	if knowsIntents {
		// A previous build that knows intents relays the ones this build committed, as the holder
		// of the publisher hold does; the rows below hold each key to one stored delivery.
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

	// A Retry of the mention and of the message on the previous build. Neither takes the attempt
	// this build's write opened, whose claim stands: that build's Retry opens an attempt of its
	// own instead and sends it (claimCommentDeliveryAttempt's last branch, at the previous
	// release); a build before release 1 finds no message this build wrote, which is a comment
	// with no message side. Such a send carries the post's one key, so the stream drops it as a
	// repeat of whichever send of that key landed first, and the key still stands for one
	// delivery - which is what the rows below hold.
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
	messageID := pendingMessageOfIssue(t, builds, issue.Key, "The message the release before left.")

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

// pendingMessageOfIssue is the post of the issue whose body is body, read from the database: the
// create that wrote it never answered, since the process was killed inside its send. A message
// the previous release wrote is read as the comment with its id.
func pendingMessageOfIssue(t *testing.T, builds *twoBuilds, key, body string) string {
	t.Helper()
	var id string
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select id::text from comments where issue_key = $1 and body = $2`, key, body).Scan(&id); err != nil {
		t.Fatalf("read the message the previous build left on %s: %v", key, err)
	}
	return id
}

// postCounts is how many posts and broadcasts the database holds.
type postCounts struct{ comments, messages, broadcasts int }

// postCountsOf counts the posts of each side and the broadcasts.
func postCountsOf(t *testing.T, builds *twoBuilds) postCounts {
	t.Helper()
	var counts postCounts
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments), (select count(*) from messages), (select count(*) from broadcasts)
	`).Scan(&counts.comments, &counts.messages, &counts.broadcasts); err != nil {
		t.Fatalf("count the posts: %v", err)
	}
	return counts
}

// previousIsThisSource is whether the previous build is this checkout's own source, the pairing
// dispatch_twobuild_same_test runs.
func (b *twoBuilds) previousIsThisSource(t *testing.T) bool {
	t.Helper()
	_, commit := twoBuildCurrentSource(t)
	return b.build.commit == commit
}

// previousWritesComments is whether the previous build stores a post that a message route takes
// as a comment with no message side, as release 1 does: a database its own migrations alone
// prepared holds server_process_comment_posts, where every process of release 1 registers
// (processes.EarlierCommentPosts). It clones that build's solo template, so a row calls it before
// dispatchSlots.reserve.
func (b *twoBuilds) previousWritesComments(t *testing.T) bool {
	t.Helper()
	return hasTable(t, soloDatabase(t, b.build.executable()), "server_process_comment_posts")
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

// TestThePreviousPublisherSendsANewAttemptAfterItsClaimLapses uses the previous build's actual
// executable, not the predicate model in internal/dispatch/outbox. The previous server holds the
// publisher hold while the current server commits a mention, and its sweep sends the attempt only
// after the real one-minute claim lease. The listener bridge publishes that send to real
// JetStream, then withholds its answer until the previous process is killed. The current server takes the
// hold and sends after the old sweep's real claim lapses. JetStream decides the duplicate and the
// test reads its stored subject, not the bridge's record of responses.
//
// A same-build pairing or a newer previous release that already has delivery intents is not an
// old sender. A database migrated by the previous binary alone decides that capability.
func TestThePreviousPublisherSendsANewAttemptAfterItsClaimLapses(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	oldSchema := soloDatabase(t, build.executable())
	if hasTable(t, oldSchema, "delivery_intents") {
		t.Skipf("previous build %s already has delivery intents; its sweep is not the pre-intent sender", shortCommit(build.commit))
	}
	builds := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)

	conn := testnats.Connect(t, builds.nats)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the two builds' JetStream: %v", err)
	}
	listener := startStoredTwoBuildListener(t, js, builds)
	previous := builds.startPrevious(t, listener.quickSweepEnv())
	testwait.Until(t, "the previous server to take the publisher hold before the current server starts", func() (string, bool) {
		report, err := previous.readHealthReport()
		return fmt.Sprintf("%v error=%v", report, err), err == nil && report.publishing()
	})
	current := builds.startCurrent(t, listener.env())
	defer func() {
		if t.Failed() {
			t.Logf("%s output:\n%s\n%s output:\n%s",
				builds.previousName(), previous.Output.String(), builds.currentName(), current.Output.String())
		}
	}()
	testwait.Until(t, "the previous publisher to hold the outbox while the current one stands by", func() (string, bool) {
		oldReport, oldErr := previous.readHealthReport()
		newReport, newErr := current.readHealthReport()
		return fmt.Sprintf("previous=%v (%v), current=%v (%v)", oldReport, oldErr, newReport, newErr),
			oldErr == nil && newErr == nil && oldReport.publishing() && !newReport.publishing()
	})
	// The health read can beat the took log by a moment. Wait for the log before capturing the
	// period; after SIGKILL the complete output proves no release or retake split this period.
	startPeriods := testwait.Until(t, "the previous publisher's hold log", func() ([]publishingPeriod, bool) {
		periods := publishingPeriods(previous.outboxLines(t))
		return periods, len(periods) > 0 && periods[len(periods)-1].open
	})
	startPeriod := startPeriods[len(startPeriods)-1]

	project := uniqueProjectKey(t, "TWH")
	current.createProject(t, project, "An old publisher and a new delivery")
	issue, _ := current.createIssueIn(t, project, "A claim lapses during rollout", "The same mention is stored once.")
	const session = "twobuild-old-hold"
	const body = "The new build's mention waits through the old publisher's hold."
	target := "session:" + session
	comment := current.mention(t, issue, body, target)
	oldKey := comment + ":" + target + ":steer"

	var intentID, intentKey, intentState, attemptState string
	var intentClaim, attemptClaim *time.Time
	if err := builds.database.Pool.QueryRow(t.Context(), `
		select i.id::text, i.dedupe_id, i.state, i.claimed_at, d.state, d.claimed_at
		from delivery_intents i
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where i.post_kind = 'comment' and i.post_id = $1 and i.target = $2 and i.attempt = 1
	`, comment, target).Scan(&intentID, &intentKey, &intentState, &intentClaim, &attemptState, &attemptClaim); err != nil {
		t.Fatalf("read the new mention's intent and attempt: %v", err)
	}
	if intentKey != oldKey || intentState != "pending" || attemptState != "pending" ||
		intentClaim == nil || attemptClaim == nil || !intentClaim.Equal(*attemptClaim) {
		t.Fatalf("new write: intent %s key=%q state=%s claim=%v; attempt state=%s claim=%v; want pending under one claim and old key %q",
			intentID, intentKey, intentState, intentClaim, attemptState, attemptClaim, oldKey)
	}

	first := listener.nextSend(t, "the previous sweep to send after the new claim lapses")
	if first.err != nil || first.key != oldKey || first.recipient != session {
		t.Fatalf("the old sweep's send = %+v, want %s to %s, accepted by JetStream", first, oldKey, session)
	}
	var holdID string
	var holdLive bool
	var now, sweptClaim time.Time
	if err := builds.database.Pool.QueryRow(t.Context(), `
		select h.holder::text, h.expires_at > now(), clock_timestamp(), d.claimed_at
		from duty_holds h cross join comment_deliveries d
		where h.name = 'dispatch-outbox' and d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, comment, target).Scan(&holdID, &holdLive, &now, &sweptClaim); err != nil {
		t.Fatalf("read the old hold and the sweep's claim: %v", err)
	}
	if !holdLive || holdID != startPeriod.instance || now.Sub(*intentClaim) <= model.DeliveryClaimLapse ||
		sweptClaim.Sub(*intentClaim) <= model.DeliveryClaimLapse {
		t.Fatalf("old hold=%s live=%v; original claim age=%s; swept claim=%s; want live hold %s and the sweep claim more than a minute after the original",
			holdID, holdLive, now.Sub(*intentClaim), sweptClaim, startPeriod.instance)
	}

	// The bridge published the old send before reporting it, but has not answered the HTTP request.
	// Kill that sender while the attempt is still pending, leaving the new relay to repeat it.
	if err := previous.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the %s after JetStream stored its send: %v", builds.previousName(), err)
	}
	previous.WaitExit(t, "SIGKILL after the old sweep's send")
	requireSendCallersGone(t, heldSend{key: first.key, gone: first.callerGone})
	periods := publishingPeriods(previous.outboxLines(t))
	if len(periods) != len(startPeriods) || !periods[len(periods)-1].open ||
		periods[len(periods)-1].instance != startPeriod.instance ||
		first.at.Sub(startPeriod.from) <= model.DeliveryClaimLapse {
		t.Fatalf("the old publisher's periods = %+v, first send at %s; want the initial period open for over a minute", periods, first.at)
	}
	var pendingState string
	if err := builds.database.Pool.QueryRow(t.Context(), `
		select state from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
	`, comment, target).Scan(&pendingState); err != nil || pendingState != "pending" {
		t.Fatalf("after the old process died the attempt is %q (%v), want pending", pendingState, err)
	}
	// Prove the copy oracle on its own subject before using it to judge the two builds.
	controlStoredTwoBuildCopies(t, js, first.sequence, session, oldKey)

	testwait.Until(t, "the current server to take the publisher hold", func() (string, bool) {
		report, err := current.readHealthReport()
		return fmt.Sprintf("%v error=%v", report, err), err == nil && report.publishing()
	})
	second := listener.nextSend(t, "the current relay to send after the old sweep's claim lapses")
	if second.err != nil || second.key != oldKey || second.recipient != session || !second.duplicate ||
		second.sequence != first.sequence || second.databaseAt.Sub(sweptClaim) <= model.DeliveryClaimLapse {
		t.Fatalf("new relay send = %+v, old sweep send = %+v, sweep claim=%s; want same key, duplicate of the same sequence, after the real claim lapse",
			second, first, sweptClaim)
	}
	testwait.Until(t, "the current relay to settle the attempt and its intent", func() (string, bool) {
		var intent, attempt string
		var duplicate bool
		err := builds.database.Pool.QueryRow(t.Context(), `
			select i.state, d.state, d.duplicate from delivery_intents i
			join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
			where i.id = $1
		`, intentID).Scan(&intent, &attempt, &duplicate)
		if err != nil {
			t.Fatalf("read the relay's settle: %v", err)
		}
		return fmt.Sprintf("intent=%s attempt=%s duplicate=%v", intent, attempt, duplicate),
			intent == "sent" && attempt == "sent" && duplicate
	})

	subject := contracts.LegacyAgentSubject(session)
	stored, err := js.GetMsg(bus.Stream, first.sequence)
	if err != nil {
		t.Fatalf("read the send JetStream stored: %v", err)
	}
	count := storedTwoBuildSubjectCount(t, js, subject)
	if err := storedTwoBuildOneCopy(count, stored, subject, session, oldKey); err != nil {
		t.Fatalf("the two real builds did not leave one copy: %v", err)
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

// storedTwoBuildListener implements only the listener's HTTP boundary. It stores each send on the
// real stream as the listener's keyed send does (listenertest.StoreSend). Its first send is stored
// but unanswered; the old process's death cancels that request.
type storedTwoBuildListener struct {
	url      string
	registry *intentListener
	js       natsgo.JetStreamContext
	builds   *twoBuilds
	arrived  chan storedTwoBuildSend
	mu       sync.Mutex
	sends    int
}

func startStoredTwoBuildListener(t *testing.T, js natsgo.JetStreamContext, builds *twoBuilds) *storedTwoBuildListener {
	t.Helper()
	l := &storedTwoBuildListener{
		registry: &intentListener{arrived: make(chan heldSend, 64)},
		js:       js, builds: builds, arrived: make(chan storedTwoBuildSend, 4),
	}
	server := httptest.NewServer(http.HandlerFunc(l.serve))
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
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
	result := storedTwoBuildSend{key: send.IdempotencyKey, recipient: send.TargetSession, callerGone: r.Context().Done()}
	err := l.builds.database.Pool.QueryRow(r.Context(), `select clock_timestamp()`).Scan(&result.databaseAt)
	var item contracts.Envelope
	if err == nil {
		var ack *natsgo.PubAck
		item, ack, err = listenertest.StoreSend(r.Context(), l.js, send)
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

func (l *storedTwoBuildListener) nextSend(t *testing.T, what string) storedTwoBuildSend {
	t.Helper()
	select {
	case send := <-l.arrived:
		return send
	case <-time.After(2*model.DeliveryClaimLapse + 30*time.Second):
		t.Fatalf("%s: no send reached the listener after two claim lapses", what)
		return storedTwoBuildSend{}
	}
}

func storedTwoBuildSubjectCount(t *testing.T, js natsgo.JetStreamContext, subject string) uint64 {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream's subject %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

func storedTwoBuildOneCopy(count uint64, stored *natsgo.RawStreamMsg, subject, session, key string) error {
	if count != 1 {
		return fmt.Errorf("subject %s has %d copies, want one", subject, count)
	}
	wantID := bus.ForwardMsgID(contracts.AgentSendDedupeKey(session, key), subject)
	if stored.Subject != subject || stored.Header.Get(natsgo.MsgIdHdr) != wantID {
		return fmt.Errorf("stored subject=%q message ID=%q, want %q and %q",
			stored.Subject, stored.Header.Get(natsgo.MsgIdHdr), subject, wantID)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		return fmt.Errorf("decode the stored envelope: %w", err)
	}
	if item.DedupeKey != contracts.AgentSendDedupeKey(session, key) || item.Source != "dispatch" {
		return fmt.Errorf("stored envelope has source=%q dedupe key=%q", item.Source, item.DedupeKey)
	}
	return nil
}

// controlStoredTwoBuildCopies puts the actual old send's envelope on a separate subject, then
// injects a second copy of that same envelope under a different key. The oracle must accept the
// one-copy state and reject the two-copy state before it judges the real recipient's subject.
func controlStoredTwoBuildCopies(t *testing.T, js natsgo.JetStreamContext, sequence uint64, session, key string) {
	t.Helper()
	original, err := js.GetMsg(bus.Stream, sequence)
	if err != nil {
		t.Fatalf("read the old send for the copy-oracle control: %v", err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(original.Data, &item); err != nil {
		t.Fatalf("decode the old send for the copy-oracle control: %v", err)
	}
	controlSession := session + "-copy-control"
	subject := contracts.LegacyAgentSubject(controlSession)
	item.Topic = subject
	item.DedupeKey = contracts.AgentSendDedupeKey(controlSession, key)
	publish := func() *natsgo.PubAck {
		t.Helper()
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("encode the copy-oracle control: %v", err)
		}
		ack, err := js.Publish(subject, data, natsgo.MsgId(bus.ForwardMsgID(item.DedupeKey, subject)), natsgo.Context(t.Context()))
		if err != nil || ack.Duplicate {
			t.Fatalf("publish the copy-oracle control: ack=%+v error=%v; want a stored copy", ack, err)
		}
		return ack
	}
	first := publish()
	stored, err := js.GetMsg(bus.Stream, first.Sequence)
	if err != nil {
		t.Fatalf("read the first copy-oracle control: %v", err)
	}
	count := storedTwoBuildSubjectCount(t, js, subject)
	if err := storedTwoBuildOneCopy(count, stored, subject, controlSession, key); err != nil {
		t.Fatalf("the copy oracle rejected the one-copy control: %v", err)
	}
	item.DedupeKey += ".different-key-control"
	second := publish()
	count = storedTwoBuildSubjectCount(t, js, subject)
	if second.Sequence == first.Sequence || count != 2 {
		t.Fatalf("different-key control stored %d copies at sequences %d and %d, want two",
			count, first.Sequence, second.Sequence)
	}
	if err := storedTwoBuildOneCopy(count, stored, subject, controlSession, key); err == nil {
		t.Fatal("the one-copy oracle accepted the different-key control")
	} else {
		t.Logf("one-copy oracle rejected the different-key control: %v", err)
	}
}
