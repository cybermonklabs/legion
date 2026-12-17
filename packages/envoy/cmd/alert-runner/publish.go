package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// The answers the runner records in events.alert_state's answer column. The first four are the
// listener's answer to a send: the role's live holder took it (published), no live session holds
// the role (no-live-holder), the role's holder is past its live window but not gone
// (holder-unresponsive), or anything else, a refusal, an outage or no answer at all
// (not-delivered). The runner sends each of the last three again. The other two are no send:
// a row of a tree-architect rule with no tree to route to (no-route), and every item of a shadow
// rule (shadow).
const (
	answerPublished          = "published"
	answerNoLiveHolder       = "no-live-holder"
	answerHolderUnresponsive = "holder-unresponsive"
	answerNotDelivered       = "not-delivered"
	answerNoRoute            = "no-route"
	answerShadow             = "shadow"
)

// ended reports whether answer ends its firing: the listener took the message, or no send was
// due. Any other answer is a send the runner makes again.
func ended(answer string) bool {
	if broken(brokenNoRetry) {
		return true
	}
	return answer == answerPublished || answer == answerNoRoute || answer == answerShadow
}

// sent is the listener's answer to one send: one of the four answers above, the session it stored
// a published message for, and, for one it did not deliver, what it or the request said.
type sent struct {
	answer string
	holder string
	reason string
}

// publisher sends one message to a role's topic (envoyPublisher), and is what the runner's tests
// stand in for.
type publisher interface {
	Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) sent
}

// publishTimeout bounds one send. The listener answers a role send within its delivery window
// (4 s), so this is the daemon's own bound on a notice's publish (notify.requestTimeout).
const publishTimeout = 10 * time.Second

// answerLimit bounds how much of the listener's answer the runner reads: a 200's names its holder,
// a refusal's its reason, and neither is near this.
const answerLimit = 64 << 10

// reasonLimit bounds how much of a refusal a reason carries.
const reasonLimit = 1 << 10

// envoyPublisher calls an Envoy listener's publish route.
type envoyPublisher struct {
	url       string
	tokenFile string
	client    *http.Client
}

func newEnvoyPublisher(baseURL, tokenFile string) *envoyPublisher {
	return &envoyPublisher{url: baseURL + "/v1/messages/publish", tokenFile: tokenFile, client: &http.Client{
		Timeout:       publishTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Publish posts message to topic as the daemon's notify.HTTPPublisher.Publish does: keep false,
// so the listener keeps nothing for a role no live session holds and answers 404, and handoff
// false, so it hands nothing to a stopped agent's daemon. The payload travels as a JSON document
// in a string (listenerwire.MessageBody.Payload).
func (p *envoyPublisher) Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) sent {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return sent{answer: answerNotDelivered, reason: "encode the payload: " + err.Error()}
	}
	payloadText := string(encoded)
	body, err := json.Marshal(listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Message: message, Payload: &payloadText, DedupeKey: dedupeKey, Handoff: new(false)},
		Topic:       topic,
		Keep:        new(false),
	})
	if err != nil {
		return sent{answer: answerNotDelivered, reason: "encode the request: " + err.Error()}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return sent{answer: answerNotDelivered, reason: "build the request: " + err.Error()}
	}
	request.Header.Set("Content-Type", "application/json")
	if p.tokenFile != "" {
		token, err := os.ReadFile(p.tokenFile)
		if err != nil {
			return sent{answer: answerNotDelivered, reason: "read the Envoy token: " + err.Error()}
		}
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	}
	response, err := p.client.Do(request)
	if err != nil {
		return sent{answer: answerNotDelivered, reason: "the listener gave no answer: " + err.Error()}
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, answerLimit))
	if err != nil && response.StatusCode != http.StatusOK {
		return sent{answer: answerNotDelivered, reason: fmt.Sprintf("the listener answered %s, and its answer could not be read: %v", response.Status, err)}
	}
	return readAnswer(response.StatusCode, response.Status, answer)
}

// readAnswer reads the listener's answer to a role send as notify's publishRefusal does: a 200 is
// a message stored for the role's live holder, a 404 naming a lapsed holder that is unresponsive
// is holder-unresponsive, a 404 naming one of the shared no-holder reasons is no-live-holder, and
// every other answer is not-delivered, with its status and the start of its body as the reason.
func readAnswer(code int, status string, body []byte) sent {
	switch code {
	case http.StatusOK:
		var published listenerwire.PublishResponse
		_ = json.Unmarshal(body, &published)
		return sent{answer: answerPublished, holder: published.Holder}
	case http.StatusNotFound:
		var refusal listenerwire.RoleRefusal
		if json.Unmarshal(body, &refusal) == nil {
			switch {
			case refusal.Reason == roleholder.HolderLapsed && refusal.HolderState == "unresponsive":
				return sent{answer: answerHolderUnresponsive, holder: refusal.Holder, reason: excerpt(status, body)}
			case roleholder.IsNoHolderReason(string(refusal.Reason)):
				return sent{answer: answerNoLiveHolder, reason: excerpt(status, body)}
			}
		}
	}
	return sent{answer: answerNotDelivered, reason: excerpt(status, body)}
}

// excerpt is an answer's status and the start of its body, for a reason.
func excerpt(status string, body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) > reasonLimit {
		text = strings.ToValidUTF8(text[:reasonLimit], "")
	}
	return strings.TrimSpace("the listener answered " + status + ": " + text)
}
