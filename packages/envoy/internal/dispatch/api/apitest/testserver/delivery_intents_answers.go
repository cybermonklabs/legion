//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *AnswersRig) CheckSendCapability(t *testing.T) {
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
		{name: "session creates an issue message", path: "/api/v1/issues/" + rig.Issue + "/messages", capabilities: capability, session: true},
		{name: "v1 message Retry", path: "/api/v1/messages/%s/deliveries", capabilities: capability, retry: true},
		{name: "v2 message Retry", path: "/api/v2/messages/%s/deliveries", capabilities: capability, retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := t.Name()
			request := &apitest.AnswersRequest{
				Method: http.MethodPost, Path: tc.path, Body: body, Attempt: 1,
				Input:   map[string]any{"body": body, "delivery": "steer"},
				Headers: make(http.Header),
			}
			if tc.capabilities != "" {
				request.Headers.Set(contracts.DispatchWebBuildHeader, "/assets/index.js")
				request.Headers.Set(contracts.DispatchWebCapabilitiesHeader, tc.capabilities)
			}
			if tc.session {
				request.Headers.Del(contracts.DispatchWebBuildHeader)
				request.Headers.Set("Authorization", "Bearer agent-token")
				request.Input["target"] = "session:s-connected"
				request.Input["actor"] = map[string]string{"kind": "session", "id": "s-role-holder"}
			}
			if tc.personToken {
				token := PersonalTokenHolding(t, rig.Database, model.ScopePerson)
				request.Headers.Del(contracts.DispatchWebBuildHeader)
				request.Headers.Set("Authorization", "Bearer "+token)
			}
			if tc.retry {
				request.Post = rig.DirectMessage(t, body, "s-connected", nil)
				AwaitAttemptSettled(t, rig.Database, request.Post, "", 1)
				request.Path = fmt.Sprintf(tc.path, request.Post)
				request.Input = map[string]any{"delivery": "steer"}
				request.Attempt = 2
			}
			release := rig.Listened.Hold(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if !tc.early {
				rig.AwaitWaiting(t, ctx, request)
				release()
				answer := testwait.Receive(t, "the settled Send answer", request.Answered)
				if answer.Code != http.StatusCreated {
					t.Fatalf("Send status = %d, want 201: %s", answer.Code, answer.Body.String())
				}
				var attempt model.MessageDelivery
				if tc.retry {
					attempt = apitest.DecodeBody[model.MessageDelivery](t, answer)
				} else {
					message := apitest.DecodeBody[model.Message](t, answer)
					if len(message.Deliveries) != 1 || (tc.session && message.Author.Kind != "session") {
						t.Fatalf("Send answer = %+v", message)
					}
					attempt = message.Deliveries[0]
				}
				if attempt.Attempt != request.Attempt || attempt.State != "sent" || attempt.SessionID != "s-connected" {
					t.Fatalf("Send attempt = %+v, want attempt %d sent to s-connected", attempt, request.Attempt)
				}
				return
			}
			committed := make(chan core.DeliveryWriteForTest, 1)
			(*api.ServerAfterDeliveryCommitForTest(rig.Served)) = func(_ context.Context, write core.DeliveryWriteForTest) { committed <- write }
			defer func() { (*api.ServerAfterDeliveryCommitForTest(rig.Served)) = nil }()
			bound := rig.Fake.Now().Add(conversationkit.RelayOutcomeBoundForTest)
			rig.Send(t, ctx, request)
			rig.AwaitIntentOf(t, request)
			answer := testwait.Until(t, "Send to answer while its relay is held", func() (*httptest.ResponseRecorder, bool) {
				select {
				case answer := <-request.Answered:
					return answer, true
				default:
					if slices.ContainsFunc(rig.Fake.Armed(), bound.Equal) {
						cancel()
						testwait.Receive(t, "the waiting request to end", request.Answered)
						t.Fatal("Send armed the relay wait despite naming send-at-commit")
					}
					return nil, false
				}
			})
			write := testwait.Receive(t, "the post-commit hook", committed)
			if write.PostID != request.Post || len(write.IntentIDs) != 1 {
				t.Fatalf("post-commit hook saw %+v, want the Send and its intent", write)
			}
			pending := rig.AttemptRead(t, request)
			if !bytes.Contains(pending, []byte(`"state": "pending"`)) {
				t.Fatalf("held attempt = %s, want pending", pending)
			}
			rig.RequireAnswered(t, AnswersWrite{Name: tc.name}, request, answer, pending)
			release()
			if state := AwaitAttemptSettled(t, rig.Database, request.Post, "", 1); state != "sent" {
				t.Fatalf("relayed attempt = %q, want sent", state)
			}
		})
	}
}

