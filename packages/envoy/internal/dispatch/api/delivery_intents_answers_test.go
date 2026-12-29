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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	t.Run("Send capability", func(t *testing.T) {
		rig.checkSendCapability(t)
	})

	for _, write := range answersWrites() {
		for _, row := range answersRows() {
			t.Run(write.name+": "+row.name, func(t *testing.T) { row.run(t, rig, write, golden) })
		}
	}
}

func (rig *answersRig) checkSendCapability(t *testing.T) {
	const capability = "send-at-commit"
	for _, tc := range []struct {
		name, path, capabilities           string
		session, personToken, retry, early bool
	}{
		{name: "v1 web Send", path: "/api/v1/agents/s-connected/messages", capabilities: "document-delete, " + capability, early: true},
		{name: "v2 web Send", path: "/api/v2/agents/s-connected/messages", capabilities: capability, early: true},
		{name: "CLI without page headers", path: "/api/v1/agents/s-connected/messages", personToken: true},
		{name: "earlier web page", path: "/api/v1/agents/s-connected/messages", capabilities: "document-delete"},
		{name: "unknown token", path: "/api/v1/agents/s-connected/messages", capabilities: capability + "-extra"},
		{name: "agent sends for a person", path: "/api/v1/agents/s-connected/messages?session=s-role-holder", capabilities: capability, personToken: true},
		{name: "session creates an issue message", path: "/api/v1/issues/" + rig.issue + "/messages", capabilities: capability, session: true},
		{name: "v1 message Retry", path: "/api/v1/messages/%s/deliveries", capabilities: capability, retry: true},
		{name: "v2 message Retry", path: "/api/v2/messages/%s/deliveries", capabilities: capability, retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := t.Name()
			request := &answersRequest{
				method: http.MethodPost, path: tc.path, body: body, attempt: 1,
				input:   map[string]any{"body": body, "delivery": "steer"},
				headers: make(http.Header),
			}
			if tc.capabilities != "" {
				request.headers.Set(contracts.DispatchWebBuildHeader, "/assets/index.js")
				request.headers.Set(contracts.DispatchWebCapabilitiesHeader, tc.capabilities)
			}
			if tc.session {
				request.headers.Del(contracts.DispatchWebBuildHeader)
				request.headers.Set("Authorization", "Bearer agent-token")
				request.input["target"] = "session:s-connected"
				request.input["actor"] = map[string]string{"kind": "session", "id": "s-role-holder"}
			}
			if tc.personToken {
				token := personalTokenHolding(t, rig.database, model.ScopePerson)
				request.headers.Del(contracts.DispatchWebBuildHeader)
				request.headers.Set("Authorization", "Bearer "+token)
			}
			if tc.retry {
				request.post = rig.directMessage(t, body, "s-connected", nil)
				awaitAttemptSettled(t, rig.database, request.post, "", 1)
				request.path = fmt.Sprintf(tc.path, request.post)
				request.input = map[string]any{"delivery": "steer"}
				request.attempt = 2
			}
			release := rig.listened.hold(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if !tc.early {
				rig.awaitWaiting(t, ctx, request)
				release()
				answer := testwait.Receive(t, "the settled Send answer", request.answered)
				if answer.Code != http.StatusCreated {
					t.Fatalf("Send status = %d, want 201: %s", answer.Code, answer.Body.String())
				}
				var attempt model.MessageDelivery
				if tc.retry {
					attempt = decodeBody[model.MessageDelivery](t, answer)
				} else {
					message := decodeBody[model.Message](t, answer)
					if len(message.Deliveries) != 1 || (tc.session && message.Author.Kind != "session") {
						t.Fatalf("Send answer = %+v", message)
					}
					attempt = message.Deliveries[0]
				}
				if attempt.Attempt != request.attempt || attempt.State != "sent" || attempt.SessionID != "s-connected" {
					t.Fatalf("Send attempt = %+v, want attempt %d sent to s-connected", attempt, request.attempt)
				}
				return
			}
			committed := make(chan deliveryWrite, 1)
			rig.served.afterDeliveryCommit = func(_ context.Context, write deliveryWrite) { committed <- write }
			defer func() { rig.served.afterDeliveryCommit = nil }()
			bound := rig.fake.Now().Add(relayOutcomeBound)
			rig.send(t, ctx, request)
			rig.awaitIntentOf(t, request)
			answer := testwait.Until(t, "Send to answer while its relay is held", func() (*httptest.ResponseRecorder, bool) {
				select {
				case answer := <-request.answered:
					return answer, true
				default:
					if slices.ContainsFunc(rig.fake.Armed(), bound.Equal) {
						cancel()
						testwait.Receive(t, "the waiting request to end", request.answered)
						t.Fatal("Send armed the relay wait despite naming send-at-commit")
					}
					return nil, false
				}
			})
			write := testwait.Receive(t, "the post-commit hook", committed)
			if write.PostID != request.post || len(write.IntentIDs) != 1 {
				t.Fatalf("post-commit hook saw %+v, want the Send and its intent", write)
			}
			pending := rig.attemptRead(t, request)
			if !bytes.Contains(pending, []byte(`"state": "pending"`)) {
				t.Fatalf("held attempt = %s, want pending", pending)
			}
			rig.requireAnswered(t, answersWrite{name: tc.name}, request, answer, pending)
			release()
			if state := awaitAttemptSettled(t, rig.database, request.post, "", 1); state != "sent" {
				t.Fatalf("relayed attempt = %q, want sent", state)
			}
		})
	}
}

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
		"s-refuses":     {title: "refuses", capabilities: steer, answer: readAsBeforeModeRefused},
	}, map[string]string{"mention-holder": "s-role-holder"})
	database := storetest.Open(t)
	notices := newNoticeHub(database)
	fake := clocktest.New(time.Now())
	rig := &answersRig{
		intentRig: newIntentRig(t, "GLD", listener, fake, testServerOptions{store: database, notices: notices.hub}),
		fake:      fake, notices: notices,
	}
	notices.run(t)
	runRelayBeside(t, rig.served)
	return rig
}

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

