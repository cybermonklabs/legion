package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled: a message's create to a target, a Retry of
// a mention and a Retry of a message answer with their attempt as the relay settled it, when it
// settles it within one second of the commit on the server's clock, and pending after that; a
// comment's create and a broadcast's create answer pending at once (dispatch://INFRA-7343, R5;
// plan v9, Decision 4 and W5). Each answer's bytes are the base's for the same outcome: the
// entries of TestTheDeliveriesOfACommentAndAMessageReadAsBefore's golden file, normalized as that
// test normalizes them (encodeReadAsBefore). A create's attempt is the outcome's golden attempt;
// a Retry's whole answer, write_recipients and all, is the file's Retry row of that outcome, the
// base's own answer to a Retry (readAsBeforeRetries); a pending answer is the attempt as it reads
// while the relay holds it, with, for a Retry, the write_recipients of a write that committed no
// event (pendingAnswer).
//
// The server runs on a fake clock, which only the test moves, and hears the relay's settle notices
// on a LISTEN hub of its own (Deps.Notices) whose connection the test can drop; the relay is the
// outbox run beside the server with Deps.Intents its Background.RelayIntent, and the test holds
// it at the listener's front. Each of the three writes is driven through one row per line of the
// plan's W5 state table:
//   - the relay settles the attempt sent 200 ms after the commit: sent;
//   - the relay settles it queued, for a stopped session: queued;
//   - the relay settles it failed, for a session that does not advertise the mode: failed with
//     the base's error;
//   - nothing settles it within one second: pending;
//   - the notice is lost while the hub redials, and the relay settled it: the settled attempt,
//     read at the redial;
//   - the relay settled it before the request's wait began (server.afterDeliveryCommit): the
//     settled attempt, with no wait;
//   - the client cuts its connection while the request waits: the relay settles it all the same,
//     and the next read shows it.
func TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled(t *testing.T) {
	t.Parallel()
	rig := newAnswersRig(t)
	golden := readAsBeforeEntries(t)

	t.Run("a comment's create mentioning a session answers its attempt pending at once", func(t *testing.T) {
		const body, target = "a mention answered 200 connected", "session:s-connected"
		rig.requireCommentAnswersPendingAtOnce(t, body, target, func(answer []byte) {
			const row = "the comment create's 201 answer for a session mention whose lookup pinned its session"
			requireTheSessionMentionAnswerAsRecorded(t, golden[row], encodeReadAsBefore(t, readAsBeforeShape{Row: row, Body: answer}))
		})
	})
	t.Run("a comment's create mentioning a role answers its attempt pending at once", func(t *testing.T) {
		const body, target = "a role mention whose holder answered 200 connected", "role:mention-holder"
		rig.requireCommentAnswersPendingAtOnce(t, body, target, func(answer []byte) {
			const row = "the comment create's 201 answer for a role mention whose lookup the listener did not answer"
			if read := encodeReadAsBefore(t, readAsBeforeShape{Row: row, Body: answer}); !bytes.Equal(read, golden[row]) {
				t.Errorf("the comment's create answered otherwise than the base answered a role mention whose lookup had no answer:\nrecorded: %s\nread:     %s",
					golden[row], read)
			}
		})
	})
	t.Run("a broadcast's create answers each copy's attempt pending at once", rig.requireBroadcastAnswersPendingAtOnce)

	for _, write := range answersWrites() {
		for _, row := range answersRows() {
			t.Run(write.name+": "+row.name, func(t *testing.T) { row.run(t, rig, write, golden) })
		}
	}
}

// answersRig is the server the answers test drives: on a fake clock, hearing the relay's settle
// notices on a hub of its own, with the relay run beside it. Its listener stand-in knows a running
// session (s-connected), a stopped one (s-stopped), one that advertises no steer (s-btw-only), and
// the role mention-holder, which s-role-holder holds: what the golden file's rows of those
// outcomes were driven on.
type answersRig struct {
	*intentRig
	fake    *clocktest.Fake
	notices *noticeHub
}

