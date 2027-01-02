package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

type repeatSender struct {
	name, session string
	handler       http.Handler
	request       func(path, body string) *http.Request
}

func (r *cipherMailRig) tokenSender(t *testing.T, name, sessionID, token string) repeatSender {
	t.Helper()
	return repeatSender{name, sessionID, r.handler, func(path, body string) *http.Request {
		t.Helper()
		return brokerTokenRequest(t, r.caller, http.MethodPost, path, token, body)
	}}
}

func (r *cipherMailRig) sharedKeySender(name, sessionID string) repeatSender {
	return repeatSender{name, sessionID, r.shared, func(path, body string) *http.Request {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+privShared)
		return request
	}}
}

func (s repeatSender) send(t *testing.T, path string, place map[string]any, key, words string, reads bool) (listenerwire.PublishResponse, string) {
	t.Helper()
	body := map[string]any{"source_session": s.session, "message": words, "idempotency_key": key}
	for field, value := range place {
		body[field] = value
	}
	request := s.request(path, marshalled(t, body))
	if reads {
		request = readingKeyTaken(request)
	}
	recorder := httptest.NewRecorder()
	s.handler.ServeHTTP(recorder, request)
	requireStatus(t, recorder, http.StatusOK, s.name+"'s message")
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body, err)
	}
	return answer, recorder.Body.String()
}

func TestASenderThatNeverRegisteredLearnsThatItsRepeatIsStored(t *testing.T) {
	t.Parallel()
	r := newLostProjectRig(t)
	const target, role = "ses_mail_repeat_target", "mail-repeat-public"
	targetToken := r.mintOutsider(t, target, "INFRA")
	r.register(t, target, targetToken)
	requireStatus(t, r.claimAs(t, targetToken, target, role), http.StatusOK, "the target's claim of a public role")
	const tokened, shared, other = "ses_mail_repeat_tokened", "ses_mail_repeat_shared", "ses_mail_repeat_other"
	another := r.tokenSender(t, "another session", other, r.mintPerson(t, mailPerson, other, "PRIV"))
	for _, sender := range []repeatSender{
		r.tokenSender(t, "a token for one of two private projects", tokened, r.mintPerson(t, mailPerson, tokened, "PRIV")),
		r.sharedKeySender("the shared key", shared),
	} {
		for _, route := range []struct {
			name, path string
			place      map[string]any
		}{
			{"a public topic", publishRoute, map[string]any{"topic": "notifications.team.mail-repeat"}},
			{"a session", sendRoute, map[string]any{"target_session": target}},
			{"a role", publishRoute, map[string]any{"topic": contracts.RoleTopicPrefix + role}},
		} {
			for _, reads := range []bool{true, false} {
				client := "a client that reads the key-taken answer"
				if !reads {
					client = "a client that does not read the key-taken answer"
				}
				t.Run(sender.name+" to "+route.name+", "+client, func(t *testing.T) {
					key, words := uuid.NewString(), "the sender's first words"
					first, raw := sender.send(t, route.path, route.place, key, words, reads)
					if first.Duplicate || first.EventID == "" {
						t.Fatalf("the first message answers %s, want a new one", raw)
					}
					again, raw := sender.send(t, route.path, route.place, key, words, reads)
					if !again.Duplicate || again.EventID != first.EventID || again.IssuedAt != first.IssuedAt || again.PayloadSummary != words || again.SourceSession != sender.session {
						t.Errorf("the repeat answers %s, want the first message, %s, with its words and duplicate", raw, first.EventID)
					}
					const changed = "the sender's other words"
					differs, raw := sender.send(t, route.path, route.place, key, changed, reads)
					if !differs.Duplicate || strings.Contains(raw, words) || (differs.EventID == first.EventID) != reads || (differs.PayloadSummary == "") != reads {
						t.Errorf("the key with other words answers %s, want no word delivered under %s", raw, first.EventID)
					}
					taken, raw := another.send(t, route.path, route.place, key, words, true)
					if !taken.Duplicate || taken.EventID != first.EventID || taken.PayloadSummary != "" || taken.SourceSession != "" {
						t.Errorf("another session's message under the key answers %s, want the key taken alone", raw)
					}
				})
			}
		}
	}
}

func TestARepeatInASendersNameThroughAPublicRoleShowsNoMessageToItsPrivateRole(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const holder, public, member = "ses_mail_repeat_holder", "mail-repeat-held", "ses_mail_repeat_member"
	r.registerSender(t, holder, r.mint(t, holder, true), privRole, public)
	token := r.mintPerson(t, mailPerson, member, "INFRA", "PRIV")
	r.registerSender(t, member, token)
	place := func(role string) map[string]any { return map[string]any{"topic": contracts.RoleTopicPrefix + role} }
	const words = "for PRIV's role"
	itself := r.tokenSender(t, "the sender itself", member, token)
	for _, sender := range []repeatSender{
		r.sharedKeySender("the shared key in the sender's name", member),
		r.tokenSender(t, "a token of INFRA in the sender's name", member, r.mintOutsider(t, member, "INFRA")),
		itself,
	} {
		for _, reads := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, reads the key-taken answer %t", sender.name, reads), func(t *testing.T) {
				key := uuid.NewString()
				first, _ := itself.send(t, publishRoute, place(privRole), key, words, true)
				answer, raw := sender.send(t, publishRoute, place(public), key, "for the public role", reads)
				if !answer.Duplicate {
					t.Fatalf("UNKNOWN: the message to the public role answers %s, not the key that %s took, so the case tests nothing", raw, first.EventID)
				}
				if strings.Contains(raw, privRole) || strings.Contains(raw, words) {
					t.Errorf("the message to the public role answers %s, want no word of the message to the private role in it", raw)
				}
			})
		}
	}
	t.Run("control: the sender itself repeating the same words to the private role gets its stored copy", func(t *testing.T) {
		key := uuid.NewString()
		first, _ := itself.send(t, publishRoute, place(privRole), key, words, true)
		again, raw := itself.send(t, publishRoute, place(privRole), key, words, true)
		if !again.Duplicate || again.EventID != first.EventID || again.PayloadSummary != words || !strings.Contains(raw, privRole) {
			t.Errorf("the repeat to the private role answers %s, want the stored copy %s with its words and duplicate", raw, first.EventID)
		}
	})
}

func TestAKeyTakenByAMessageToAPrivateRoleNamesNoPrivateRole(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const holder, public, member, outsider = "ses_mail_repeat_holder", "mail-repeat-held", "ses_mail_repeat_member", "ses_mail_repeat_outsider"
	r.registerSender(t, holder, r.mint(t, holder, true), privRole, public)
	place := func(role string) map[string]any { return map[string]any{"topic": contracts.RoleTopicPrefix + role} }
	const key = "mail-repeat-role"
	first, _ := r.tokenSender(t, "PRIV's member", member, r.mint(t, member, true)).send(t, publishRoute, place(privRole), key, "for PRIV's role", true)
	answer, raw := r.tokenSender(t, "a caller of INFRA", outsider, r.mintOutsider(t, outsider, "INFRA")).send(t, publishRoute, place(public), key, "for the public role", true)
	if !answer.Duplicate || answer.EventID != first.EventID {
		t.Fatalf("UNKNOWN: the message to the public role answers %s, not the key that %s took, so the case tests nothing", raw, first.EventID)
	}
	if strings.Contains(raw, privRole) || answer.Topic != contracts.RoleTopicPrefix+public {
		t.Errorf("the message to the public role answers %s, want the public role's topic and no name of the private role", raw)
	}
}
