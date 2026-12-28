//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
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
	ownKeys := map[string]string{
		comment.ID: model.CommentMentionIdempotencyKey(comment.ID, "session:"+intentSessionOne, "steer", 1),
		message.ID: model.CommentMentionIdempotencyKey(message.ID, "session:"+intentSessionOne, "aside", 1),
	}
	onIssue := []string{comment.ID, message.ID}
	var copies []string
	for _, recipient := range broadcast.Recipients {
		id := recipient.Message.ID
		owed[id] = "the broadcast's copy for " + recipient.SessionID
		ownKeys[id] = model.CommentMentionIdempotencyKey(id, "session:"+recipient.SessionID, "aside", 1)
		copies = append(copies, id)
	}
	storedKeys := func(id string) []string {
		var keys []string
		for _, send := range listener.storedOf(id) {
			keys = append(keys, send.key)
		}
		slices.Sort(keys)
		return keys
	}
	allStored := func(posts []string) func() ([]intentSend, bool) {
		return func() ([]intentSend, bool) {
			return listener.sends(), !slices.ContainsFunc(posts, func(id string) bool { return !slices.Contains(storedKeys(id), ownKeys[id]) })
		}
	}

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
	// A broadcast copy of this build is a direct post. A build that writes direct posts sends it, one
	// with the guard leaves it to this build, and one with intents and no guard ends its attempt as a
	// comment's whose document is gone, so nothing is held of that copy but that no build sends it twice.
	sentByPrevious, sentInTheEnd := onIssue, slices.Concat(onIssue, copies)
	switch {
	case builds.previousWritesComments(t):
		sentByPrevious = sentInTheEnd
	case knowsIntents && !guarded:
		sentInTheEnd = onIssue
	}
	if knowsIntents {
		testwait.Until(t, "the "+builds.previousName()+", which knows delivery intents and holds the publisher hold, to relay the deliveries of this build that it sends", allStored(sentByPrevious))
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
	testwait.Until(t, "this build to relay every delivery it committed", allStored(sentInTheEnd))
	testwait.Span(t, 3*intentSweep, "No test state can show that this build stores no second copy: its "+
		"relay and its sweep run in its own process, outside synctest, and a second store would show only "+
		"at the listener. The span is three of the maintenance loop's passes (intentSweep), which give the "+
		"relay and the sweep a second pass each.")
	for id, what := range owed {
		want := []string{ownKeys[id]}
		stored := storedKeys(id)
		// A Retry is a send of its own, under its own attempt's key.
		sentOnce := slices.Equal(stored, want) ||
			slices.Contains(onIssue, id) && slices.Equal(stored, append(want, ownKeys[id]+":2")) ||
			!slices.Contains(sentInTheEnd, id) && len(stored) == 0
		if !sentOnce {
			t.Errorf("%s (%s) was stored under the keys %q, want once under %s: %+v", what, id, stored, ownKeys[id], listener.sendsOf(id))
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
	messageID := pendingMessageOfIssue(t, builds, issue.Key, "The message the release before left.")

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

func pendingMessageOfIssue(t *testing.T, builds *twoBuilds, key, body string) string {
	t.Helper()
	var id string
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select id::text from comments where issue_key = $1 and body = $2`, key, body).Scan(&id); err != nil {
		t.Fatalf("read the message the previous build left on %s: %v", key, err)
	}
	return id
}

type postCounts struct{ comments, messages, broadcasts int }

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

func (b *twoBuilds) previousIsThisSource(t *testing.T) bool {
	t.Helper()
	_, commit := twoBuildCurrentSource(t)
	return b.build.commit == commit
}

// previousWritesComments reports whether the previous build stores a message as a comment, as every
// build that has release 1's tables does.
func (b *twoBuilds) previousWritesComments(t *testing.T) bool {
	t.Helper()
	return hasTable(t, soloDatabase(t, b.build.executable()), "comment_acceptances")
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

func TestThePreviousPublisherSendsANewAttemptAfterItsClaimLapses(t *testing.T) {
	t.Parallel()
	build := openRollbackFloorBuild(t)
	if hasTable(t, soloDatabase(t, build.executable()), "delivery_intents") {
		t.Fatalf("the rollback floor %s has delivery intents, so no supported build sends without them: delete this row", shortCommit(build.commit))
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
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the previous server to take the publisher hold before the current server starts", func() (string, bool) {
		report, err := previous.readHealthReport(reading)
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
		oldReport, oldErr := previous.readHealthReport(reading)
		newReport, newErr := current.readHealthReport(reading)
		return fmt.Sprintf("previous=%v (%v), current=%v (%v)", oldReport, oldErr, newReport, newErr),
			oldErr == nil && newErr == nil && oldReport.publishing() && !newReport.publishing()
	})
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
	ctx := testwait.Context(t)
	oldKey := comment + ":" + target + ":steer"

	var intentID, intentKey, intentState, attemptState string
	var intentClaim, attemptClaim *time.Time
	if err := builds.database.Pool.QueryRow(ctx, `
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

	sweepLease := fmt.Sprintf("suggestion-outcomes/%d", intentSweep.Nanoseconds())
	testwait.Until(t, "the previous sweep to finish a pass over the live claim", func() (bool, bool) {
		listener.requireNoSend(t, "while the new build's claim is live")
		var swept bool
		if err := builds.database.Pool.QueryRow(ctx, `
			select exists (
				select 1 from duty_passes
				where lease = $1 and period_ns = $2 and boundary > $3
			)
		`, sweepLease, intentSweep.Nanoseconds(), *attemptClaim).Scan(&swept); err != nil {
			t.Fatalf("read the previous sweep's completed period: %v", err)
		}
		return swept, swept
	})
	listener.requireNoSend(t, "while the new build's claim is live")

	var agedClaim, agedAt time.Time
	if err := builds.database.Pool.QueryRow(ctx, `
		update comment_deliveries
		set created_at = created_at - $4::interval, claimed_at = claimed_at - $4::interval
		where comment_id = $1 and target = $2 and attempt = 1 and state = 'pending'
		  and claimed_at = $3 and claimed_at + $5::interval > clock_timestamp()
		returning claimed_at, clock_timestamp()
	`, comment, target, *attemptClaim, owedDeliveryAge, model.DeliveryClaimLapse).Scan(&agedClaim, &agedAt); err != nil {
		t.Fatalf("age the new build's still-live attempt: %v", err)
	}

	first := listener.nextSend(t, ctx, "the previous sweep to send after the new claim lapses")
	if first.err != nil || first.key != oldKey || first.recipient != session || first.duplicate ||
		first.databaseAt.Before(agedAt) || first.databaseAt.Sub(agedClaim) <= model.DeliveryClaimLapse {
		t.Fatalf("the old sweep's send = %+v, want %s to %s stored after the aged claim %s lapsed",
			first, oldKey, session, agedClaim)
	}
	var holdID string
	var holdLive bool
	var sweptClaim time.Time
	if err := builds.database.Pool.QueryRow(ctx, `
		select h.holder::text, h.expires_at > now(), d.claimed_at
		from duty_holds h cross join comment_deliveries d
		where h.name = 'dispatch-outbox' and d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, comment, target).Scan(&holdID, &holdLive, &sweptClaim); err != nil {
		t.Fatalf("read the old hold and the sweep's claim: %v", err)
	}
	if !holdLive || holdID != startPeriod.instance || sweptClaim.Sub(agedClaim) <= model.DeliveryClaimLapse {
		t.Fatalf("old hold=%s live=%v; aged claim=%s; swept claim=%s; want live hold %s and a fresh sweep claim",
			holdID, holdLive, agedClaim, sweptClaim, startPeriod.instance)
	}

	if err := previous.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the %s after JetStream stored its send: %v", builds.previousName(), err)
	}
	previous.WaitExit(t, "SIGKILL after the old sweep's send")
	tag, err := builds.database.Pool.Exec(ctx, `
		with lapsed as (
			update duty_holds set expires_at = now()
			where name = 'dispatch-outbox' and holder = $1
			returning name
		)
		select pg_notify('dispatch_duty_holds', name) from lapsed
	`, holdID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire the dead publisher's hold: %d rows (%v), want one", tag.RowsAffected(), err)
	}
	requireSendCallersGone(t, heldSend{key: first.key, gone: first.callerGone})
	periods := publishingPeriods(previous.outboxLines(t))
	if len(periods) != len(startPeriods) || !periods[len(periods)-1].open ||
		periods[len(periods)-1].instance != startPeriod.instance ||
		first.at.Before(startPeriod.from) {
		t.Fatalf("the old publisher's periods = %+v, first send at %s; want the initial period open through the send", periods, first.at)
	}
	var pendingState string
	if err := builds.database.Pool.QueryRow(ctx, `
		select state from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
	`, comment, target).Scan(&pendingState); err != nil || pendingState != "pending" {
		t.Fatalf("after the old process died the attempt is %q (%v), want pending", pendingState, err)
	}
	controlStoredTwoBuildCopies(t, js, first.sequence, session, oldKey)

	testwait.Until(t, "the current server to take the publisher hold", func() (string, bool) {
		report, err := current.readHealthReport(reading)
		return fmt.Sprintf("%v error=%v", report, err), err == nil && report.publishing()
	})
	sweepLapsesAt := sweptClaim.Add(model.DeliveryClaimLapse)
	testwait.Until(t, "the current relay to defer the intent under the sweep's live claim", func() (*time.Time, bool) {
		listener.requireNoSend(t, "while the old sweep's claim is live")
		var next *time.Time
		if err := builds.database.Pool.QueryRow(ctx, `
			select next_attempt_at from delivery_intents where id = $1 and state = 'pending'
		`, intentID).Scan(&next); err != nil {
			t.Fatalf("read the current relay's deferred intent: %v", err)
		}
		return next, next != nil && next.Equal(sweepLapsesAt)
	})
	listener.requireNoSend(t, "while the old sweep's claim is live")

	var agedSweepClaim, sweepAgedAt time.Time
	if err := builds.database.Pool.QueryRow(ctx, `
		with aged as (
			update comment_deliveries set claimed_at = claimed_at - $4::interval
			where comment_id = $1 and target = $2 and attempt = 1 and state = 'pending'
			  and claimed_at = $3 and $5::timestamptz > clock_timestamp()
			returning claimed_at
		), due as (
			update delivery_intents i set next_attempt_at = next_attempt_at - $4::interval
			from aged where i.id = $6 and i.state = 'pending' and i.next_attempt_at = $5
			returning aged.claimed_at
		), wake as (
			select claimed_at, pg_notify('dispatch_delivery_intents', '') from due
		)
		select claimed_at, clock_timestamp() from wake
	`, comment, target, sweptClaim, owedDeliveryAge, sweepLapsesAt, intentID).Scan(&agedSweepClaim, &sweepAgedAt); err != nil {
		t.Fatalf("age the old sweep's still-live claim and bring its intent due: %v", err)
	}

	second := listener.nextSend(t, ctx, "the current relay to send after the old sweep's claim lapses")
	if second.err != nil || second.key != oldKey || second.recipient != session || !second.duplicate ||
		second.sequence != first.sequence || second.databaseAt.Before(sweepAgedAt) ||
		second.databaseAt.Sub(agedSweepClaim) <= model.DeliveryClaimLapse {
		t.Fatalf("new relay send = %+v, old sweep send = %+v, aged sweep claim=%s; want same key and duplicate of the same sequence after the aged claim lapsed",
			second, first, agedSweepClaim)
	}
	testwait.Until(t, "the current relay to settle the attempt and its intent", func() (string, bool) {
		var intent, attempt string
		var duplicate bool
		err := builds.database.Pool.QueryRow(ctx, `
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
