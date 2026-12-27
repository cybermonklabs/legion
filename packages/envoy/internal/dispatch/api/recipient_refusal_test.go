package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *messageRecipientRig) requireUnreadRefusal(t *testing.T, session string, write func() *httptest.ResponseRecorder) {
	t.Helper()
	before := rig.logs.Len()
	rig.accessDown.Store(true)
	defer rig.accessDown.Store(false)
	answer := write()
	if answer.Code != http.StatusServiceUnavailable || gateRefusalOf(answer).Code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("a write whose recipient's registration was not read: %d %s, want 503 ENVOY_UNAVAILABLE", answer.Code, answer.Body.String())
	}
	for _, private := range []string{session, rig.listenerHost, "/v1/registry"} {
		if strings.Contains(answer.Body.String(), private) {
			t.Errorf("the refusal names %q: %s", private, answer.Body.String())
		}
	}
	for line := range strings.Lines(rig.logs.String()[before:]) {
		if strings.Contains(line, session) && strings.Contains(line, rig.listenerHost) {
			return
		}
	}
	t.Errorf("no log line names both %s and the listener's reason:\n%s", session, rig.logs.String()[before:])
}

func TestAReplyToNoMessageIsRefusedBeforeItsRecipientIsRead(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	path := "/api/v2/issues/" + rig.issue + "/messages"
	reply := func(login, target, parent string) *httptest.ResponseRecorder {
		body := messageTo(target)
		body["in_reply_to"] = parent
		return rig.person(login).send(t, http.MethodPost, path, body)
	}
	rig.accessDown.Store(true)
	var first string
	for _, target := range []string{
		"role:" + recipientVacantRole, "role:" + recipientVaultRole, "session:" + recipientMissing, "session:" + recipientInVault,
	} {
		for _, login := range []string{recipientOutside, recipientInsider} {
			answer := reply(login, target, uuid.NewString())
			if answer.Code != http.StatusBadRequest || gateRefusalOf(answer).Code != "MESSAGE_INPUT" {
				t.Errorf("%s's reply to no message, for %s: %d %s, want 400 MESSAGE_INPUT", login, target, answer.Code, answer.Body.String())
			}
			if first == "" {
				first = answer.Body.String()
			} else if answer.Body.String() != first {
				t.Errorf("%s's reply to no message, for %s, answers %s, not %s", login, target, answer.Body.String(), first)
			}
		}
	}
	rig.accessDown.Store(false)
	parent := requireCreatedMessage(t, rig.person(recipientInsider).send(t, http.MethodPost, path, map[string]any{"body": "Which build?"}))
	answered := requireCreatedMessage(t, reply(recipientInsider, "role:"+recipientVaultRole, parent.ID))
	if answered.InReplyTo == nil || *answered.InReplyTo != parent.ID || len(answered.Deliveries) != 1 {
		t.Errorf("a valid reply for a role whose holder its writer sees is %+v, want it under %s with one attempt", answered, parent.ID)
	}
}

func TestARoleThatAHiddenSessionHoldsIsJudgedVacant(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	send := func(login, role string) *httptest.ResponseRecorder {
		return rig.person(login).send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/messages", messageTo("role:"+role))
	}
	rig.accessDown.Store(true)
	outsider := func(role string) string {
		answer := send(recipientOutside, role)
		if answer.Code != http.StatusCreated {
			t.Fatalf("a message to the role %s from a person who does not see its holder: %d %s, want 201", role, answer.Code, answer.Body.String())
		}
		return withoutGenerated(answer.Body.String(), role)
	}
	if held, vacant := outsider(recipientVaultRole), outsider(recipientVacantRole); held != vacant {
		t.Errorf("the answer tells a role with a hidden holder from a vacant one:\nheld:   %s\nvacant: %s", held, vacant)
	}
	if reads := rig.accessReads.Load(); reads != 0 {
		t.Errorf("the writes read the hidden holder's registration %d times, want none", reads)
	}
	rig.accessDown.Store(false)

	rig.requireUnreadRefusal(t, recipientInVault, func() *httptest.ResponseRecorder { return send(recipientInsider, recipientVaultRole) })
	if answer := send(recipientInsider, recipientVaultRole); answer.Code != http.StatusCreated {
		t.Errorf("a message to the role from a person who sees its holder: %d %s, want 201", answer.Code, answer.Body.String())
	}
}

func TestAnUnreadRegistrationIsNamedInTheLogAlone(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	writer := rig.person(recipientOutside)
	issue, target := "/api/v2/issues/"+rig.issue, "session:"+recipientInOpen
	mention := map[string]any{"body": "Please review.", "mentions": []map[string]string{{"target": target}}}
	message := requireCreatedMessage(t, writer.send(t, http.MethodPost, issue+"/messages", messageTo(target)))
	mentioned := writer.send(t, http.MethodPost, issue+"/comments", mention)
	if mentioned.Code != http.StatusCreated {
		t.Fatalf("mention %s: %d %s", target, mentioned.Code, mentioned.Body.String())
	}
	comment := decodeBody[model.Comment](t, mentioned)
	for _, write := range []struct {
		name, path string
		body       map[string]any
	}{
		{"message", issue + "/messages", messageTo(target)},
		{"direct message", "/api/v2/agents/" + recipientInOpen + "/messages", directMessage()},
		{"comment", issue + "/comments", mention},
		{"message retry", "/api/v2/messages/" + message.ID + "/deliveries", map[string]any{"delivery": "btw"}},
		{"comment retry", "/api/v2/comments/" + comment.ID + "/deliveries", map[string]any{"delivery": "btw", "target": target}},
	} {
		t.Run(write.name, func(t *testing.T) {
			send := func() *httptest.ResponseRecorder { return writer.send(t, http.MethodPost, write.path, write.body) }
			rig.requireUnreadRefusal(t, recipientInOpen, send)
			if answer := send(); answer.Code != http.StatusCreated {
				t.Errorf("the write with the registration read: %d %s, want 201", answer.Code, answer.Body.String())
			}
		})
	}
}
