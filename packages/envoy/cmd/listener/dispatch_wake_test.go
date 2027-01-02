package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRelayCarriesWake(t *testing.T) {
	t.Parallel()
	rig := newRoleRouteRig(t)
	key := rig.issueKey(t, "Relay wake flags")
	const liveRole = "relay-wake-live"
	keptRole := legionclaim.RoleToken("test", key, "reviewer")
	holder := rig.register(t, "ses_relay_wake_holder", "Wake recipient")
	rig.claim(t, holder.id, liveRole)

	checks := []struct{ text, route, want string }{
		{"wake from human on send", "send", "true"},
		{"quiet from agent on send", "send", "false"},
		{"wake from human on kept publish", "publish", "true"},
		{"quiet from agent on kept publish", "publish", "false"},
		{"old Dispatch send without a wake flag", "send", ""},
		{"old Dispatch publish without a wake flag", "publish", ""},
	}
	for _, row := range checks[:4] {
		role := liveRole
		if row.route == "publish" {
			role = keptRole
		}
		body := map[string]any{
			"body": row.text, "delivery": rigDeliveryMode,
			"mentions": []map[string]any{{"target": "role:" + role}},
		}
		path := "/api/v1/issues/" + key + "/comments"
		var response *httptest.ResponseRecorder
		if row.want == "false" {
			body["actor"] = map[string]any{"kind": "session", "id": "ses_relay_wake_author"}
			response = rig.asSession(t, http.MethodPost, path, body)
		} else {
			response = rig.asHuman(t, http.MethodPost, path, body)
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status %d: %s", row.text, response.Code, response.Body)
		}
		assertWakeMentionRoute(t, rig, decodeRigBody[rigComment](t, response).ID, row.route, holder.id)
	}

	// A legacy caller does not go through event classification: absence must survive both listener routes.
	client := dispatchenvoy.New(rig.url, dispatchenvoy.WithAccountTokenFile(accountTokenFile(t, rig.issuer.token(t, rigDispatchPrincipal))))
	if _, err := client.Send(t.Context(), dispatchenvoy.SendInput{
		TargetSession: holder.id, Message: checks[4].text, IdempotencyKey: id.New(),
	}); err != nil {
		t.Fatalf("send an unmarked message: %v", err)
	}
	published, err := client.PublishToRole(t.Context(), dispatchenvoy.RolePublishInput{
		Role: keptRole, Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: uuid.NewString()},
		Message: checks[5].text, IdempotencyKey: id.New(),
	})
	if err != nil || !published.Kept {
		t.Fatalf("keep an unmarked role message for its first holder: %+v, %v", published, err)
	}
	rig.claim(t, holder.id, keptRole)

	texts := make([]string, 0, len(checks))
	for _, row := range checks {
		texts = append(texts, row.text)
	}
	frames := rig.heard(t, holder, texts)
	receivedOnce(t, holder, "", frames, texts...)
	for _, row := range checks {
		got := frames[row.text]
		if len(got) != 1 {
			continue
		}
		frame := got[0]
		stored, err := rig.warm.client.JS().GetMsg(bus.Stream, frame.seq, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read listener storage at relay sequence %d: %v", frame.seq, err)
		}
		if rawJSONField(t, stored.Data, "event_id") != rawJSONField(t, frame.msg.Data, "event_id") {
			t.Fatalf("the stored and received envelopes of %q do not identify the same message", row.text)
		}
		if wake := rawJSONField(t, stored.Data, "wake"); wake != row.want {
			t.Errorf("%s: lost wake before listener storage for %q: got %q, want %q", row.route, row.text, wake, row.want)
		}
		if wake := rawJSONField(t, frame.msg.Data, "wake"); wake != row.want {
			t.Errorf("%s: received wake for %q = %q, want %q", row.route, row.text, wake, row.want)
		}
	}
}

func assertWakeMentionRoute(t *testing.T, rig *roleRouteRig, commentID, route, holder string) {
	t.Helper()
	attempts := testwait.Until(t, "the comment's real relay to settle", func() ([]rigDelivery, bool) {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/comments/"+commentID, nil)
		stored := decodeRigBody[struct {
			Comment rigComment `json:"comment"`
		}](t, read).Comment
		return stored.Deliveries, len(stored.Deliveries) == 1 && stored.Deliveries[0].State != "pending"
	})
	attempt := attempts[0]
	if attempt.Error != nil {
		t.Fatalf("%s relay attempt: %s", route, *attempt.Error)
	}
	if route == "publish" {
		if attempt.State != "queued" || attempt.SessionID != nil {
			t.Fatalf("publish: want a kept comment with no holder, got %+v", attempt)
		}
	} else if attempt.SessionID == nil || *attempt.SessionID != holder {
		t.Fatalf("send: want a direct delivery to %s, got %+v", holder, attempt)
	}
}
