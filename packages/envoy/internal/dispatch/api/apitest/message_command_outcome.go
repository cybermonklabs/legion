//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const WaitingForCost = "/cost is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply."

type CommandReplyFixture struct {
	T       *testing.T
	Handler http.Handler
	Db      *store.Store
	Version int
}

func (f CommandReplyFixture) Send(body, mode string, accept bool) model.Message {
	f.T.Helper()
	created := PostAgentMessage(f.T, f.Handler, "s1", map[string]any{"body": body, "delivery": mode}, "alice")
	if created.Code != http.StatusCreated {
		f.T.Fatalf("send: status=%d body=%s", created.Code, created.Body.String())
	}
	message := DecodeBody[model.Message](f.T, created)
	if accept {
		if response := AcceptDelivery(f.T, f.Handler, message.ID, 1, "s1"); response.Code != http.StatusOK {
			f.T.Fatalf("accept: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	return message
}

func (f CommandReplyFixture) Reply(id string, attempt int, session string, followUp bool, input map[string]any) *httptest.ResponseRecorder {
	f.T.Helper()
	path := "/api/v1/messages/" + id + "/reply"
	if f.Version == 2 {
		path = "/api/v2/comments/" + id + "/replies"
	}
	if followUp {
		path += "?follow_up=true"
	}
	input["attempt"] = attempt
	input["actor"] = model.Actor{Kind: "session", ID: session}
	return BearerRequest(f.T, f.Handler, http.MethodPost, path, input)
}

func (f CommandReplyFixture) Body(id, body, outcome string, followUp bool, status int) model.Message {
	f.T.Helper()
	input := map[string]any{"body": body}
	if outcome != "" {
		input["command_outcome"] = outcome
	}
	response := f.Reply(id, 1, "s1", followUp, input)
	if response.Code != status {
		f.T.Fatalf("reply: status=%d body=%s, want %d", response.Code, response.Body.String(), status)
	}
	reply := DecodeBody[struct {
		model.Message
		Answers *string `json:"answers"`
	}](f.T, response)
	if f.Version == 2 {
		reply.InReplyTo = reply.Answers
	}
	return reply.Message
}

func (f CommandReplyFixture) Fail(id, message, outcome string) model.MessageDelivery {
	f.T.Helper()
	response := f.Reply(id, 1, "s1", false, map[string]any{"error": message, "command_outcome": outcome})
	if response.Code != http.StatusOK {
		f.T.Fatalf("error reply: status=%d body=%s", response.Code, response.Body.String())
	}
	receipt := DecodeBody[model.MessageDelivery](f.T, response)
	if receipt.State != "failed" || receipt.Error == nil || *receipt.Error != message {
		f.T.Fatalf("error reply: got %+v, want a failed receipt with error %q", receipt, message)
	}
	return receipt
}

func RequireCommandAnswer(t *testing.T, items []displaymodel.SessionAnswerWithTrees, message model.Message, want model.SessionAnswerCommandOutcome) {
	t.Helper()
	for _, item := range items {
		if item.ID == message.ID {
			if item.CommandOutcome != want || item.Text != message.Body {
				t.Fatalf("answer for %s: text=%q outcome=%q, want %q and %q", message.ID, item.Text, item.CommandOutcome, message.Body, want)
			}
			return
		}
	}
	t.Fatalf("no answer for %s in %+v", message.ID, items)
}

func (f CommandReplyFixture) Answers() []displaymodel.SessionAnswerWithTrees {
	f.T.Helper()
	response := DispatchRequest(f.T, f.Handler, http.MethodGet, fmt.Sprintf("/api/v%d/agents/s1/answers?command_outcomes=true", f.Version), nil, "alice")
	if response.Code != http.StatusOK {
		f.T.Fatalf("answers: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[displaymodel.SessionAnswersResponse](f.T, response).Items
}
