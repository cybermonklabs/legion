// Package answerreply posts the reply to a delivered message at its Dispatch origin, as the
// original recipient's answer to that delivery. The request carries answer_key, answer_recipient
// and answer_delivery, all derived from the delivery's reply grant (listenerwire.AnswerOrigin) and
// never from the reply's author, so Dispatch keeps one answer for each delivery however often the
// reply is sent. A Legion harness posts its message turns' replies through it, and Dispatch's tests
// hold it to the reply routes.
package answerreply

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// ReplayedHeader marks Dispatch's answer to a key it already holds: the first answer, not a new one.
const ReplayedHeader = "Dispatch-Answer-Replayed"

// Reply is one reply: Body, to Origin, as the original recipient's answer to Attempt of its
// delivery. Attempt is the listener frame's attempt, which the reply routes require; it is not
// part of the answer key, so a later attempt of the same delivery answers under the same key.
type Reply struct {
	Origin  listenerwire.AnswerOrigin
	Attempt int
	Body    string
}

// Posted is Dispatch's answer to a reply: the post's id, and whether Dispatch answered with the
// answer it already held under the same key.
type Posted struct {
	ID       string
	Replayed bool
}

// Body is the body of a keyed reply on either route. Target is a comment reply's only: the
// original recipient, whose comment thread the reply answers.
type Body struct {
	Attempt         int     `json:"attempt"`
	Body            string  `json:"body"`
	Target          *string `json:"target,omitempty"`
	AnswerKey       string  `json:"answer_key"`
	AnswerRecipient string  `json:"answer_recipient"`
	AnswerDelivery  string  `json:"answer_delivery"`
}

// Request is the route and the body of r. Every answer field comes from r's grant.
func Request(r Reply) (string, Body, error) {
	o := r.Origin
	if !o.Valid() {
		return "", Body{}, errors.New("answerreply: the reply grant is not valid")
	}
	if r.Attempt < 1 {
		return "", Body{}, fmt.Errorf("answerreply: the reply grant has no delivery attempt (%d)", r.Attempt)
	}
	body := Body{Attempt: r.Attempt, Body: r.Body, AnswerRecipient: o.Recipient, AnswerDelivery: o.Delivery}
	body.AnswerKey = o.Key()
	switch o.Route {
	case listenerwire.AnswerMessageReply:
		return "/api/v1/messages/" + url.PathEscape(o.Origin) + "/reply", body, nil
	case listenerwire.AnswerCommentReply:
		target := o.Recipient
		body.Target = &target
		return "/api/v1/comments/" + url.PathEscape(o.Origin) + "/reply", body, nil
	}
	return "", Body{}, fmt.Errorf("answerreply: the route %s is not a Dispatch reply", o.Route)
}

// Credential presents the original recipient's own Dispatch identity. Transport wraps base so that
// each request it sends carries the credential: a broker token with a fresh DPoP proof of that
// request, as the agents' other Dispatch clients send one.
type Credential interface {
	Transport(base http.RoundTripper) http.RoundTripper
}

// Client posts keyed replies to the Dispatch at BaseURL. HTTP's transport and timeout carry each
// try (nil: the default transport and 30 seconds); Tries bounds the tries of one post (0: 3).
type Client struct {
	BaseURL string
	HTTP    *http.Client
	Tries   int
}

// StatusError is Dispatch's answer to a post other than 201 or 200: its status and the start of
// its body, which names the refusal's code.
type StatusError struct {
	Status int
	Text   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("answerreply: Dispatch answered %d: %s", e.Status, e.Text)
}

// Post sends r through cred and answers the post that Dispatch holds for r's key. A try whose
// outcome is unknown, with no answer or a server error, is sent again with the same body and
// key, so Dispatch answers the first post rather than storing a second. A 4xx is final.
func (c Client) Post(ctx context.Context, cred Credential, r Reply) (Posted, error) {
	path, body, err := Request(r)
	if err != nil {
		return Posted{}, err
	}
	base, err := url.Parse(c.BaseURL)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" || base.User != nil ||
		base.RawQuery != "" || base.Fragment != "" {
		return Posted{}, fmt.Errorf("answerreply: the Dispatch URL %q is not a base URL", c.BaseURL)
	}
	if cred == nil {
		return Posted{}, errors.New("answerreply: no Dispatch credential")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Posted{}, err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	var transport http.RoundTripper
	if c.HTTP != nil {
		transport = c.HTTP.Transport
		client.Timeout = cmp.Or(c.HTTP.Timeout, client.Timeout)
		client.CheckRedirect = c.HTTP.CheckRedirect
	}
	client.Transport = cred.Transport(cmp.Or(transport, http.DefaultTransport))
	tries := cmp.Or(c.Tries, 3)
	target := strings.TrimSuffix(base.String(), "/") + path
	var last error
	for try := range max(tries, 1) {
		if try > 0 {
			select {
			case <-ctx.Done():
				return Posted{}, ctx.Err()
			case <-time.After(time.Duration(try) * 500 * time.Millisecond):
			}
		}
		posted, again, err := post(ctx, client, target, payload)
		if err == nil || !again {
			return posted, err
		}
		last = err
	}
	return Posted{}, fmt.Errorf("answerreply: after %d tries with the same answer key: %w", tries, last)
}

// post sends one try. again is whether its outcome is unknown, so the same key may go again.
func post(ctx context.Context, client *http.Client, target string, payload []byte) (Posted, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return Posted{}, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return Posted{}, ctx.Err() == nil, fmt.Errorf("answerreply: post the reply: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Posted{}, true, fmt.Errorf("answerreply: read Dispatch's answer: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusCreated, resp.StatusCode == http.StatusOK:
		var read struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(data, &read)
		return Posted{ID: strings.Trim(string(read.ID), `"`), Replayed: resp.Header.Get(ReplayedHeader) != ""}, false, nil
	}
	text := strings.TrimSpace(string(data))
	if len(text) > 2<<10 {
		text = text[:2<<10] + "..."
	}
	return Posted{}, resp.StatusCode >= 500, &StatusError{Status: resp.StatusCode, Text: text}
}
