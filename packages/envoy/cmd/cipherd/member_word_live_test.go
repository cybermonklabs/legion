//go:build unix

package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (p pathSession) clientThatDoesNotAsk(t *testing.T, brokerURL string) *cipherclient.Client {
	t.Helper()
	identity := filepath.Join(t.TempDir(), "identity")
	if err := os.WriteFile(identity, []byte(p.podToken(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: p.proof, Subject: cipherclient.NewProjectedToken(identity), Session: p.name,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func (p pathSession) rights(t *testing.T, client *cipherclient.Client) (member, sends string) {
	t.Helper()
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatalf("%s has no token: %v", p.name, err)
	}
	stated, err := token.Authority()
	if err != nil {
		t.Fatalf("the rights of %s: %v", p.name, err)
	}
	id, err := stated.ContextID(p.name)
	if err != nil {
		t.Fatal(err)
	}
	sends, err = native.RoleSendSubject(native.RoleCallerSession, p.name, id)
	if err != nil {
		t.Fatal(err)
	}
	return stated.Member, sends
}

func maySend(conn *nats.Conn, subject string) (bool, error) {
	if !conn.IsConnected() {
		return false, errors.New("not connected")
	}
	if err := errors.Join(conn.Publish(subject, nil), conn.FlushTimeout(5*time.Second)); err != nil {
		return false, err
	}
	last := conn.LastError()
	return last == nil || !strings.Contains(last.Error(), subject), nil
}

type wordProgram struct {
	pathSession
	front         *brokerFront
	client        *cipherclient.Client
	conn          *nats.Conn
	member, sends string
}

func requireBackAsBefore(t *testing.T, when string, programs ...wordProgram) {
	t.Helper()
	signedIn := make([]uint64, len(programs))
	for i, program := range programs {
		signedIn[i] = program.conn.Stats().Reconnects
	}
	for i, program := range programs {
		testwait.Until(t, program.name+" to sign in again "+when, func() (string, bool) {
			if member, sends := program.rights(t, program.client); member != program.member || sends != program.sends {
				t.Fatalf("%s %s has rights with the word %q and the send %s, want the word %q and %s as before", program.name, when, member, sends, program.member, program.sends)
			}
			if program.conn.Stats().Reconnects == signedIn[i] {
				return "its connection is still the one from before", false
			}
			in, err := maySend(program.conn, program.sends)
			if err != nil {
				return err.Error(), false
			}
			return "it is in", in
		})
	}
}

func (s *pathStand) tellLimited(t *testing.T, person string) {
	t.Helper()
	broker := newPlainBroker(s.brokers[0].Addr)
	status, answer := broker.send(t, broker.plain, jsonCall(t, "/v1/access-losses", map[string]any{"losses": []map[string]any{
		{"id": uuid.NewString(), "person": person, "limited": true, "recorded_at": time.Now().UTC().Format(time.RFC3339Nano)},
	}}, accountToken(t, s.cluster, s.key, apiAccount)))
	if status != http.StatusNoContent {
		t.Fatalf("the note that %s is limited = %d %s, want 204", person, status, answer)
	}
}

func TestAPersonWhoBecomesLimitedComesBackLimited(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		kinds map[string]string
	}{
		{"full-member", map[string]string{person: projectaccess.MemberFull}},
		{"colleague-without-a-row", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPathStand(t)
			dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "public", Listed: []string{person}}}, row.kinds)
			settings := []string{offersNative, "BROKER_PROJECT_ACCESS_URL=" + dispatch.URL, "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=1ms",
				"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n"))}
			s.start(t, settings)
			p, silent := s.session(t, "ses_that_asks"), s.session(t, "ses_that_does_not_ask")
			front, silentFront := p.brokerFront(t, s.brokers[0]), silent.brokerFront(t, s.brokers[0])
			client, silentClient := p.clientAt(t, front.url), silent.clientThatDoesNotAsk(t, silentFront.url)

			questions := func() int { return dispatch.Calls() - dispatch.ProjectCalls() }
			before, began := questions(), time.Now()
			member, sendsAsFull := p.rights(t, client)
			if member != native.TokenMemberFull {
				t.Fatalf("the rights of a person who sees every public project say %q, want full", member)
			}
			conn := p.program(t, client)
			member, silentSends := silent.rights(t, silentClient)
			if member != "" {
				t.Errorf("the rights of a client that does not ask say %q, want no word", member)
			}
			silentConn := silent.program(t, silentClient)
			for subject, conn := range map[string]*nats.Conn{sendsAsFull: conn, silentSends: silentConn} {
				if in, err := maySend(conn, subject); !in {
					t.Errorf("the hub refuses the send %s, which the token's rights name (%v)", subject, err)
				}
			}
			if asked, most := questions()-before, 1+int(time.Since(began)/projectaccess.CacheTTL); asked > most {
				t.Errorf("two token requests and two sign-ins asked Dispatch about their person %d times, want %d at most: they share one answer", asked, most)
			}

			programs := []wordProgram{{p, front, client, conn, native.TokenMemberFull, sendsAsFull}, {silent, silentFront, silentClient, silentConn, "", silentSends}}
			comeBackByAnotherCopy := func(when string) {
				t.Helper()
				old := s.brokers[0]
				s.brokers[0] = startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, settings)})
				s.brokers[0].AwaitRecord(t, "broker: the NATS auth service is answering", nil)
				for _, program := range programs {
					program.front.broker.Store(s.brokers[0])
				}
				stopBroker(t, old)
				requireBackAsBefore(t, when, programs...)
			}
			dispatch.SetMemberKind(person, projectaccess.MemberRestricted)
			comeBackByAnotherCopy("after Dispatch calls its person limited")
			dispatch.SetDown(true)
			comeBackByAnotherCopy("while Dispatch is away")
			dispatch.SetDown(false)

			s.tellLimited(t, person)
			sendsAsLimited := testwait.Until(t, "the program to come back by itself with rights that say limited", func() (string, bool) {
				member, sends := p.rights(t, client)
				if member != native.TokenMemberLimited {
					return "its rights say " + member, false
				}
				in, err := maySend(conn, sends)
				if err != nil {
					return err.Error(), false
				}
				return sends, in
			})
			if in, err := maySend(conn, sendsAsFull); in || err != nil {
				t.Errorf("after its person became limited the session may send %s, as before (%t, %v), and as limited %s", sendsAsFull, in, err, sendsAsLimited)
			}
			requireBackAsBefore(t, "after the note that its person is limited", programs[1])
		})
	}
}

