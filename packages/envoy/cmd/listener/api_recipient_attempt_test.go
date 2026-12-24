package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/testnatsinprocess"
)

func TestDirectSendStoresItsRecipientAttemptWithoutChangingTheBody(t *testing.T) {
	t.Parallel()
	const (
		target  = "ses_attempt_recipient"
		subject = "notifications.agent." + target
		attempt = "00000000-0000-4000-8000-000000000013"
		payload = `{"recipient_attempt":"ordinary payload is opaque"}`
	)
	_, uri := testnatsinprocess.Start(t)
	client := setupPublishTestClientOn(t, uri)
	registry, sessions := setupSessionsTestOn(t, uri, nil, []string{target})
	logger := logging.New("test")
	handler := apiAuth(listenerAPIAuth{token: "legacy-fixture", logger: logger}, sendHandler(&listenerDeps{
		client: client, registry: registry, sessions: sessions,
	}, logger))
	send := func(sender, key, fields, authorization string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"source":"agent","source_session":%q,"target_session":%q,"connected_only":true,"idempotency_key":%q,"message":"turn body","payload":%q%s}`,
			sender, target, key, payload, fields)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authorization)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, req)
		return answer
	}
	last := func(t *testing.T, key, sender string) map[string]json.RawMessage {
		t.Helper()
		stored, err := client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the stored frame on %s: %v", subject, err)
		}
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(stored.Data, &wire); err != nil {
			t.Fatal(err)
		}
		if string(wire["dedupe_key"]) != `"agent.`+target+`.`+key+`"` || string(wire["source_session"]) != `"`+sender+`"` ||
			string(wire["payload_summary"]) != `"turn body"` || string(wire["payload"]) != `"{\"recipient_attempt\":\"ordinary payload is opaque\"}"` {
			t.Fatalf("stored frame changed the sender, key or body: %s", stored.Data)
		}
		return wire
	}
	const bearer = "Bearer legacy-fixture"
	t.Run("addressed", func(t *testing.T) {
		answer := send("legion-daemon:TEST", "renamed.retry.key", `,"recipient_attempt":"`+attempt+`"`, bearer)
		if answer.Code != http.StatusOK {
			t.Fatalf("addressed send returned %d: %s", answer.Code, answer.Body)
		}
		if wire := last(t, "renamed.retry.key", "legion-daemon:TEST"); string(wire["recipient_attempt"]) != `"`+attempt+`"` {
			t.Fatalf("stored recipient_attempt = %s, want %q", wire["recipient_attempt"], attempt)
		}
	})
	t.Run("ordinary peer", func(t *testing.T) {
		key := "engine-wait:" + attempt + ":old-key-is-ordinary"
		answer := send("ses_peer", key, "", bearer)
		if answer.Code != http.StatusOK {
			t.Fatalf("ordinary send returned %d: %s", answer.Code, answer.Body)
		}
		if _, present := last(t, key, "ses_peer")["recipient_attempt"]; present {
			t.Fatal("the listener mistook the peer's body or retry key for a recipient attempt")
		}
	})
	for _, row := range []struct{ name, value string }{
		{"empty", `""`}, {"null", "null"}, {"object", `{"id":"` + attempt + `"}`}, {"invalid ID", `"bad-id"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := send("legion-daemon:TEST", row.name, `,"recipient_attempt":`+row.value, bearer)
			if answer.Code != http.StatusBadRequest {
				t.Fatalf("malformed recipient_attempt returned %d, want 400: %s", answer.Code, answer.Body)
			}
		})
	}
	t.Run("sender name is not a credential", func(t *testing.T) {
		answer := send("legion-daemon:TEST", "unsigned", `,"recipient_attempt":"`+attempt+`"`, "")
		if answer.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated send returned %d, want 401: %s", answer.Code, answer.Body)
		}
	})
	info, err := client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatal(err)
	}
	if got := info.State.Subjects[subject]; got != 2 {
		t.Fatalf("stored %d frames on %s, want only the addressed and ordinary sends", got, subject)
	}
}