func newAnswersRig(t *testing.T) *answersRig {
	t.Helper()
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-connected":   {title: "connected", capabilities: steer},
		"s-role-holder": {title: "role holder", capabilities: steer},
		"s-stopped":     {title: "stopped", capabilities: steer, registry: readAsBeforeStopped, answer: readAsBeforeAnswersStopped},
		"s-btw-only":    {title: "btw only", capabilities: []string{"btw"}},
	}, map[string]string{"mention-holder": "s-role-holder"})
	database := storetest.Open(t)
	notices := newNoticeHub(t, database)
	fake := clocktest.New(time.Now())
	rig := &answersRig{
		intentRig: newIntentRig(t, "GLD", listener, fake, testServerOptions{store: database, notices: notices.hub}),
		fake:      fake, notices: notices,
	}
	notices.run(t)
	runRelayBeside(t, rig.served)
	return rig
}

// requireCommentAnswersPendingAtOnce writes a comment of body mentioning target while the
// stand-in holds its send, so no relay can settle it before the create answers: the create
// answers its attempt pending, compare holds the answer to the base's, and the relay then settles
// the intent the create committed.
func (rig *answersRig) requireCommentAnswersPendingAtOnce(t *testing.T, body, target string, compare func(answer []byte)) {
	t.Helper()
	release := rig.listener.stall(t, body, 0)
	comment, answered := rig.mention(t, body, target)
	if intents := intentsOf(t, rig.database, comment); len(intents) != 1 || intents[0].State != model.IntentPending {
		t.Fatalf("the comment's create committed the intents %+v, want its mention's one, pending as the create answers (dispatch://INFRA-7343's W3)", intents)
	}
	compare(answered.Body.Bytes())
	release()
	requireRelay(t, rig.served)
	awaitIntentsSettled(t, rig.database, comment)
}

// requireBroadcastAnswersPendingAtOnce sends a broadcast to s-connected while the stand-in holds its
// copy's send: the create answers the copy's attempt pending, as the copy reads then.
func (rig *answersRig) requireBroadcastAnswersPendingAtOnce(t *testing.T) {
	const body = "a broadcast whose copies' attempts answer pending at once"
	release := rig.listener.stall(t, body, 0)
	response := postBroadcast(t, rig.handler, map[string]any{"body": body, "delivery": "steer", "session_ids": []string{"s-connected"}}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("the broadcast: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	answer := decodeBody[struct {
		Recipients []struct {
			Message struct {
				ID         string            `json:"id"`
				Deliveries []json.RawMessage `json:"deliveries"`
			} `json:"message"`
		} `json:"recipients"`
	}](t, response)
	if len(answer.Recipients) != 1 || len(answer.Recipients[0].Message.Deliveries) != 1 {
		t.Fatalf("the broadcast answered %s, want one copy with its one attempt", response.Body.String())
	}
	copied := answer.Recipients[0].Message
	if intents := intentsOf(t, rig.database, copied.ID); len(intents) != 1 || intents[0].State != model.IntentPending {
		t.Fatalf("the broadcast committed the intents %+v for its copy, want one, pending as the create answers (dispatch://INFRA-7343's W3)", intents)
	}
	answered, read := encodeReadAsBefore(t, copied.Deliveries[0]), rig.messageAttemptRead(t, copied.ID, 1)
	if !bytes.Equal(answered, read) || !bytes.Contains(answered, []byte(`"state": "pending"`)) {
		t.Errorf("the broadcast answered its copy's attempt\n%s\nwhere the copy reads\n%s\nwant the pending attempt as it reads", answered, read)
	}
	release()
	requireRelay(t, rig.served)
	awaitIntentsSettled(t, rig.database, copied.ID)
}

// answersWrite is one write whose request waits for the relay's outcome of the attempt it opens:
// prepare makes the post the write needs first, settled by the relay, and answers the request,
// not yet sent, to session, of the text body; golden names the golden file's row of each outcome
// of the post's attempts, by the session that gives it; retried names, for a Retry, the golden
// file's row of the Retry's own 201 answer at the base for each outcome, by the session that
// gives it (readAsBeforeRetries), and is nil for a create, whose answer's one attempt is held to
// golden's.
type answersWrite struct {
	name    string
	prepare func(t *testing.T, rig *answersRig, session, body string) *answersRequest
	golden  map[string]string
	retried map[string]string
}

