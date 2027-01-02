//go:build natslive

package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/program"
	"github.com/sjawhar/envoy/rolecaller"
)

type onlyListens struct {
	name, contextID string
	conn            *nats.Conn
	live            *nats.Subscription
}

func (e *envoy) onlyListens(t *testing.T, p *receiver) *onlyListens {
	t.Helper()
	s := &onlyListens{name: programOf(t, p.account)}
	token, err := natscred.ServiceFile(tokenFile(t, p.account), natscred.ServiceTokenFileEnvVar).Read()
	if err != nil {
		t.Fatal(err)
	}
	rights := program.Rights(s.name)
	if s.contextID, err = rights.ContextID(s.name); err != nil {
		t.Fatal(err)
	}
	if s.conn, err = nats.Connect(strings.Join(e.urls, ","), nats.UserInfo(natscred.ProgramUser, token), nats.Timeout(testwait.UntilGiveUp(t))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.conn.Close)
	subject, err := native.SessionLiveSubject(s.name, s.contextID)
	if err != nil {
		t.Fatal(err)
	}
	if s.live, err = s.conn.SubscribeSync(subject); err != nil {
		t.Fatal(err)
	}
	if err := s.conn.FlushTimeout(testwait.UntilGiveUp(t)); err != nil {
		t.Fatal(err)
	}
	return s
}

func aRequestID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

func (s *onlyListens) sends(t *testing.T, verb string, body []byte, encoded error) {
	t.Helper()
	rights := program.Rights(s.name)
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &rights})
	if err = errors.Join(encoded, err); err != nil {
		t.Fatal(err)
	}
	subject, err := native.SessionServiceSubject(verb, s.name, s.contextID)
	if err == nil {
		err = s.conn.PublishMsg(&nats.Msg{Subject: subject, Data: body, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (s *onlyListens) beatsWithoutMail(t *testing.T) {
	t.Helper()
	here := native.Presence{SessionID: s.name, ClientInstanceID: "only-listens", Plugin: "example", PluginVersion: "1.0.0", Host: "example", Dir: "/", Title: "A program"}
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: aRequestID(), Presence: &here})
	s.sends(t, native.HeartbeatVerb, body, err)
}

func (s *onlyListens) adds(t *testing.T, topic string) []string {
	t.Helper()
	replies, err := native.SessionServiceReplyPrefix(s.name, s.contextID)
	if err != nil {
		t.Fatal(err)
	}
	answers, err := s.conn.SubscribeSync(replies + ".>")
	if err != nil {
		t.Fatal(err)
	}
	var base *native.SessionListBase
	return testwait.Until(t, s.name+" to have added "+topic, func() ([]string, bool) {
		body, err := native.EncodeSessionListRequest(native.SessionListRequest{RequestID: aRequestID(), Base: base, Add: []string{topic}})
		s.sends(t, native.SessionCallVerbList, body, err)
		said, err := answers.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("no answer to a change of the list: %v", err)
		}
		got, err := native.DecodeSessionListAnswer(said.Data)
		if got.Refusal != nil && got.Refusal.Code == native.SessionCallRefusalUnavailable {
			return nil, false
		}
		if err != nil || got.Result == nil || got.Result.List == nil {
			t.Fatalf("the answer to a change of the list: %s (%v)", said.Data, err)
		}
		base = &got.Result.List.SessionListBase
		return got.Result.List.Topics, got.Result.Status == native.SessionListStatusStored
	})
}

func (s *onlyListens) hearsNothingBut(t *testing.T, text string) {
	t.Helper()
	heard, err := s.live.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("%s does not hear %q: %v", s.name, text, err)
	}
	if !strings.Contains(string(heard.Data), "e-"+text) {
		t.Errorf("%s hears another message than %q: %s", s.name, text, heard.Data)
	}
}

func (e *envoy) listOf(t *testing.T, program string) []string {
	t.Helper()
	newest, err := e.js.GetLastMsg(bus.Stream, native.SessionListPrefix+program)
	if err != nil {
		t.Fatal(err)
	}
	list, err := listentry.DecodeList(newest.Data)
	if err != nil {
		t.Fatal(err)
	}
	return list.Topics
}

func TestATopicThatIsTakenBackComesNoMoreToAProgramThatOnlyListens(t *testing.T) {
	t.Parallel()
	const keeps, loses, gains = "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.OTHER.>", "notifications.dispatch.issue.NEXT.>"
	e := startEnvoy(t)
	follows := func(name string) *onlyListens {
		p := newReceiver(t, name)
		e.startsFollowing(t, p, keeps, loses).isKilled(t)
		return e.onlyListens(t, p)
	}
	beats, changes, isSilent := follows("beats"), follows("changes"), follows("silent")
	e.comments(t, "OTHER", "before")
	for _, s := range []*onlyListens{beats, changes, isSilent} {
		s.hearsNothingBut(t, "before")
	}

	e.takes(t, `{"everyone":{"follow":["`+keeps+`","`+gains+`"]}}`)
	ends := func(s *onlyListens, by string, left ...string) {
		t.Helper()
		testwait.Eventually(t, by+" to take the topic off the list", func() bool { return slices.Equal(e.listOf(t, s.name), left) })
		stored := len(e.mailOf(t, s.name))
		e.comments(t, "OTHER", "after-"+by)
		e.comments(t, "ACME", "last-"+by)
		s.hearsNothingBut(t, "last-"+by)
		if more := len(e.mailOf(t, s.name)) - stored; more != 1 {
			t.Errorf("after %s the mailbox gets %d messages, want the one of the topic that it keeps", by, more)
		}
	}
	if got := changes.adds(t, gains); !slices.Equal(got, []string{keeps, loses, gains}) {
		t.Fatalf("after a change that adds a topic the list is %q", got)
	}
	changes.beatsWithoutMail(t)
	ends(changes, "a-change-of-the-list", keeps, gains)
	beats.hearsNothingBut(t, "after-a-change-of-the-list")
	beats.hearsNothingBut(t, "last-a-change-of-the-list")
	beats.beatsWithoutMail(t)
	ends(beats, "a-heartbeat-without-mail", keeps)
	for _, by := range []string{"a-change-of-the-list", "a-heartbeat-without-mail"} {
		isSilent.hearsNothingBut(t, "after-"+by)
		isSilent.hearsNothingBut(t, "last-"+by)
	}
	e.stopReading()
	e.stopReading = e.startsTheReadService(t, clock.Real())
	ends(isSilent, "the-renewal", keeps)
}
