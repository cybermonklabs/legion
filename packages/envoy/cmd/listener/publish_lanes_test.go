package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestThePublishRouteRefusesDispatchAndGitHubLanes(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		holder = "ses_lane_refusal_holder"
		role   = "lane-refusal"
		team   = "notifications.team.lane-refusal"
	)
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	frames := startStandIn(t, testnats.URL(t), holder)
	subscribe := func(subject string, into chan *natsgo.Msg) {
		t.Helper()
		subscription, err := harness.client.Conn.ChanSubscribe(subject, into)
		if err != nil {
			t.Fatalf("subscribe %s: %v", subject, err)
		}
		t.Cleanup(func() { _ = subscription.Unsubscribe() })
	}
	onLanes, onTeam := make(chan *natsgo.Msg, 16), make(chan *natsgo.Msg, 16)
	lanes := []string{bus.DispatchTopicPrefix, contracts.GithubTopicPrefix, contracts.CITopicPrefix, contracts.GithubRateTopicPrefix, native.SessionListPrefix}
	for _, lane := range lanes {
		subscribe(lane+">", onLanes)
	}
	subscribe(team, onTeam)
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}
	addStreamSubject(t, harness.client.JS(), native.SessionListPrefix+">")
	d := harness.publishDeps(t)
	noLaneMessage := func(t *testing.T, what string) {
		t.Helper()
		markers := map[string]bool{}
		for _, lane := range lanes {
			subject := lane + "test-marker." + id.New()
			if err := harness.client.Conn.Publish(subject, []byte("marker")); err != nil {
				t.Fatalf("publish the marker to %s: %v", subject, err)
			}
			markers[subject] = true
		}
		for len(markers) > 0 {
			msg := testwait.Receive(t, fmt.Sprintf("the %d markers still to come of those published to the lanes after %s", len(markers), what), onLanes)
			if !markers[msg.Subject] {
				t.Fatalf("%s reached NATS on %s", what, msg.Subject)
			}
			delete(markers, msg.Subject)
		}
	}

	for _, row := range []struct{ lane, topic string }{
		{bus.DispatchTopicPrefix, bus.DispatchTopicPrefix + "issue.INFRA.INFRA-1.comment.created"},
		{contracts.GithubTopicPrefix, contracts.GithubTopicPrefix + "example-org.example-repo.pr.1.review"},
		{contracts.CITopicPrefix, contracts.CITopicPrefix + "example-org.example-repo.workflow_job"},
		{contracts.GithubRateTopicPrefix, contracts.GithubRateSubject(contracts.GithubRateScopeNone, "legion-daemon", "")},
		{native.SessionListPrefix, native.SessionListPrefix + holder},
	} {
		t.Run("refuses "+row.lane, func(t *testing.T) {
			recorder, _ := publishThrough(d, `{"topic":"`+row.topic+`","source":"agent","message":"a forged event"}`)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("publish to %s: status %d, want 400; body %s", row.topic, recorder.Code, recorder.Body.String())
			}
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the refusal of %s %s: %v", row.topic, recorder.Body.String(), err)
			}
			if !strings.Contains(refusal.Error, "cannot publish to "+row.lane+" topics") || !reflect.DeepEqual(refusal.Expected, []string{"topic"}) {
				t.Fatalf("publish to %s: refusal %+v, want the refusal that names the lane %s and the topic field", row.topic, refusal, row.lane)
			}
		})
	}
	for _, topic := range []string{contracts.RoleTopicPrefix + "PRIV.*", contracts.RoleTopicPrefix + ">", contracts.RoleTopicPrefix + "PRIV."} {
		t.Run("refuses "+topic, func(t *testing.T) {
			recorder, _ := publishThrough(d, `{"topic":"`+topic+`","source":"agent","source_session":"ses_lane_refusal_sender","message":"for no one role"}`)
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the answer to %s %s: %v", topic, recorder.Body.String(), err)
			}
			if recorder.Code != http.StatusBadRequest || !strings.Contains(refusal.Error, "cannot publish to "+topic+": a role topic names one role") || !reflect.DeepEqual(refusal.Expected, []string{"topic"}) {
				t.Fatalf("publish to %s: status %d, refusal %+v; want 400 naming the topic and why", topic, recorder.Code, refusal)
			}
		})
	}
	t.Run("publishes nothing on any lane", func(t *testing.T) {
		noLaneMessage(t, "a refused publish")
	})

	t.Run("still publishes a team topic", func(t *testing.T) {
		if recorder, _ := publishThrough(d, `{"topic":"`+team+`","source":"agent","message":"a team message"}`); recorder.Code != http.StatusOK {
			t.Fatalf("publish to %s: status %d, want 200; body %s", team, recorder.Code, recorder.Body.String())
		}
		if msg := testwait.Receive(t, "the publish to "+team, onTeam); msg.Subject != team {
			t.Fatalf("the team publish reached %s, want %s", msg.Subject, team)
		}
	})

	t.Run("still publishes a role topic", func(t *testing.T) {
		roleTopic := contracts.RoleTopicPrefix + role
		recorder, _ := publishThrough(d, `{"topic":"`+roleTopic+`","source":"agent","message":"a role message"}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("publish to %s: status %d, want 200; body %s", roleTopic, recorder.Code, recorder.Body.String())
		}
		var answer listenerwire.PublishResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
		}
		if answer.Holder != holder {
			t.Fatalf("the role publish answered holder %q, want %s; body %s", answer.Holder, holder, recorder.Body.String())
		}
		if frame := expectFrames(t, frames, 1)[0]; frame.EventID != answer.EventID || frame.Topic != roleTopic {
			t.Fatalf("the holder received event %s on %s, want the answered event %s on %s", frame.EventID, frame.Topic, answer.EventID, roleTopic)
		}
		noFurtherFrame(t, harness.client.Conn, holder, frames)
		noLaneMessage(t, "the team or role publish")
	})
}
