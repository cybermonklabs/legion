package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/listenerwire"
)

// Reply is one reply of a message turn: Body, to Origin, as the original recipient's answer to
// that delivery's Attempt, posted for Session.
type Reply struct {
	Session uuid.UUID
	Origin  listenerwire.AnswerOrigin
	Attempt int
	Body    string
}

// ReplyPosted is Dispatch's answer to a reply: the post's id, and whether Dispatch answered with
// an answer it already held under the same key.
type ReplyPosted struct {
	ID       string
	Replayed bool
}

func (p ReplyPosted) String() string {
	if p.Replayed {
		return fmt.Sprintf("The reply was already posted as %s; Dispatch kept that one answer.", p.ID)
	}
	return fmt.Sprintf("Replied at the message's origin (post %s).", p.ID)
}

// Replier posts a message turn's reply to its Dispatch origin.
type Replier interface {
	Reply(ctx context.Context, r Reply) (ReplyPosted, error)
}

// CredentialSource gives the bearer of a session's own Dispatch identity.
type CredentialSource interface {
	DispatchToken(ctx context.Context, session uuid.UUID) (string, error)
}

// FileCredential is a CredentialSource that reads one bearer from a file at each reply, for every
// session: a test's or a runner's credential.
type FileCredential string

func (f FileCredential) DispatchToken(context.Context, uuid.UUID) (string, error) {
	data, err := os.ReadFile(string(f))
	if err != nil {
		return "", fmt.Errorf("read the Dispatch credential: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("the Dispatch credential file %s is empty", f)
	}
	return token, nil
}

// DispatchReplies posts replies through Dispatch's reply routes, POST /api/v1/messages/{id}/reply
// and POST /api/v1/comments/{id}/reply, with the session's own Dispatch credential. The request
// carries answer_key, answer_recipient and answer_delivery, derived here from the grant and never
// from the model; Dispatch recomputes the key and keeps one answer for it. A post whose outcome is
// unknown (no answer, or a server error) is sent again with the same key, so Dispatch answers the
// first answer with Dispatch-Answer-Replayed rather than storing a second.
type DispatchReplies struct {
	BaseURL    string
	Credential CredentialSource
	Client     *http.Client
	Tries      int
}

// AnswerReplayedHeader marks Dispatch's answer to a repeated key: the first answer, not a new one.
const AnswerReplayedHeader = "Dispatch-Answer-Replayed"

// dispatchReplyBody is the body of a keyed reply on either route. Target is a comment reply's only.
type dispatchReplyBody struct {
	Attempt         int     `json:"attempt"`
	Body            string  `json:"body"`
	Target          *string `json:"target,omitempty"`
	AnswerKey       string  `json:"answer_key"`
	AnswerRecipient string  `json:"answer_recipient"`
	AnswerDelivery  string  `json:"answer_delivery"`
}

// replyRequest is the route and body of r: every answer field comes from r's grant.
func replyRequest(r Reply) (string, dispatchReplyBody, error) {
	o := r.Origin
	if !o.Valid() {
		return "", dispatchReplyBody{}, errors.New("the reply grant is not valid")
	}
	if r.Attempt < 1 {
		return "", dispatchReplyBody{}, fmt.Errorf("the reply grant has no delivery attempt (%d)", r.Attempt)
	}
	body := dispatchReplyBody{Attempt: r.Attempt, Body: r.Body, AnswerKey: o.Key(), AnswerRecipient: o.Recipient, AnswerDelivery: o.Delivery}
	switch o.Route {
	case listenerwire.AnswerMessageReply:
		return "/api/v1/messages/" + url.PathEscape(o.Origin) + "/reply", body, nil
	case listenerwire.AnswerCommentReply:
		target := o.Recipient
		body.Target = &target
		return "/api/v1/comments/" + url.PathEscape(o.Origin) + "/reply", body, nil
	}
	return "", dispatchReplyBody{}, fmt.Errorf("the route %s is not a Dispatch reply", o.Route)
}

// Reply posts r and answers the post Dispatch holds for r's key.
func (d DispatchReplies) Reply(ctx context.Context, r Reply) (ReplyPosted, error) {
	path, body, err := replyRequest(r)
	if err != nil {
		return ReplyPosted{}, err
	}
	base, err := url.Parse(d.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return ReplyPosted{}, fmt.Errorf("the Dispatch URL %q is not a base URL", d.BaseURL)
	}
	if d.Credential == nil {
		return ReplyPosted{}, errors.New("no Dispatch credential source")
	}
	token, err := d.Credential.DispatchToken(ctx, r.Session)
	if err != nil {
		return ReplyPosted{}, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return ReplyPosted{}, err
	}
	client, tries := d.Client, d.Tries
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if tries <= 0 {
		tries = 3
	}
	target := strings.TrimSuffix(base.String(), "/") + path
	var last error
	for try := range tries {
		if try > 0 {
			select {
			case <-ctx.Done():
				return ReplyPosted{}, ctx.Err()
			case <-time.After(time.Duration(try) * 500 * time.Millisecond):
			}
		}
		posted, retry, err := d.post(ctx, client, target, token, payload)
		if err == nil || !retry {
			return posted, err
		}
		last = err
	}
	return ReplyPosted{}, fmt.Errorf("after %d tries with the same answer key: %w", tries, last)
}

// post sends one try. retry is whether its outcome is unknown, so the same key may go again.
func (d DispatchReplies) post(ctx context.Context, client *http.Client, target, token string, payload []byte) (ReplyPosted, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return ReplyPosted{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return ReplyPosted{}, ctx.Err() == nil, fmt.Errorf("post the reply: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ReplyPosted{}, true, fmt.Errorf("read Dispatch's answer to the reply: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusCreated, resp.StatusCode == http.StatusOK:
		var read struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(data, &read)
		id := strings.Trim(string(read.ID), `"`)
		if id == "" {
			id = "with no id in Dispatch's answer"
		}
		return ReplyPosted{ID: id, Replayed: resp.Header.Get(AnswerReplayedHeader) != ""}, false, nil
	case resp.StatusCode >= 500:
		return ReplyPosted{}, true, fmt.Errorf("Dispatch answered the reply %d: %s", resp.StatusCode, clipText(data))
	}
	return ReplyPosted{}, false, fmt.Errorf("Dispatch refused the reply %d: %s", resp.StatusCode, clipText(data))
}

func clipText(data []byte) string {
	const limit = 2 << 10
	text := strings.TrimSpace(string(data))
	if len(text) > limit {
		text = text[:limit] + "..."
	}
	return text
}