func (rig *answersRig) requireBroadcastAnswersPendingAtOnce(t *testing.T) {
	const body = "a broadcast whose copies' attempts answer pending at once"
	// The relay pins the copy's session from its own lookup of s-connected before it sends, so a
	// stall at the send leaves the read below racing that pin. The create's lookup comes before its
	// write, so a hold set inside the write's transaction holds the relay's lookup alone.
	var release func()
	rig.served.beforeDeliveryCommit = func(context.Context, pgx.Tx, deliveryWrite) error {
		if release == nil {
			release = rig.listener.holdLookups(t, listenerLookupPath("session:s-connected"))
		}
		return nil
	}
	defer func() { rig.served.beforeDeliveryCommit = nil }()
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

type answersWrite struct {
	name    string
	prepare func(t *testing.T, rig *answersRig, session, body string) *answersRequest
	golden  map[string]string
	retried map[string]string
}

func (write answersWrite) answer(t *testing.T, golden map[string][]byte, session string, attempt int) []byte {
	t.Helper()
	if write.retried == nil {
		return answersGoldenAttempt(t, golden[write.golden[session]], attempt, session)
	}
	return answersGoldenAnswer(t, golden[write.retried[session]])
}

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

func answersRetried(mention bool) map[string]string {
	rows := map[string]string{}
	for _, retry := range readAsBeforeRetries() {
		if retry.mention == mention {
			rows[retry.session] = retry.name
		}
	}
	return rows
}

type answersRequest struct {
	method, path string
	input        map[string]any
	answered     <-chan *httptest.ResponseRecorder
	body         string
	post         string
	target       string
	attempt      int
	headers      http.Header
}

func (rig *answersRig) send(t *testing.T, ctx context.Context, request *answersRequest) {
	t.Helper()
	request.answered = rig.inBackgroundOn(t, ctx, request)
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

func answersBody(t *testing.T, write answersWrite) string {
	return write.name + ", " + t.Name()
}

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

func answersGoldenAnswer(t *testing.T, entry []byte) []byte {
	t.Helper()
	var held readAsBeforeShape
	if err := json.Unmarshal(entry, &held); err != nil || len(held.Body) == 0 {
		t.Fatalf("the golden entry %s holds no answer (%v)", entry, err)
	}
	return encodeReadAsBefore(t, held.Body)
}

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

func (rig *answersRig) inBackgroundOn(t *testing.T, ctx context.Context, send *answersRequest) <-chan *httptest.ResponseRecorder {
	t.Helper()
	login := "alice"
	if send.headers.Get("Authorization") != "" {
		login = ""
	}
	request := newDispatchRequest(t, send.method, send.path, send.input, login).WithContext(ctx)
	for header, values := range send.headers {
		for _, value := range values {
			request.Header.Add(header, value)
		}
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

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

const relaySettleNoticeChannel = "dispatch_delivery_settled"

type noticeHub struct {
	hub      *pglisten.Hub
	database *store.Store

	mu        sync.Mutex
	pid       uint32
	redial    chan struct{}
	redialing chan struct{}
	lost      chan struct{}
	connected chan struct{}
}

func newNoticeHub(database *store.Store) *noticeHub {
	notices := &noticeHub{
		database:  database,
		redialing: make(chan struct{}, 1), lost: make(chan struct{}, 1), connected: make(chan struct{}, 1),
	}
	notices.hub = &pglisten.Hub{Owner: "dispatch-test-notices", Dial: notices.dial}
	notices.hub.Wake(relaySettleNoticeChannel)
	notices.hub.OnConnected(func() { signalOnce(notices.connected) })
	notices.hub.OnDisconnected(func() { signalOnce(notices.lost) })
	return notices
}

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
	conn, err := n.database.Pool.Dedicated(ctx, "dispatch-test-notices")
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.pid = conn.PgConn().PID()
	n.mu.Unlock()
	return conn, nil
}

func (n *noticeHub) run(t *testing.T) {
	t.Helper()
	n.runUntil(t, func(f func()) { testcleanup.Add(t, f) })
}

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
