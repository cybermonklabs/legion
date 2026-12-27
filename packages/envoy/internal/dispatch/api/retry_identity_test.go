package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sentDelivery struct {
	key, eventType string
	delivery       contracts.DispatchCommentDelivery
}

func sentDeliveriesOf(t *testing.T, listened *listenerLog, post, target string) []sentDelivery {
	t.Helper()
	var sent []sentDelivery
	for _, request := range listened.since(0) {
		if request.method != http.MethodPost || request.path != "/v1/messages/send" {
			continue
		}
		var frame struct {
			Event struct {
				Type string `json:"type"`
			} `json:"event"`
			Delivery contracts.DispatchCommentDelivery `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(request.payload), &frame); err != nil {
			t.Fatalf("decode the frame of %s: %v", request, err)
		}
		if frame.Delivery.CommentID == post && frame.Delivery.Target == target {
			sent = append(sent, sentDelivery{key: request.idempotencyKey, eventType: frame.Event.Type, delivery: frame.Delivery})
		}
	}
	return sent
}

type retryIdentityRig struct{ *intentRig }

func (rig retryIdentityRig) sends(t *testing.T, post, target string, want int) sentDelivery {
	t.Helper()
	awaitIntentsSettled(t, rig.database, post)
	sent := sentDeliveriesOf(t, rig.listened, post, target)
	if len(sent) != want {
		t.Fatalf("the listener took %d sends of %s to %s, want %d: %+v", len(sent), post, target, want, sent)
	}
	return sent[want-1]
}

func (rig retryIdentityRig) retry(t *testing.T, collection, post, target, mode, session string) {
	t.Helper()
	input := map[string]any{"delivery": mode}
	if collection == "comments" {
		input["target"] = target
	}
	path := "/api/v1/" + collection + "/" + post + "/deliveries"
	var response *httptest.ResponseRecorder
	if session == "" {
		response = dispatchRequest(t, rig.handler, http.MethodPost, path, input, "alice")
	} else {
		input["actor"] = map[string]any{"kind": "session", "id": session}
		response = bearerRequest(t, rig.handler, http.MethodPost, path, input)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("Retry %s to %s in %s: status=%d body=%s", post, target, mode, response.Code, response.Body.String())
	}
}

func (rig retryIdentityRig) eventKey(t *testing.T, post, eventType string) string {
	t.Helper()
	var id int64
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select id from events where type = $1 and payload->>'id' = $2 order by id desc limit 1
	`, eventType, post).Scan(&id); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, post, err)
	}
	return "dispatch-" + strconv.FormatInt(id, 10)
}

func (rig retryIdentityRig) edit(t *testing.T, post, body string) *time.Time {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+post, map[string]any{"body": body}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("edit %s: status=%d body=%s", post, response.Code, response.Body.String())
	}
	var edited *time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `select edited_at from comments where id = $1`, post).Scan(&edited); err != nil || edited == nil {
		t.Fatalf("read when %s was edited: %v, %v", post, edited, err)
	}
	return edited
}

func requireRetryIdentity(t *testing.T, what string, sent sentDelivery, eventKey, target, mode string, version *time.Time) {
	t.Helper()
	if sent.delivery.EventKey != eventKey || !sent.delivery.Retry || sent.delivery.Mode != mode {
		t.Errorf("%s: the send is %+v, want a Retry in %s with event_key %s", what, sent.delivery, mode, eventKey)
	}
	encoded, marked := strings.CutPrefix(sent.delivery.RetryKey, contracts.DispatchCommentRetryKeyPrefix)
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	var parts []any
	if err == nil {
		err = json.Unmarshal(raw, &parts)
	}
	if !marked || err != nil || len(parts) < 4 {
		t.Errorf("%s: retry_key %q holds %v (%v), want its event, target, mode and text version", what, sent.delivery.RetryKey, parts, err)
		return
	}
	if got, want := fmt.Sprint(parts[:4]), fmt.Sprint([]any{eventKey, target, mode, model.DeliveryTextVersion(version)}); got != want {
		t.Errorf("%s: retry_key names %s, want %s", what, got, want)
	}
}

func requireFirstSend(t *testing.T, what string, sent sentDelivery, eventKey string) {
	t.Helper()
	if sent.delivery.EventKey != eventKey || sent.delivery.Retry || sent.delivery.RetryKey != "" || sent.delivery.RetryNumber != nil {
		t.Errorf("%s: the send is %+v, want event_key %s and no mark of a Retry", what, sent.delivery, eventKey)
	}
}

