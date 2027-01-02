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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	intentSessionOne = "twobuild-intents-one"
	intentSessionTwo = "twobuild-intents-two"
)

const intentSweep = 2 * time.Second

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
	stand := envoytest.New(t)
	for _, session := range []string{intentSessionOne, intentSessionTwo} {
		stand.Set(envoytest.Live(session, session, "steer", "aside", "btw"))
	}
	stand.Before(func(ctx context.Context, call envoytest.Call) error {
		if call.Sends() && !l.take(ctx, call.Send.Key) {
			return ctx.Err()
		}
		return nil
	})
	stand.Landed(func(_ context.Context, send envoytest.Send) error {
		l.answer(send.Key, send.Session)
		return nil
	})
	server := httptest.NewServer(apitest.EachBuildsEnvoy(stand, http.HandlerFunc(l.serve)))
	t.Cleanup(func() {
		l.letSendsAnswer()
		server.Close()
	})
	l.url = server.URL
	return l
}

func (l *intentListener) env() map[string]string {
	return apitest.EachBuildsSettings(l.url)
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

func (l *intentListener) awaitNothingOwed(t *testing.T, builds *twoBuilds, current *dispatchProcess, issue string) (last string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "no delivery intent to be owed", func() (int, bool) {
		var owed int
		if err := builds.database.Pool.QueryRow(reading, `select count(*) from delivery_intents where state = 'pending'`).Scan(&owed); err != nil {
			t.Fatalf("count the delivery intents still owed: %v", err)
		}
		return owed, owed == 0
	})
	resumed := logLine("dispatch duty: leased pass ran", "lease", conversations.DeliveryResumeLease)
	last = current.mention(t, issue, "A mention after every other delivery.", "session:"+intentSessionTwo)
	current.awaitLinesQueuedSoFar(t)
	passes := len(current.linesMatching(resumed))
	testwait.Until(t, "the current build to send a later mention and to end a whole pass of its delivery resume", func() ([]intentSend, bool) {
		sends := l.sends()
		return sends, len(l.sendsOf(last)) > 0 && len(current.linesMatching(resumed)) >= passes+2
	})
	return last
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
		if !l.take(r.Context(), send.IdempotencyKey) {
			return
		}
		envelope, duplicate := l.answer(send.IdempotencyKey, send.TargetSession)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": envelope, "recipient": send.TargetSession, "state": "connected", "duplicate": duplicate,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *intentListener) take(ctx context.Context, key string) bool {
	select {
	case l.arrived <- heldSend{key: key, gone: ctx.Done()}:
	default:
	}
	l.mu.Lock()
	hold := l.hold
	l.mu.Unlock()
	if hold == nil {
		return true
	}
	select {
	case <-hold:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func (l *intentListener) answer(key, recipient string) (envelope string, duplicate bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	duplicate = slices.ContainsFunc(l.answered, func(prior intentSend) bool { return prior.key == key && prior.recipient == recipient })
	l.answered = append(l.answered, intentSend{key: key, recipient: recipient, duplicate: duplicate})
	return fmt.Sprintf("envelope-%d", len(l.answered)), duplicate
}

func TestThePreviousReleaseSendsNoDeliveryThisReleaseCommittedAgain(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	previousWritesComments := builds.previousWritesComments(t)
	dispatchSlots.reserve(t, 2)
	listener := startIntentListener(t)
	previous := builds.startPrevious(t, listener.quickSweepEnv())
	current := builds.startCurrent(t, listener.quickSweepEnv())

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
	answer = current.send(t, http.MethodPost, "/api/v2/broadcasts",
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
		{"broadcast", "/api/v2/broadcasts", jsonBody(t, map[string]any{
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
		case previousWritesComments:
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
	sentByPrevious, sentInTheEnd := onIssue, slices.Concat(onIssue, copies)
	switch {
	case previousWritesComments:
		sentByPrevious = sentInTheEnd
	case !guarded:
		sentInTheEnd = onIssue
	}
	testwait.Until(t, "the "+builds.previousName()+", which knows delivery intents and holds the publisher hold, to relay the deliveries of this build that it sends", allStored(sentByPrevious))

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
	listener.awaitNothingOwed(t, builds, current, issue.Key)
	for id, what := range owed {
		want := []string{ownKeys[id]}
		stored := storedKeys(id)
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
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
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
	held := listener.awaitSends(t, 1, 60*time.Second, "the previous build's mention")
	if answer := testwait.Receive(t, "the previous build's answer to the message's post", messageSent); answer.status != http.StatusCreated {
		t.Fatalf("the %s answered the message's post %d, want 201: %s", builds.previousName(), answer.status, answer.body)
	}

	if err := previous.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the %s: %v", builds.previousName(), err)
	}
	previous.WaitExit(t, "SIGKILL")
	requireSendCallersGone(t, held...)
	listener.letSendsAnswer()
	if sends := listener.sends(); len(sends) != 0 {
		t.Fatalf("the listener answered %d send of the killed process, want none: %+v", len(sends), sends)
	}
	messageID := pendingMessageOfIssue(t, builds, issue.Key, "The message the release before left.")

	ageOwedDeliveryAttempts(t, builds)

	current := builds.startCurrent(t, listener.quickSweepEnv())
	owed := map[string]string{commentID: "the mention", messageID: "the message"}
	testwait.Until(t, "this build to finish the deliveries the previous release left", func() ([]intentSend, bool) {
		sends := listener.sends()
		return sends, len(sends) >= len(owed)
	})
	owed[listener.awaitNothingOwed(t, builds, current, issue.Key)] = "the mention after them"
	for id, what := range owed {
		if sends := listener.sendsOf(id); len(sends) != 1 {
			t.Errorf("%s (%s) was sent %d times, want once: %+v", what, id, len(sends), sends)
		}
	}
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
