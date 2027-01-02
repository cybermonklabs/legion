//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/ownmail/mailservices"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const (
	readAccount   = "system:serviceaccount:example-ns:example-read-service"
	fanoutAccount = "system:serviceaccount:example-ns:example-fanout"
)

func (s *pathStand) servesMail(t *testing.T, hub *testnats.Cluster, admin *nats.Conn) {
	t.Helper()
	token := func(account string) string {
		file := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(file, []byte(s.platformToken(t, account)), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	mailservices.Start(t, mailservices.Settings{Servers: hub.URLs(), Admin: admin, FanOutToken: token(fanoutAccount), ReadToken: token(readAccount)}, "OPS")
}

const mailMayBeMissing = "mail may be missing"

type agentOnNative struct {
	topic string
	heard chan string
	lists chan struct{}
}

func (a *agentOnNative) Give(_ context.Context, given nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	switch {
	case given.Mail == nil:
	case given.Mail.Gap != nil:
		a.hears(given.Mail.Gap)
	case given.Mail.Message != nil:
		a.heard <- given.Mail.Message.Envelope.EventID
	}
	answer(nativeclient.Handled)
	return nil
}

func (a *agentOnNative) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	if news.Gap != nil {
		a.hears(news.Gap)
	}
	stored(nil)
	if news.List != nil {
		select {
		case a.lists <- struct{}{}:
		default:
		}
	}
}

func (a *agentOnNative) hears(gap *nativeclient.SessionGap) {
	if gap.Gap.Kind == native.SessionMailGapKindLost {
		a.heard <- mailMayBeMissing
	}
}

func (a *agentOnNative) hearsUntil(t *testing.T, last string) (heard []string) {
	t.Helper()
	for len(heard) == 0 || heard[len(heard)-1] != last {
		heard = append(heard, testwait.Receive(t, fmt.Sprintf("%s after %q", last, heard), a.heard))
	}
	return heard
}

func (a *agentOnNative) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	answer([]nativeclient.TopicChange{{ID: "follow-1", Topic: a.topic}}, true, nil)
}

func (a *agentOnNative) Tell(nativeclient.Word) {}

func (p pathSession) startsOnNative(t *testing.T, hub *testnats.Cluster, topic string, isNew bool) *agentOnNative {
	t.Helper()
	status, answer := newLiveBroker(p.brokers[0].Addr, p.proof).exchange(t, p.form(t))
	token, _ := answer["access_token"].(string)
	if status != http.StatusOK || token == "" || answer["envoy_path"] != "native" {
		t.Fatalf("%s is told %d and the path %v, want 200 and native", p.name, status, answer["envoy_path"])
	}
	stated, err := json.Marshal(answer[oauthwire.ExtraAuthority])
	if err != nil {
		t.Fatal(err)
	}
	var authority native.TokenAnswer
	if err := json.Unmarshal(stated, &authority); err != nil {
		t.Fatal(err)
	}
	rights, err := nativeclient.NewRights(p.name, authority, nats.Token(token), nats.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(p.proof, token, string(nonce))
		return []byte(proof), err
	}))
	if err != nil {
		t.Fatal(err)
	}
	rights.PathChange = new(uint64)
	a := &agentOnNative{topic: topic, heard: make(chan string, 16), lists: make(chan struct{}, 1)}
	session, err := nativeclient.Start(nativeclient.Config{
		Session: p.name, ClientInstanceID: uuid.NewString(), Host: a, Rights: rights,
		Dial: nativeclient.NATS(nativeclient.NATSConfig{Servers: hub.URLs(), Session: p.name, Name: "an agent of the test"}),
		Presence: func() native.Presence {
			return native.Presence{Plugin: "example", MachineID: "example", Dir: "/example"}
		},
		Mail: &nativeclient.SessionMail{ListConfirmedAt: time.Now(), IsNew: isNew},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	testwait.Receive(t, "the list of "+p.name+" to be stored", a.lists)
	return a
}

func TestAnAgentThatWasAwayForAWeekComesBackOnTheNewPathAndHearsOfMissingMail(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	seed, key := testnats.User(t)
	hub := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, hub.URL(), seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	s := newPathStandAt(t, storetest.URL(t), pathBuild("7s"), keys, hub.URL())
	s.env = append(s.env, fmt.Sprintf("BROKER_NATS_SERVICES=operator/-/*=%s catchup-store/-/*=%[2]s catchup-answer/-/*=%[2]s fanout/-/*=%[3]s fanout-answer/-/*=%[3]s",
		pathOperator, readAccount, fanoutAccount))
	s.start(t, []string{offersNative})

	away := s.session(t, "ses_away_for_a_week")
	away.requireAdmittedOn(t, "legacy")
	s.wasLastSeen(t, away.name, 7*24*time.Hour)
	s.start(t, []string{endsTheOldPath, startsOnNative})
	s.servesMail(t, hub, admin)

	topic := contracts.DispatchIssueSubject("ACME", "ACME-4", "comment.created")
	isBack := away.startsOnNative(t, hub, topic, false)
	isNew := s.session(t, "ses_new").startsOnNative(t, hub, topic, true)
	event, err := json.Marshal(map[string]any{
		"event_id": "a-comment", "source": "dispatch", "source_event_id": "a-comment", "topic": topic, "dedupe_key": "a-comment", "trace_id": "a-comment",
		"issued_at": time.Now().UnixMilli(), "payload_summary": "a comment",
		"payload": `{"id":1,"type":"comment.created","issue_key":"ACME-4","project":"ACME","actor":{"kind":"user","id":"ada"},"payload":{}}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(topic, event); err != nil {
		t.Fatal(err)
	}
	if heard := isBack.hearsUntil(t, "a-comment"); !slices.Equal(heard, []string{mailMayBeMissing, "a-comment"}) {
		t.Errorf("the agent that was away for a week hears %q, want that mail may be missing and then the comment", heard)
	}
	if heard := isNew.hearsUntil(t, "a-comment"); !slices.Equal(heard, []string{"a-comment"}) {
		t.Errorf("a new agent hears %q, want the comment alone", heard)
	}
	if got := away.stored(t, away.name); got != "native" {
		t.Errorf("the agent that was away for a week is stored on %s, want native", got)
	}
}
