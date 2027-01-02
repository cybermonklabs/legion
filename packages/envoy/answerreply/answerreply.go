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
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// ReplayedHeader marks Dispatch's answer to a key it already holds: the first answer, not a new one.
// Its value is the structured-field true, Replayed.
const (
	ReplayedHeader = "Dispatch-Answer-Replayed"
	Replayed       = "?1"
)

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

// Request is the route and the body of r. Every answer field comes from r's grant, and the origin
// is one path segment of letters, digits, '.', '_', ':' and '-', never "." or "..".
func Request(r Reply) (string, Body, error) {
	o := r.Origin
	if !o.Valid() {
		return "", Body{}, errors.New("answerreply: the reply grant is not valid")
	}
	if r.Attempt < 1 {
		return "", Body{}, fmt.Errorf("answerreply: the reply grant has no delivery attempt (%d)", r.Attempt)
	}
	if !segment(o.Origin) {
		return "", Body{}, fmt.Errorf("answerreply: the origin %q is not one path segment", o.Origin)
	}
	body := Body{Attempt: r.Attempt, Body: r.Body, AnswerRecipient: o.Recipient, AnswerDelivery: o.Delivery}
	body.AnswerKey = o.Key()
	switch o.Route {
	case listenerwire.AnswerMessageReply:
		return "/api/v1/messages/" + o.Origin + "/reply", body, nil
	case listenerwire.AnswerCommentReply:
		target := o.Recipient
		body.Target = &target
		return "/api/v1/comments/" + o.Origin + "/reply", body, nil
	}
	return "", Body{}, fmt.Errorf("answerreply: the route %s is not a Dispatch reply", o.Route)
}

func segment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', strings.ContainsRune("._:-", r):
		default:
			return false
		}
	}
	return true
}

// Credential presents the original recipient's own Dispatch identity. Transport wraps base so that
// each request it sends carries the credential: a broker token with a fresh DPoP proof of that
// request, as the agents' other Dispatch clients send one.
type Credential interface {
	Transport(base http.RoundTripper) http.RoundTripper
}

// Client posts keyed replies to the Dispatch at BaseURL: an https URL, or http to a loopback host,
// or http to any host when PlainHTTP is set, for a test rig whose Dispatch has no TLS. HTTP's
// transport and timeout carry each try (nil: the default transport and 30 seconds); its redirect
// policy is never used, since a reply follows no redirect. Tries bounds the tries of one post
// (0: 3).
type Client struct {
	BaseURL   string
	HTTP      *http.Client
	Tries     int
	PlainHTTP bool
}

// StatusError is Dispatch's answer to a post other than 201 or 200: its status and the start of
// its body, which names the refusal's code. A 4xx, and a redirect, is final: the reply was not
// posted and the same post is refused again.
type StatusError struct {
	Status int
	Text   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("answerreply: Dispatch answered %d: %s", e.Status, e.Text)
}

// Final reports whether Dispatch refused the post for good, so sending it again is no use.
func (e *StatusError) Final() bool { return e.Status < 500 }

// Post sends r through cred and answers the post that Dispatch holds for r's key. A try whose
// outcome is unknown, with no answer or a server error, is sent again with the same body and
// key, so Dispatch answers the first post rather than storing a second. A 4xx is final, and so is
// a redirect, which is not followed: the credential goes to BaseURL's host only.
func (c Client) Post(ctx context.Context, cred Credential, r Reply) (Posted, error) {
	path, body, err := Request(r)
	if err != nil {
		return Posted{}, err
	}
	base, err := c.baseURL()
	if err != nil {
		return Posted{}, err
	}
	if cred == nil {
		return Posted{}, errors.New("answerreply: no Dispatch credential")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Posted{}, err
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	var transport http.RoundTripper
	if c.HTTP != nil {
		transport = c.HTTP.Transport
		client.Timeout = cmp.Or(c.HTTP.Timeout, client.Timeout)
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

// Check reports whether c's BaseURL is one that Post sends to.
func (c Client) Check() error {
	_, err := c.baseURL()
	return err
}

func (c Client) baseURL() (*url.URL, error) {
	base, err := url.Parse(c.BaseURL)
	if err != nil || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, fmt.Errorf("answerreply: the Dispatch URL %q is not a base URL", c.BaseURL)
	}
	switch host := base.Hostname(); {
	case base.Scheme == "https":
	case base.Scheme == "http" && (c.PlainHTTP || host == "localhost" || net.ParseIP(host).IsLoopback()):
	default:
		return nil, fmt.Errorf("answerreply: the Dispatch URL %q is neither https nor http to a loopback host", c.BaseURL)
	}
	return base, nil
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
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		text := strings.TrimSpace(string(data))
		if len(text) > 2<<10 {
			text = text[:2<<10] + "..."
		}
		return Posted{}, resp.StatusCode >= 500, &StatusError{Status: resp.StatusCode, Text: text}
	}
	replayed := resp.Header.Get(ReplayedHeader)
	if resp.StatusCode == http.StatusOK && replayed != Replayed {
		return Posted{}, false, fmt.Errorf("answerreply: Dispatch answered 200 with %s %q, not %q", ReplayedHeader, replayed, Replayed)
	}
	var read struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(data, &read); err != nil {
		return Posted{}, false, fmt.Errorf("answerreply: Dispatch's %d answer is no JSON object: %w", resp.StatusCode, err)
	}
	id := strings.Trim(string(read.ID), `"`)
	if id == "" || id == "null" {
		return Posted{}, false, fmt.Errorf("answerreply: Dispatch's %d answer names no post id", resp.StatusCode)
	}
	return Posted{ID: id, Replayed: resp.StatusCode == http.StatusOK}, false, nil
}