// answer is what write's answer for the outcome session gives is held to, normalized as the
// golden file is: for a create, the golden attempt of that outcome renumbered attempt
// (answersGoldenAttempt); for a Retry, the base's whole 201 answer to a Retry of that outcome.
func (write answersWrite) answer(t *testing.T, golden map[string][]byte, session string, attempt int) []byte {
	t.Helper()
	if write.retried == nil {
		return answersGoldenAttempt(t, golden[write.golden[session]], attempt, session)
	}
	return answersGoldenAnswer(t, golden[write.retried[session]])
}

// pendingAnswer is what write's answer is held to when it answers its attempt pending, read now
// as pending: for a create, that attempt; for a Retry, that attempt with the write_recipients a
// write that committed no event answers at the base (writeRecipients with no event id: known, no
// recipient, no event). A Retry at the base answered once its own send had written its receipt,
// so its file holds no pending answer; a Retry the relay has not settled has no receipt yet, and
// its write committed no event of its own.
func (write answersWrite) pendingAnswer(t *testing.T, pending []byte) []byte {
	t.Helper()
	if write.retried == nil {
		return pending
	}
	recipients, err := json.Marshal(model.WriteRecipients{Known: true, Items: []model.WriteRecipient{}, EventIDs: []int64{}})
	if err != nil {
		t.Fatalf("encode the recipients of a write that committed no event: %v", err)
	}
	var attempt bytes.Buffer
	if err := json.Compact(&attempt, pending); err != nil {
		t.Fatalf("compact the pending attempt %s: %v", pending, err)
	}
	answer := slices.Concat(bytes.TrimSuffix(attempt.Bytes(), []byte("}")), []byte(`,"write_recipients":`), recipients, []byte("}"))
	return encodeReadAsBefore(t, json.RawMessage(answer))
}

// answersRetried is the golden file's Retry rows of a Retry of a mention (mention) or of a
// message, by the session each outcome is driven on.
func answersRetried(mention bool) map[string]string {
	rows := map[string]string{}
	for _, retry := range readAsBeforeRetries() {
		if retry.mention == mention {
			rows[retry.session] = retry.name
		}
	}
	return rows
}

// answersRequest is one such request: what it sends where, its answer once it is on its way
// (send), the text of its post, the post (found once its intent is committed, for a create), the
// target of the mention (empty for a message), and the attempt the write opens.
type answersRequest struct {
	method, path string
	input        map[string]any
	answered     <-chan *httptest.ResponseRecorder
	body         string
	post         string
	target       string
	attempt      int
}

// send makes request on a goroutine of its own, under ctx.
func (rig *answersRig) send(t *testing.T, ctx context.Context, request *answersRequest) {
	t.Helper()
	request.answered = rig.inBackgroundOn(t, ctx, request.method, request.path, request.input)
}

func answersWrites() []answersWrite {
	messageRows := map[string]string{
		"s-connected": "a direct message answered 200 connected",
		"s-stopped":   "a direct message to a stopped session answered 200 stopped",
		"s-btw-only":  "a direct message to a session that does not advertise its delivery mode",
	}
	return []answersWrite{
		{name: "a message's create", golden: messageRows, prepare: func(t *testing.T, rig *answersRig, session, body string) *answersRequest {
			return &answersRequest{
				method: http.MethodPost, path: "/api/v1/agents/" + session + "/messages", input: map[string]any{"body": body, "delivery": "steer"},
				body: body, attempt: 1,
			}
		}},
		{name: "a Retry of a mention", retried: answersRetried(true), golden: map[string]string{
			"s-connected": "a mention answered 200 connected",
			"s-stopped":   "a mention of a stopped session answered 200 stopped",
			"s-btw-only":  "a mention of a session that does not advertise its delivery mode",
		}, prepare: func(t *testing.T, rig *answersRig, session, body string) *answersRequest {
			target := "session:" + session
			comment, _ := rig.mention(t, body, target)
			intentsOf(t, rig.database, comment)
			requireRelay(t, rig.served)
			awaitIntentsSettled(t, rig.database, comment)
			return &answersRequest{
				method: http.MethodPost, path: "/api/v1/comments/" + comment + "/deliveries",
				input: map[string]any{"delivery": "steer", "target": target},
				body:  body, post: comment, target: target, attempt: 2,
			}
		}},
		{name: "a Retry of a message", golden: messageRows, retried: answersRetried(false), prepare: func(t *testing.T, rig *answersRig, session, body string) *answersRequest {
			message := rig.directMessage(t, body, session, nil)
			intentsOf(t, rig.database, message)
			requireRelay(t, rig.served)
			awaitIntentsSettled(t, rig.database, message)
			return &answersRequest{
				method: http.MethodPost, path: "/api/v1/messages/" + message + "/deliveries", input: map[string]any{"delivery": "steer"},
				body: body, post: message, attempt: 2,
			}
		}},
	}
}

