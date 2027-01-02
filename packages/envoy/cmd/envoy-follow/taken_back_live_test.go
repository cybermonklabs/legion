//go:build natslive

package main

import (
	"crypto/rand"
	"encoding/hex"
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

func (s *onlyListens) beatsWithoutMail(t *testing.T) {
	t.Helper()
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	here := native.Presence{SessionID: s.name, ClientInstanceID: "only-listens", Plugin: "example", PluginVersion: "1.0.0", Host: "example", Dir: "/", Title: "A program"}
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: hex.EncodeToString(id), Presence: &here})
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, s.name, s.contextID)
	if err == nil {
		err = s.conn.Publish(subject, body)
	}
	if err != nil {
		t.Fatal(err)
	}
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
	const keeps, loses = "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.OTHER.>"
	e := startEnvoy(t)
	follows := func(name string) *onlyListens {
		p := newReceiver(t, name)
		e.startsFollowing(t, p, keeps, loses).isKilled(t)
		return e.onlyListens(t, p)
	}
	beats, isSilent := follows("beats"), follows("silent")
	e.comments(t, "OTHER", "before")
	beats.hearsNothingBut(t, "before")
	isSilent.hearsNothingBut(t, "before")

	e.takes(t, `{"everyone":{"follow":["`+keeps+`"]}}`)
	ends := func(s *onlyListens, by string) {
		t.Helper()
		testwait.Eventually(t, by+" to take the topic off the list", func() bool { return slices.Equal(e.listOf(t, s.name), []string{keeps}) })
		stored := len(e.mailOf(t, s.name))
		e.comments(t, "OTHER", "after-"+by)
		e.comments(t, "ACME", "last-"+by)
		s.hearsNothingBut(t, "last-"+by)
		if more := len(e.mailOf(t, s.name)) - stored; more != 1 {
			t.Errorf("after %s the mailbox gets %d messages, want the one of the topic that it keeps", by, more)
		}
	}
	beats.beatsWithoutMail(t)
	ends(beats, "a-heartbeat-without-mail")
	isSilent.hearsNothingBut(t, "after-a-heartbeat-without-mail")
	isSilent.hearsNothingBut(t, "last-a-heartbeat-without-mail")
	e.stopReading()
	e.stopReading = e.startsTheReadService(t, clock.Real())
	ends(isSilent, "the-renewal")
}
