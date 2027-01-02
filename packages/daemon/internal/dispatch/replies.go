package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire/posts"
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

func (c *HTTPClient) ReplyToMessage(ctx context.Context, messageID, target string, attempt int, session, body string) error {
	err := c.request(ctx, http.MethodPost, "/api/v2/messages/"+url.PathEscape(messageID)+"/replies", struct {
		posts.MessageReply
		Actor actor `json:"actor"`
	}{posts.MessageReply{Attempt: attempt, Body: &body}, sessionActor(session)}, nil)
	if !routeEnded(err) {
		return err
	}
	if target == "" {
		return fmt.Errorf("answer Dispatch message %s as a comment: the message's event names no target: %w", messageID, err)
	}
	return c.ReplyToComment(ctx, messageID, target, attempt, session, body)
}

func (c *HTTPClient) ReplyToComment(ctx context.Context, commentID, target string, attempt int, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v2/comments/"+url.PathEscape(commentID)+"/replies", struct {
		posts.CommentReply
		Actor actor `json:"actor"`
	}{posts.CommentReply{Target: &target, Attempt: attempt, Body: &body}, sessionActor(session)}, nil)
}

func (c *HTTPClient) ReplyToDirectPost(ctx context.Context, commentID, target string, attempt int, session, body string) error {
	return c.request(ctx, http.MethodPost, "/api/v2/comments/"+url.PathEscape(commentID)+"/direct-replies", struct {
		Actor   actor  `json:"actor"`
		Attempt int    `json:"attempt"`
		Target  string `json:"target"`
		Body    string `json:"body"`
	}{Actor: sessionActor(session), Attempt: attempt, Target: target, Body: body}, nil)
}

func (c *HTTPClient) ReplyOnAsk(ctx context.Context, issue, askID, session, body string) error {
	return c.postComment(ctx, issue, "", posts.CommentCreate{Body: body, AskID: &askID}, sessionActor(session))
}

func (c *HTTPClient) ReplyInThread(ctx context.Context, issue, commentID, session, body string) error {
	return c.postComment(ctx, issue, "", posts.CommentCreate{Body: body, ReplyTo: &commentID}, sessionActor(session))
}

func (c *HTTPClient) postComment(ctx context.Context, issue, idempotencyKey string, comment posts.CommentCreate, by actor) error {
	return c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(issue)+"/comments", idempotencyKey, struct {
		posts.CommentCreate
		Actor actor `json:"actor"`
	}{comment, by}, nil)
}

func (c *HTTPClient) AskThread(ctx context.Context, askID string) (AskThread, error) {
	var response struct {
		ID       string  `json:"id"`
		IssueKey *string `json:"issue_key"`
		Author   Actor   `json:"author"`
		Thread   *struct {
			Replies []Comment `json:"replies"`
		} `json:"thread"`
	}
	path := "/api/v2/asks/" + url.PathEscape(askID) + "?include=thread"
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return AskThread{}, err
	}
	if response.Thread == nil {
		return AskThread{}, failedRead(path, "the response holds no thread", fmt.Errorf("Dispatch's answer of GET %s holds no thread", path))
	}
	return AskThread{ID: response.ID, IssueKey: response.IssueKey, Author: response.Author, Replies: response.Thread.Replies}, nil
}

func (c *HTTPClient) Thread(ctx context.Context, commentID string) (Thread, error) {
	var response struct {
		Comment
		Replies []Comment `json:"replies"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/comments/"+url.PathEscape(commentID), nil, &response); err != nil {
		return Thread{}, err
	}
	return Thread{Root: response.Comment, Replies: response.Replies}, nil
}