// answersRow is one line of the plan's W5 state table, run for one write.
type answersRow struct {
	name string
	run  func(t *testing.T, rig *answersRig, write answersWrite, golden map[string][]byte)
}

func answersRows() []answersRow {
	settles := func(session string) func(*testing.T, *answersRig, answersWrite, map[string][]byte) {
		return func(t *testing.T, rig *answersRig, write answersWrite, golden map[string][]byte) {
			request := write.prepare(t, rig, session, answersBody(t, write))
			release := rig.listened.hold(t)
			rig.awaitWaiting(t, context.Background(), request)
			if session == "s-connected" {
				rig.fake.Advance(200 * time.Millisecond)
			}
			release()
			answer := testwait.Receive(t, "the request to answer once the relay settled its attempt", request.answered)
			rig.requireAnswered(t, write, request, answer, write.answer(t, golden, session, request.attempt))
		}
	}
	return []answersRow{
		{name: "the relay settles it sent 200 ms after the commit", run: settles("s-connected")},
		{name: "the relay settles it queued for a stopped session", run: settles("s-stopped")},
		{name: "the relay settles it failed for a session that does not advertise the mode", run: settles("s-btw-only")},
		{name: "nothing settles it within a second on the server's clock", run: func(t *testing.T, rig *answersRig, write answersWrite, golden map[string][]byte) {
			request := write.prepare(t, rig, "s-connected", answersBody(t, write))
			release := rig.listened.hold(t)
			rig.awaitWaiting(t, context.Background(), request)
			rig.fake.Advance(time.Second)
			answer := testwait.Receive(t, "the request to answer at its bound", request.answered)
			pending := rig.attemptRead(t, request)
			if !bytes.Contains(pending, []byte(`"state": "pending"`)) {
				t.Fatalf("the attempt reads %s while the relay is held, want it pending", pending)
			}
			rig.requireAnswered(t, write, request, answer, write.pendingAnswer(t, pending))
			release()
			awaitAttemptSettled(t, rig.database, request.post, request.target, request.attempt)
		}},
		{name: "the notice is lost while the hub redials, and the relay settled it", run: func(t *testing.T, rig *answersRig, write answersWrite, golden map[string][]byte) {
			request := write.prepare(t, rig, "s-connected", answersBody(t, write))
			release := rig.listened.hold(t)
			rig.awaitWaiting(t, context.Background(), request)
			redial := rig.notices.drop(t)
			release()
			awaitAttemptSettled(t, rig.database, request.post, request.target, request.attempt)
			select {
			case answer := <-request.answered:
				t.Fatalf("the request answered %d %s while the hub had no connection and the server's clock stood before its bound", answer.Code, answer.Body.String())
			default:
			}
			redial()
			answer := testwait.Receive(t, "the request to answer at the hub's redial", request.answered)
			rig.requireAnswered(t, write, request, answer, write.answer(t, golden, "s-connected", request.attempt))
		}},
		{name: "the relay settled it before the wait began", run: func(t *testing.T, rig *answersRig, write answersWrite, golden map[string][]byte) {
			request := write.prepare(t, rig, "s-connected", answersBody(t, write))
			committed := make(chan deliveryWrite, 1)
			resume := make(chan struct{})
			defer close(resume)
			rig.served.afterDeliveryCommit = func(ctx context.Context, write deliveryWrite) {
				committed <- write
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
			defer func() { rig.served.afterDeliveryCommit = nil }()
			rig.send(t, context.Background(), request)
			rig.awaitIntentOf(t, request)
			select {
			case <-committed:
			case answer := <-request.answered:
				t.Fatalf("the request answered %d %s without running afterDeliveryCommit between its commit and its wait (dispatch://INFRA-7343's W5)",
					answer.Code, answer.Body.String())
			case <-testwait.Context(t).Done():
				t.Fatal("the request never reached afterDeliveryCommit")
			}
			requireRelay(t, rig.served)
			awaitAttemptSettled(t, rig.database, request.post, request.target, request.attempt)
			resume <- struct{}{}
			answer := testwait.Receive(t, "the request to answer the attempt the relay settled before its wait", request.answered)
			rig.requireAnswered(t, write, request, answer, write.answer(t, golden, "s-connected", request.attempt))
		}},
		{name: "the client cuts its connection while the request waits", run: func(t *testing.T, rig *answersRig, write answersWrite, golden map[string][]byte) {
			request := write.prepare(t, rig, "s-connected", answersBody(t, write))
			release := rig.listened.hold(t)
			ctx, cut := context.WithCancel(context.Background())
			defer cut()
			rig.awaitWaiting(t, ctx, request)
			cut()
			testwait.Receive(t, "the request to end once its client went away", request.answered)
			release()
			awaitAttemptSettled(t, rig.database, request.post, request.target, request.attempt)
			if read, want := rig.attemptRead(t, request), answersGoldenAttempt(t, golden[write.golden["s-connected"]], request.attempt, "s-connected"); !bytes.Equal(read, want) {
				t.Errorf("the attempt the relay settled after the client went away reads\n%s\nwant the base's\n%s", read, want)
			}
		}},
	}
}

// answersBody is a post's text no other post of the run carries, named for the row.
func answersBody(t *testing.T, write answersWrite) string {
	return write.name + ", " + t.Name()
}

// awaitWaiting sends request under ctx and waits until it waits for the relay's outcome: its
// write has committed its intent, and it has armed its bound, one second past its commit on the
// server's clock, which stands where it stood when the request was sent. A request that answers
// first fails t.
func (rig *answersRig) awaitWaiting(t *testing.T, ctx context.Context, request *answersRequest) {
	t.Helper()
	bound := rig.fake.Now().Add(time.Second)
	rig.send(t, ctx, request)
	rig.awaitIntentOf(t, request)
	requireRelay(t, rig.served)
	testwait.Until(t, "the request to wait for the relay's outcome, its bound armed at "+bound.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		select {
		case answer := <-request.answered:
			t.Fatalf("the request answered %d %s before the relay settled its attempt: it does not wait for the relay's outcome (dispatch://INFRA-7343's W5)",
				answer.Code, answer.Body.String())
		default:
		}
		armed := rig.fake.Armed()
		return armed, slices.ContainsFunc(armed, bound.Equal)
	})
}