type AnswersRig struct {
	*IntentRig
	Fake    *clocktest.Fake
	Notices *apitest.NoticeHub
}

func NewAnswersRig(t *testing.T) *AnswersRig {
	t.Helper()
	steer := []string{"steer"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-connected":   {Title: "connected", Capabilities: steer},
		"s-role-holder": {Title: "role holder", Capabilities: steer},
		"s-stopped":     {Title: "stopped", Capabilities: steer, Registry: apitest.ReadAsBeforeStopped, Answer: apitest.ReadAsBeforeAnswersStopped},
		"s-btw-only":    {Title: "btw only", Capabilities: []string{"btw"}},
		"s-refuses":     {Title: "refuses", Capabilities: steer, Answer: apitest.ReadAsBeforeModeRefused},
	}, map[string]string{"mention-holder": "s-role-holder"})
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	fake := clocktest.New(time.Now())
	rig := &AnswersRig{
		IntentRig: NewIntentRig(t, "GLD", listener, fake, TestServerOptions{Store: database, Notices: notices.Hub}),
		Fake:      fake, Notices: notices,
	}
	notices.Run(t)
	RunRelayBeside(t, rig.Served)
	return rig
}

func (rig *AnswersRig) RequireCommentAnswersPendingAtOnce(t *testing.T, body, target string, compare func(answer []byte)) {
	t.Helper()
	release := rig.Listener.Stall(t, body, 0)
	comment, answered := rig.Mention(t, body, target)
	if intents := IntentsOf(t, rig.Database, comment); len(intents) != 1 || intents[0].State != model.IntentPending {
		t.Fatalf("the comment's create committed the intents %+v, want its mention's one, pending as the create answers (dispatch://INFRA-7343's W3)", intents)
	}
	compare(answered.Body.Bytes())
	release()
	RequireRelay(t, rig.Served)
	AwaitIntentsSettled(t, rig.Database, comment)
}