func TestWithoutDispatchTheAddressSaysWhoIsLimited(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, person, member string }{
		{"colleague", person, native.TokenMemberFull},
		{"outsider", "eve@outside.example", native.TokenMemberLimited},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPathStand(t)
			s.start(t, []string{offersNative, "BROKER_EXCHANGE_ACCOUNTS=" + podAccount + "=" + project + "=" + row.person})
			p := s.session(t, "ses_without_dispatch")
			client := p.clientAt(t, p.brokerFront(t, s.brokers[0]).url)
			member, sends := p.rights(t, client)
			if member != row.member {
				t.Fatalf("the rights of %s say %q, want %s", row.person, member, row.member)
			}
			if in, err := maySend(p.program(t, client), sends); !in {
				t.Errorf("the hub refuses the send %s, which the token's rights name (%v)", sends, err)
			}
		})
	}
}

func TestOnlyAFullMembersSessionStoresItsOwnMessages(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		person  string
		isTold  any
		maySend bool
	}{
		"colleague": {person, oauthwire.SendsOwn, true},
		"outsider":  {"eve@outside.example", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			s.native.start(t)
			s.startForSessions(t, offersNative, startsOnNative, "BROKER_NATS_SESSION_SENDS=announced", "BROKER_EXCHANGE_ACCOUNTS="+podAccount+"="+project+"="+row.person)
			p := s.session(t, "ses_a")
			status, answer := newLiveBroker(s.brokers[0].Addr, p.proof).exchange(t, with(p.form(t), oauthwire.FormMember, "true"))
			token, _ := answer["access_token"].(string)
			if status != http.StatusOK || token == "" || answer[oauthwire.ExtraPath] != "native" {
				t.Fatalf("the token request = %d, with an access token %t and the path %v, want 200 with one and native", status, token != "", answer[oauthwire.ExtraPath])
			}
			p.keepContext(t, token, answer)
			if told := answer[oauthwire.ExtraSends]; told != row.isTold {
				t.Errorf("the answer says of the session's own messages %v, want %v", told, row.isTold)
			}
			conn := p.letIn(t, func() (*nats.Conn, error) { return p.signInAt(s.native.url(), token) })
			for _, subject := range []string{"notifications.agent._.ses_b", "notifications.agent." + project + ".ses_b", "notifications.team.example"} {
				if may, err := maySend(conn, subject); may != row.maySend || err != nil {
					t.Errorf("the session may store a message on %s: %t (%v), want %t", subject, may, err, row.maySend)
				}
			}
		})
	}
}
