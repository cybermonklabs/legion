package main

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// TestAKeyedRepeatIsTheSendersOwnOnlyForTheSameMessage runs rows A34 and A47 of cases13-A on the
// listener: a repeat under a held key gets the stored copy back, with duplicate, only when the same
// sender, with a session or with none, repeats the same message, and every other repeat by a
// client that reads the key-taken answer learns that the key is taken. The stream keeps the one
// copy in each row.
func TestAKeyedRepeatIsTheSendersOwnOnlyForTheSameMessage(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	const alice = "ses_own_repeat_alice"
	type sender struct{ session, token string }
	send := func(t *testing.T, path string, fields map[string]any, key string, from sender, words string) heldAnswer {
		t.Helper()
		body := map[string]any{"message": words, "idempotency_key": key}
		for field, value := range fields {
			body[field] = value
		}
		if from.session != "" {
			body["source_session"] = from.session
		}
		request := readingKeyTaken(postJSON(path, messageJSON(t, body, nil)))
		if from.token != "" {
			request = request.WithContext(withBrokerCaller(request.Context(), ciphertoken.Caller{Session: from.token}))
		}
		return held(t, serveLimited(t, rig.mux, rig.harness.logs.String, request))
	}
	for _, row := range []struct {
		name          string
		first, repeat sender
		other         bool
		own           bool
	}{
		{"A34c: no session, the same message", sender{}, sender{}, false, true},
		{"A34a: no session, other words", sender{}, sender{}, true, false},
		{"A34b: a copy stored with no session, the same message from a caller with session A", sender{}, sender{session: alice}, false, false},
		{"A47: A with a token that proves A, other words", sender{alice, alice}, sender{alice, alice}, true, false},
		{"A47 control: A with a token that proves A, the same message", sender{alice, alice}, sender{alice, alice}, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			topic := "notifications.team.own-repeat-" + id.New()
			target := "ses_own_repeat_target_" + id.New()
			rig.live(t, target, nil)
			for _, r := range []struct {
				name, path string
				fields     map[string]any
				subject    string
			}{
				{"topic publish", "/v1/messages/publish", map[string]any{"topic": topic}, topic},
				{"send", "/v1/messages/send", map[string]any{"target_session": target}, contracts.LegacyAgentSubject(target)},
			} {
				t.Run(r.name, func(t *testing.T) {
					key, words := uuid.NewString(), "the first words "+id.New()
					send(t, r.path, r.fields, key, row.first, words).requireStatus(t, "the first "+r.name, http.StatusOK)
					kept := heldCopy(t, rig.harness.client, r.subject)
					again := words
					if row.other {
						again = "other words " + id.New()
					}
					answer := send(t, r.path, r.fields, key, row.repeat, again)
					what := "the repeat of the first " + r.name
					if row.own {
						answer.requireHeld(t, what, kept, true)
					} else {
						answer.requireKeyTaken(t, what, http.StatusOK, kept, words)
					}
					heldCopy(t, rig.harness.client, r.subject)
				})
			}
		})
	}
}
