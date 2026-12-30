package dispatch

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/listenerwire"
)

type Comment struct {
	ID     string `json:"id"`
	Author Actor  `json:"author"`
	Body   string `json:"body"`
}

type AskThread struct {
	ID       string
	IssueKey *string
	Author   Actor
	Replies  []Comment
}

type Thread struct {
	Root    Comment
	Replies []Comment
}

func (c *HTTPClient) ReplyWithGrant(ctx context.Context, origin listenerwire.AnswerOrigin, attempt int, session, body string) error {
	if !origin.Valid() {
		return errors.New("invalid Dispatch answer grant")
	}
	var collection, target string
	switch origin.Route {
	case listenerwire.AnswerMessageReply:
		collection = "messages"
	case listenerwire.AnswerCommentReply:
		collection, target = "comments", origin.Recipient
	default:
		return errors.New("the answer grant names no Dispatch reply route")
	}
	return c.request(ctx, http.MethodPost, "/api/v1/"+collection+"/"+url.PathEscape(origin.Origin)+"/reply", struct {
		Actor           actor  `json:"actor"`
		Attempt         int    `json:"attempt"`
		Body            string `json:"body"`
		Target          string `json:"target,omitempty"`
		AnswerRecipient string `json:"answer_recipient"`
		AnswerDelivery  string `json:"answer_delivery"`
		AnswerKey       string `json:"answer_key"`
	}{
		Actor: sessionActor(session), Attempt: attempt, Body: body, Target: target,
		AnswerRecipient: origin.Recipient, AnswerDelivery: origin.Delivery, AnswerKey: origin.Key(),
	}, nil)
}

func (c *HTTPClient) ReplyToMessage(ctx context.Context, messageID string, attempt int, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v1/messages/"+url.PathEscape(messageID)+"/reply", struct {
		Actor   actor  `json:"actor"`
		Attempt int    `json:"attempt"`
		Body    string `json:"body"`
	}{Actor: sessionActor(session), Attempt: attempt, Body: body}, nil)
}

func (c *HTTPClient) ReplyToComment(ctx context.Context, commentID, target string, attempt int, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v1/comments/"+url.PathEscape(commentID)+"/reply", struct {
		Actor   actor  `json:"actor"`
		Target  string `json:"target"`
		Attempt int    `json:"attempt"`
		Body    string `json:"body"`
	}{Actor: sessionActor(session), Target: target, Attempt: attempt, Body: body}, nil)
}

func (c *HTTPClient) ReplyToDirectPost(ctx context.Context, commentID, target string, attempt int, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v2/comments/"+url.PathEscape(commentID)+"/replies", struct {
		Actor   actor  `json:"actor"`
		Attempt int    `json:"attempt"`
		Target  string `json:"target"`
		Body    string `json:"body"`
	}{Actor: sessionActor(session), Attempt: attempt, Target: target, Body: body}, nil)
}

func (c *HTTPClient) ReplyOnAsk(ctx context.Context, issue, askID, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v1/issues/"+url.PathEscape(issue)+"/comments", struct {
		Actor actor  `json:"actor"`
		Body  string `json:"body"`
		AskID string `json:"ask_id"`
	}{Actor: sessionActor(session), Body: body, AskID: askID}, nil)
}

func (c *HTTPClient) ReplyInThread(ctx context.Context, issue, commentID, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v1/issues/"+url.PathEscape(issue)+"/comments", struct {
		Actor   actor  `json:"actor"`
		Body    string `json:"body"`
		ReplyTo string `json:"reply_to"`
	}{Actor: sessionActor(session), Body: body, ReplyTo: commentID}, nil)
}

func (c *HTTPClient) AskThread(ctx context.Context, askID string) (AskThread, error) {
	var response struct {
		Ask struct {
			ID       string  `json:"id"`
			IssueKey *string `json:"issue_key"`
			Author   Actor   `json:"author"`
		} `json:"ask"`
		Replies []Comment `json:"replies"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/asks/"+url.PathEscape(askID), nil, &response); err != nil {
		return AskThread{}, err
	}
	return AskThread{ID: response.Ask.ID, IssueKey: response.Ask.IssueKey, Author: response.Ask.Author, Replies: response.Replies}, nil
}

func (c *HTTPClient) Thread(ctx context.Context, commentID string) (Thread, error) {
	var response struct {
		Comment Comment   `json:"comment"`
		Replies []Comment `json:"replies"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/comments/"+url.PathEscape(commentID), nil, &response); err != nil {
		return Thread{}, err
	}
	return Thread{Root: response.Comment, Replies: response.Replies}, nil
}