func (rig *AnswersRig) RequireBroadcastAnswersPendingAtOnce(t *testing.T) {
	const body = "a broadcast whose copies' attempts answer pending at once"
	var release func()
	(*api.ServerBeforeDeliveryCommitForTest(rig.Served)) = func(context.Context, pgx.Tx, core.DeliveryWriteForTest) error {
		if release == nil {
			release = rig.Listener.HoldLookups(t, apitest.ListenerLookupPath("session:s-connected"))
		}
		return nil
	}
	defer func() { (*api.ServerBeforeDeliveryCommitForTest(rig.Served)) = nil }()
	response := apitest.PostBroadcast(t, rig.Handler, map[string]any{"body": body, "delivery": "steer", "session_ids": []string{"s-connected"}}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("the broadcast: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[struct {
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
	if intents := IntentsOf(t, rig.Database, copied.ID); len(intents) != 1 || intents[0].State != model.IntentPending {
		t.Fatalf("the broadcast committed the intents %+v for its copy, want one, pending as the create answers (dispatch://INFRA-7343's W3)", intents)
	}
	answered, read := apitest.EncodeReadAsBefore(t, copied.Deliveries[0]), rig.messageAttemptRead(t, copied.ID, 1)
	if !bytes.Equal(answered, read) || !bytes.Contains(answered, []byte(`"state": "pending"`)) {
		t.Errorf("the broadcast answered its copy's attempt\n%s\nwhere the copy reads\n%s\nwant the pending attempt as it reads", answered, read)
	}
	release()
	RequireRelay(t, rig.Served)
	AwaitIntentsSettled(t, rig.Database, copied.ID)
}

type AnswersWrite struct {
	Name    string
	Prepare func(t *testing.T, rig *AnswersRig, session, body string) *apitest.AnswersRequest
	Golden  map[string]string
	Retried map[string]string
	Repeats bool
}

func (write AnswersWrite) Answer(t *testing.T, golden map[string][]byte, session string, attempt int) []byte {
	t.Helper()
	if write.Retried == nil {
		return apitest.AnswersGoldenAttempt(t, golden[write.Golden[session]], attempt, session)
	}
	return apitest.AnswersGoldenAnswer(t, golden[write.Retried[session]], session, attempt, write.Repeats)
}

func (write AnswersWrite) PendingAnswer(t *testing.T, pending []byte) []byte {
	t.Helper()
	if write.Retried == nil {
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
	return apitest.EncodeReadAsBefore(t, json.RawMessage(answer))
}

func (rig *AnswersRig) Send(t *testing.T, ctx context.Context, request *apitest.AnswersRequest) {
	t.Helper()
	request.Answered = rig.InBackgroundOn(t, ctx, request)
}

func (rig *AnswersRig) AwaitWaiting(t *testing.T, ctx context.Context, request *apitest.AnswersRequest) {
	t.Helper()
	bound := rig.Fake.Now().Add(time.Second)
	rig.Send(t, ctx, request)
	rig.AwaitIntentOf(t, request)
	RequireRelay(t, rig.Served)
	testwait.Until(t, "the request to wait for the relay's outcome, its bound armed at "+bound.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		select {
		case answer := <-request.Answered:
			t.Fatalf("the request answered %d %s before the relay settled its attempt: it does not wait for the relay's outcome (dispatch://INFRA-7343's W5)",
				answer.Code, answer.Body.String())
		default:
		}
		armed := rig.Fake.Armed()
		return armed, slices.ContainsFunc(armed, bound.Equal)
	})
}

func (rig *AnswersRig) AwaitIntentOf(t *testing.T, request *apitest.AnswersRequest) {
	t.Helper()
	if request.Post == "" {
		request.Post, _ = AwaitIntentOfMessage(t, rig.Database, request.Body)
		return
	}
	testwait.Until(t, fmt.Sprintf("the Retry of %s to commit the intent of attempt %d", request.Post, request.Attempt), func() ([]model.DeliveryIntent, bool) {
		intents := IntentsOf(t, rig.Database, request.Post)
		return intents, slices.ContainsFunc(intents, func(intent model.DeliveryIntent) bool { return intent.Attempt == request.Attempt })
	})
}

func (rig *AnswersRig) RequireAnswered(t *testing.T, write AnswersWrite, request *apitest.AnswersRequest, answer *httptest.ResponseRecorder, want []byte) {
	t.Helper()
	if answer.Code != http.StatusCreated {
		t.Fatalf("%s answered %d %s, want 201", write.Name, answer.Code, answer.Body.String())
	}
	attempt := json.RawMessage(answer.Body.Bytes())
	if request.Attempt == 1 {
		var created struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &created); err != nil || len(created.Deliveries) != 1 {
			t.Fatalf("%s answered %s, want its one attempt (%v)", write.Name, answer.Body.String(), err)
		}
		attempt = created.Deliveries[0]
	}
	if read := apitest.EncodeReadAsBefore(t, attempt); !bytes.Equal(read, want) {
		t.Errorf("%s answered its attempt\n%s\nwant the base's for the same outcome\n%s", write.Name, read, want)
	}
}

func (rig *AnswersRig) AttemptRead(t *testing.T, request *apitest.AnswersRequest) []byte {
	t.Helper()
	if request.Target == "" {
		return rig.messageAttemptRead(t, request.Post, request.Attempt)
	}
	reads := rig.CommentReads(t)
	var attempts []model.CommentDelivery
	if err := json.Unmarshal(reads.V1[request.Post], &attempts); err != nil {
		t.Fatalf("decode the deliveries of comment %s: %v", request.Post, err)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(reads.V1[request.Post], &raw); err != nil {
		t.Fatalf("decode the deliveries of comment %s: %v", request.Post, err)
	}
	for index, attempt := range attempts {
		if attempt.Target == request.Target && attempt.Attempt == request.Attempt {
			return apitest.EncodeReadAsBefore(t, raw[index])
		}
	}
	t.Fatalf("comment %s reads no attempt %d of %s: %s", request.Post, request.Attempt, request.Target, reads.V1[request.Post])
	return nil
}

func (rig *AnswersRig) messageAttemptRead(t *testing.T, message string, attempt int) []byte {
	t.Helper()
	read := apitest.ReadDecoded[struct {
		Message struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		} `json:"message"`
	}](t, rig.Handler, "/api/v1/messages/"+message).Message.Deliveries
	for _, raw := range read {
		var numbered struct {
			Attempt int `json:"attempt"`
		}
		if err := json.Unmarshal(raw, &numbered); err != nil {
			t.Fatalf("decode an attempt of message %s: %v", message, err)
		}
		if numbered.Attempt == attempt {
			return apitest.EncodeReadAsBefore(t, raw)
		}
	}
	t.Fatalf("message %s reads no attempt %d: %s", message, attempt, read)
	return nil
}

func (rig *AnswersRig) InBackgroundOn(t *testing.T, ctx context.Context, send *apitest.AnswersRequest) <-chan *httptest.ResponseRecorder {
	t.Helper()
	login := "alice"
	if send.Headers.Get("Authorization") != "" {
		login = ""
	}
	request := apitest.NewDispatchRequest(t, send.Method, send.Path, send.Input, login).WithContext(ctx)
	for header, values := range send.Headers {
		for _, value := range values {
			request.Header.Add(header, value)
		}
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}
