//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

func (s *pathStand) refusedAsLimited(t *testing.T) float64 {
	t.Helper()
	count := 0.0
	for labels, refused := range scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_callout_decisions_total") {
		if strings.Contains(labels, `reason="member_limited"`) {
			count += refused
		}
	}
	return count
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
			settings := []string{offersNative, "BROKER_PROJECT_ACCESS_URL=" + dispatch.URL,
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

			dispatch.SetMemberKind(person, projectaccess.MemberRestricted)
			remembers := s.brokers[0]
			asksAnew := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, settings)})
			asksAnew.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
			front.broker.Store(asksAnew)
			silentFront.broker.Store(asksAnew)
			stopBroker(t, remembers)
			s.brokers = []*brokerProcess{asksAnew}
			signedIn := silentConn.Stats().Reconnects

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
			if refused := s.refusedAsLimited(t); refused < 1 {
				t.Errorf("the auth service refused %v sign-ins as member_limited, want the one with the token that says full", refused)
			}
			if in, err := maySend(conn, sendsAsFull); in || err != nil {
				t.Errorf("after its person became limited the session may send %s, as before (%t, %v), and as limited %s", sendsAsFull, in, err, sendsAsLimited)
			}
			testwait.Until(t, "the client that does not ask to sign in again with the token that it has", func() (string, bool) {
				if silentConn.Stats().Reconnects == signedIn {
					return "its connection is still the one from before", false
				}
				in, err := maySend(silentConn, silentSends)
				if err != nil {
					return err.Error(), false
				}
				return "it is in", in
			})
			if member, sends := silent.rights(t, silentClient); member != "" || sends != silentSends {
				t.Errorf("the client that does not ask has rights with the word %q and the send %s, want no word and %s", member, sends, silentSends)
			}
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