func TestAReleaseOneRetryNamesItsEventModeAndText(t *testing.T) {
	t.Parallel()
	const first, added = "session:s-first", "session:s-added"
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-first": {title: "first", capabilities: []string{"btw", "aside", "steer"}},
		"s-added": {title: "added", capabilities: []string{"btw", "aside", "steer"}},
	}, nil)
	rig := retryIdentityRig{newIntentRig(t, "RTRY", listener, nil, testServerOptions{})}

	t.Run("a comment", func(t *testing.T) {
		post := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
			"body": "Which region first?", "mentions": []map[string]any{{"target": first}}, "delivery": "btw",
		})).ID
		created := rig.eventKey(t, post, "comment.created")
		opened := rig.sends(t, post, first, 1)
		requireFirstSend(t, "the first send", opened, created)

		rig.retry(t, "comments", post, first, "steer", "")
		steered := rig.sends(t, post, first, 2)
		requireRetryIdentity(t, "a Retry in another mode", steered, created, first, "steer", nil)
		if want := model.CommentMentionIdempotencyKey(post, first, "btw"); opened.key != want || steered.key != want {
			t.Errorf("the sends went under %q and %q, want the mention's key %q", opened.key, steered.key, want)
		}

		edited := rig.edit(t, post, "Which region first, and why?")
		rig.retry(t, "comments", post, first, "steer", "")
		requireRetryIdentity(t, "a Retry after an edit", rig.sends(t, post, first, 3), created, first, "steer", edited)

		edited = rig.edit(t, post, "Which region first, and why? [added](dispatch://agent/s-added) knows.")
		addedBy := rig.eventKey(t, post, "comment.edited")
		requireFirstSend(t, "the first send to a mention an edit added", rig.sends(t, post, added, 1), addedBy)
		rig.retry(t, "comments", post, added, "aside", "")
		requireRetryIdentity(t, "a Retry to a mention an edit added", rig.sends(t, post, added, 2), addedBy, added, "aside", edited)
	})

	t.Run("a message route's post", func(t *testing.T) {
		for _, asker := range []string{"", "s-first"} {
			post := rig.issueMessage(t, "Ship it once it is green.", first)
			created := rig.eventKey(t, post, "comment.created")
			opened := rig.sends(t, post, first, 1)
			requireFirstSend(t, "the first send", opened, created)
			rig.retry(t, "messages", post, first, "aside", asker)
			again := rig.sends(t, post, first, 2)
			requireRetryIdentity(t, fmt.Sprintf("a Retry that session %q asks for", asker), again, created, first, "aside", nil)
		}
	})
}

func TestAMessageRouteWritesTheMessageForm(t *testing.T) {
	t.Parallel()
	const target = "session:s-form"
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-form": {title: "form", capabilities: []string{"btw", "aside", "steer"}},
	}, nil)
	rig := retryIdentityRig{newIntentRig(t, "FORM", listener, nil, testServerOptions{})}
	for _, route := range []struct{ name, path string }{
		{"the issue message route", "/api/v1/issues/" + rig.issue + "/messages"},
		{"the agent message route", "/api/v1/agents/s-form/messages"},
	} {
		t.Run(route.name, func(t *testing.T) {
			input := map[string]any{"body": "Ship it once it is green.", "delivery": "steer"}
			if strings.Contains(route.path, "/issues/") {
				input["target"] = target
			}
			response := dispatchRequest(t, rig.handler, http.MethodPost, route.path, input, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("write a post through %s: status=%d body=%s", route.name, response.Code, response.Body.String())
			}
			post := decodeBody[model.Message](t, response).ID
			var form *string
			if err := rig.database.Pool.QueryRow(context.Background(), `select send_key_form from comments where id = $1`, post).Scan(&form); err != nil {
				t.Fatalf("read the key form of %s: %v", post, err)
			}
			if form == nil || *form != model.SendKeyFormMessage {
				t.Errorf("%s stored the key form %v, want %s", route.name, form, model.SendKeyFormMessage)
			}
			opened := rig.sends(t, post, target, 1)
			rig.retry(t, "messages", post, target, "aside", "")
			again := rig.sends(t, post, target, 2)
			if opened.key != model.MessageIdempotencyKey(post, "steer") || again.key != model.MessageIdempotencyKey(post, "aside") {
				t.Errorf("the sends went under %q and %q, want one key for each mode", opened.key, again.key)
			}
		})
	}
}