// awaitIntentOf waits until the write of request has committed the intent of its attempt, and
// names its post where the request could not name it before it was sent.
func (rig *answersRig) awaitIntentOf(t *testing.T, request *answersRequest) {
	t.Helper()
	if request.post == "" {
		request.post, _ = awaitIntentOfMessage(t, rig.database, request.body)
		return
	}
	testwait.Until(t, fmt.Sprintf("the Retry of %s to commit the intent of attempt %d", request.post, request.attempt), func() ([]model.DeliveryIntent, bool) {
		intents := intentsOf(t, rig.database, request.post)
		return intents, slices.ContainsFunc(intents, func(intent model.DeliveryIntent) bool { return intent.Attempt == request.attempt })
	})
}

// requireAnswered fails t unless answer is 201 with request's attempt reading as want, normalized
// as the golden file is: the create's one attempt, or the Retry's.
func (rig *answersRig) requireAnswered(t *testing.T, write answersWrite, request *answersRequest, answer *httptest.ResponseRecorder, want []byte) {
	t.Helper()
	if answer.Code != http.StatusCreated {
		t.Fatalf("%s answered %d %s, want 201", write.name, answer.Code, answer.Body.String())
	}
	attempt := json.RawMessage(answer.Body.Bytes())
	if request.attempt == 1 {
		var created struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &created); err != nil || len(created.Deliveries) != 1 {
			t.Fatalf("%s answered %s, want its one attempt (%v)", write.name, answer.Body.String(), err)
		}
		attempt = created.Deliveries[0]
	}
	if read := encodeReadAsBefore(t, attempt); !bytes.Equal(read, want) {
		t.Errorf("%s answered its attempt\n%s\nwant the base's for the same outcome\n%s", write.name, read, want)
	}
}

