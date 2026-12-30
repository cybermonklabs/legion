package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	const holder, public, member, outsider = "ses_mail_repeat_holder", "mail-repeat-held", "ses_mail_repeat_member", "ses_mail_repeat_outsider"
	r.registerSender(t, holder, r.mint(t, holder, true), privRole, public, publicLegionRole)
	token := r.mintPerson(t, mailPerson, member, "INFRA", "PRIV")
	r.registerSender(t, member, token)
	_, edge := r.edgeBeside(t)
	itself := r.tokenSender(t, "the sender itself", member, token)
	atEdge := itself
	atEdge.name, atEdge.handler = "the sender itself at an edge listener", edge
	lost := atEdge
	lost.name = "the sender itself at an edge listener, after its person lost the project"
	publicTopic, edgeTopic := contracts.RoleTopicPrefix+public, contracts.RoleSubject("INFRA", publicLegionRole)
	const words, others = "for PRIV's role", "for the public role"
	type repeat struct {
		sender repeatSender
		topic  string
		before func()
		shown  bool
		reads  bool
		key    string
		first  listenerwire.PublishResponse
	}
	var repeats []repeat
	for _, row := range []repeat{
		{sender: r.sharedKeySender("the shared key in the sender's name", member), topic: publicTopic},
		{sender: r.tokenSender(t, "a token of INFRA in the sender's name", member, r.mintOutsider(t, member, "INFRA")), topic: publicTopic},
		{sender: r.tokenSender(t, "another session with a token of INFRA", outsider, r.mintOutsider(t, outsider, "INFRA")), topic: publicTopic},
		{sender: itself, topic: publicTopic, shown: true},
		{sender: atEdge, topic: edgeTopic, shown: true},
		{sender: lost, topic: edgeTopic, before: sync.OnceFunc(func() { r.loseProject(t) })},
	} {
		for _, row.reads = range []bool{true, false} {
			row.key = uuid.NewString()
			row.first, _ = itself.send(t, publishRoute, map[string]any{"topic": contracts.RoleTopicPrefix + privRole}, row.key, words, true)
			repeats = append(repeats, row)
		}
	}
	t.Run("the sender itself at an edge listener, to an agent", func(t *testing.T) {
		key, place := uuid.NewString(), map[string]any{"target_session": holder}
		first, _ := atEdge.send(t, sendRoute, place, key, words, true)
		if again, raw := atEdge.send(t, sendRoute, place, key, others, true); !again.Duplicate || again.EventID != first.EventID || again.PayloadSummary != words {
			t.Errorf("the key with other words answers %s, want the sender's first message, %s", raw, first.EventID)
		}
	})
	for _, row := range repeats {
		t.Run(fmt.Sprintf("%s, reads the key-taken answer %t", row.sender.name, row.reads), func(t *testing.T) {
			if row.before != nil {
				row.before()
			}
			answer, raw := row.sender.send(t, publishRoute, map[string]any{"topic": row.topic}, row.key, others, row.reads)
			if !answer.Duplicate {
				t.Fatalf("UNKNOWN: the message to the public role answers %s, not the key that %s took, so the case tests nothing", raw, row.first.EventID)
			}
			if row.shown {
				if answer.EventID != row.first.EventID || answer.PayloadSummary != words || !strings.Contains(answer.Topic, privRole) {
					t.Errorf("the message to the public role answers %s, want the sender's message to the private role, %s", raw, row.first.EventID)
				}
				return
			}
			if strings.Contains(raw, privRole) || strings.Contains(raw, words) || answer.Topic != row.topic {
				t.Errorf("the message to the public role answers %s, want the topic %s and nothing of the message to the private role", raw, row.topic)
			}
			summary, session := others, row.sender.session
			if row.reads {
				summary, session = "", ""
			}
			if (answer.EventID == row.first.EventID) != row.reads || answer.EventID == "" || answer.PayloadSummary != summary || answer.SourceSession != session {
				t.Errorf("the message to the public role answers %s, want the event id of the message that holds the key, %s, %t, the summary %q and the source session %q",
					raw, row.first.EventID, row.reads, summary, session)
			}
		})
	}
}
