package dispatch

import (
	"context"
	"net/http"
	"net/url"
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

// ReplyToDirectPost answers a delivery attempt of a post of a direct conversation, or of a carried
// post to a role that no session owns yet, as session (POST
// /api/v2/comments/{id}/direct-replies), naming the attempt's target, `session:<id>` or
// `role:<name>`. The body holds only the members the delegated operation direct-reply allows, so
// the same request serves under the session's delegated token. Dispatch keeps one reply per
// attempt: it answers 201 with the reply it stored, and a repeat 200 with that first reply, so a
// re-post after a restart posts nothing.
func (c *HTTPClient) ReplyToDirectPost(ctx context.Context, commentID, target string, attempt int, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v2/comments/"+url.PathEscape(commentID)+"/direct-replies", struct {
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