// answersGoldenAttempt is the attempt of a golden entry - its v1 deliveries' one attempt -
// renumbered attempt, with the envelope the stand-in names by the attempt's number, and normalized
// as the golden file is.
func answersGoldenAttempt(t *testing.T, entry []byte, attempt int, session string) []byte {
	t.Helper()
	var held struct {
		V1 []json.RawMessage `json:"v1_deliveries"`
	}
	if err := json.Unmarshal(entry, &held); err != nil || len(held.V1) != 1 {
		t.Fatalf("the golden entry %s holds no one attempt (%v)", entry, err)
	}
	element := held.V1[0]
	if attempt != 1 {
		element = bytes.Replace(element, []byte(`"attempt": 1,`), fmt.Appendf(nil, `"attempt": %d,`, attempt), 1)
		element = bytes.Replace(element, []byte(`"envelope-`+session+`-1"`), fmt.Appendf(nil, `"envelope-%s-%d"`, session, attempt), 1)
	}
	return encodeReadAsBefore(t, element)
}

// answersGoldenAnswer is the answer a golden entry of a write's answer holds (readAsBeforeShape's
// body), normalized as the golden file is.
func answersGoldenAnswer(t *testing.T, entry []byte) []byte {
	t.Helper()
	var held readAsBeforeShape
	if err := json.Unmarshal(entry, &held); err != nil || len(held.Body) == 0 {
		t.Fatalf("the golden entry %s holds no answer (%v)", entry, err)
	}
	return encodeReadAsBefore(t, held.Body)
}

// attemptRead is request's attempt as the v1 read of its post gives it now, normalized.
func (rig *answersRig) attemptRead(t *testing.T, request *answersRequest) []byte {
	t.Helper()
	if request.target == "" {
		return rig.messageAttemptRead(t, request.post, request.attempt)
	}
	reads := rig.commentReads(t)
	var attempts []model.CommentDelivery
	if err := json.Unmarshal(reads.v1[request.post], &attempts); err != nil {
		t.Fatalf("decode the deliveries of comment %s: %v", request.post, err)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(reads.v1[request.post], &raw); err != nil {
		t.Fatalf("decode the deliveries of comment %s: %v", request.post, err)
	}
	for index, attempt := range attempts {
		if attempt.Target == request.target && attempt.Attempt == request.attempt {
			return encodeReadAsBefore(t, raw[index])
		}
	}
	t.Fatalf("comment %s reads no attempt %d of %s: %s", request.post, request.attempt, request.target, reads.v1[request.post])
	return nil
}

// messageAttemptRead is attempt of message as GET /api/v1/messages/{id} gives it now, normalized.
func (rig *answersRig) messageAttemptRead(t *testing.T, message string, attempt int) []byte {
	t.Helper()
	read := readDecoded[struct {
		Message struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		} `json:"message"`
	}](t, rig.handler, "/api/v1/messages/"+message).Message.Deliveries
	for _, raw := range read {
		var numbered struct {
			Attempt int `json:"attempt"`
		}
		if err := json.Unmarshal(raw, &numbered); err != nil {
			t.Fatalf("decode an attempt of message %s: %v", message, err)
		}
		if numbered.Attempt == attempt {
			return encodeReadAsBefore(t, raw)
		}
	}
	t.Fatalf("message %s reads no attempt %d: %s", message, attempt, read)
	return nil
}

// inBackgroundOn is readAsBeforeRig.inBackground with the request on ctx, whose end is the
// client going away.
func (rig *answersRig) inBackgroundOn(t *testing.T, ctx context.Context, method, target string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "alice").WithContext(ctx)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

// readAsBeforeEntries is every entry of TestTheDeliveriesOfACommentAndAMessageReadAsBefore's golden
// file as the file holds it, by its row's name. It reads the file and never writes it.
func readAsBeforeEntries(t *testing.T) map[string][]byte {
	t.Helper()
	recorded, err := os.ReadFile(readAsBeforeGolden)
	if err != nil {
		t.Fatalf("read %s: %v", readAsBeforeGolden, err)
	}
	var held []json.RawMessage
	if err := json.Unmarshal(recorded, &held); err != nil {
		t.Fatalf("decode %s: %v", readAsBeforeGolden, err)
	}
	entries := make(map[string][]byte, len(held))
	for _, raw := range held {
		var named struct {
			Row string `json:"row"`
		}
		if err := json.Unmarshal(raw, &named); err != nil {
			t.Fatalf("decode an entry of %s: %v", readAsBeforeGolden, err)
		}
		entries[named.Row] = raw
	}
	return entries
}

// relaySettleNoticeChannel is the channel the relay's settle transaction notifies with the intent's
// id (dispatch://INFRA-7343, plan v9, Decision 4), which the answers test's hub listens on.
const relaySettleNoticeChannel = "dispatch_delivery_settled"

// noticeHub is the shared LISTEN hub the answers test's server hears the relay's settle notices
// on (Deps.Notices), dialled on the test's database through a connection the test can drop: once
// dropped it redials only when the test lets it, so a notice sent meanwhile reaches nobody.
type noticeHub struct {
	hub       *pglisten.Hub
	database  *store.Store
	dedicated func(ctx context.Context, applicationName string) (*pgx.Conn, error)

	mu        sync.Mutex
	pid       uint32
	redial    chan struct{}
	redialing chan struct{}
	lost      chan struct{}
	connected chan struct{}
}

func newNoticeHub(t testing.TB, database *store.Store) *noticeHub {
	notices := &noticeHub{
		database:  database,
		dedicated: storetest.Dedicated(t, database.Pool),
		redialing: make(chan struct{}, 1), lost: make(chan struct{}, 1), connected: make(chan struct{}, 1),
	}
	notices.hub = &pglisten.Hub{Owner: "dispatch-test-notices", Dial: notices.dial}
	// A hub listens only on a channel something registered, so this one listens whatever the
	// server registers on it.
	notices.hub.Wake(relaySettleNoticeChannel)
	notices.hub.OnConnected(func() { signalOnce(notices.connected) })
	notices.hub.OnDisconnected(func() { signalOnce(notices.lost) })
	return notices
}

// signalOnce signals ch, whose buffer holds one, unless a signal is waiting in it already.
func signalOnce(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (n *noticeHub) dial(ctx context.Context) (*pgx.Conn, error) {
	n.mu.Lock()
	gate := n.redial
	n.mu.Unlock()
	if gate != nil {
		signalOnce(n.redialing)
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	conn, err := n.dedicated(ctx, "dispatch-test-notices")
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.pid = conn.PgConn().PID()
	n.mu.Unlock()
	return conn, nil
}

// run runs the hub until the test ends, once the server has registered on it, and waits for its
// first connection.
func (n *noticeHub) run(t *testing.T) {
	t.Helper()
	n.runUntil(t, func(f func()) { testcleanup.Add(t, f) })
}

// runUntil is run stopping the hub at the step it hands atEnd: a stoppable server's stop
// (newStoppableTestServer) stops its hub with it, as a process's end stops its own.
func (n *noticeHub) runUntil(t *testing.T, atEnd func(func())) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		n.hub.Run(ctx)
	}()
	atEnd(func() {
		cancel()
		<-stopped
	})
	testwait.Receive(t, "the notice hub's first connection", n.connected)
}

// drop ends the hub's connection and waits until the hub has lost it and waits to redial, which it
// does once the returned redial is called, which the test's cleanup calls too. redial waits for the
// hub's new connection.
func (n *noticeHub) drop(t *testing.T) func() {
	t.Helper()
	gate := make(chan struct{})
	n.mu.Lock()
	n.redial = gate
	pid := n.pid
	n.mu.Unlock()
	if _, err := n.database.Pool.Exec(context.Background(), `select pg_terminate_backend($1::int)`, int64(pid)); err != nil {
		t.Fatalf("end the notice hub's connection (backend %d): %v", pid, err)
	}
	testwait.Receive(t, "the notice hub to lose its connection", n.lost)
	testwait.Receive(t, "the notice hub to wait to redial", n.redialing)
	release := sync.OnceFunc(func() {
		n.mu.Lock()
		n.redial = nil
		n.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return func() {
		release()
		testwait.Receive(t, "the notice hub's new connection", n.connected)
	}
}
