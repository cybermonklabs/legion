package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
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
	lanes := []string{bus.DispatchTopicPrefix, contracts.GithubTopicPrefix, contracts.CITopicPrefix}
	for _, lane := range lanes {
		subscribe(lane+">", onLanes)
	}
	subscribe(team, onTeam)
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}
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
		{bus.DispatchTopicPrefix, native.DispatchAgentPrefix + "INFRA." + holder},
		{contracts.GithubTopicPrefix, contracts.GithubTopicPrefix + "example-org.example-repo.pr.1.review"},
		{contracts.CITopicPrefix, contracts.CITopicPrefix + "example-org.example-repo.workflow_job"},
	} {
		t.Run("refuses "+row.topic, func(t *testing.T) {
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

func TestThePublishRouteRefusesATopicNoLaterCopyCanName(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	d := harness.publishDeps(t)
	publish := func(t *testing.T, topic string) (int, listenerwire.APIError) {
		t.Helper()
		body, err := json.Marshal(map[string]string{"topic": topic, "source": "agent", "message": "for the team"})
		if err != nil {
			t.Fatal(err)
		}
		recorder, _ := publishThrough(d, string(body))
		var refusal listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("decode the answer to %+q %s: %v", topic, recorder.Body.String(), err)
		}
		return recorder.Code, refusal
	}
	stored := func(t *testing.T) uint64 {
		t.Helper()
		info, err := harness.client.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read %s: %v", bus.Stream, err)
		}
		return info.State.LastSeq
	}
	const team = "notifications.team."
	before := stored(t)
	for _, row := range []struct{ name, topic, part string }{
		{"a no-break space", team + "deploy\u00a0squad", "deploy\u00a0squad"},
		{"a line separator", team + "deploy\u2028squad", "deploy\u2028squad"},
		{"an ideographic space", team + "deploy\u3000squad", "deploy\u3000squad"},
		{"a next line", team + "deploy\u0085squad", "deploy\u0085squad"},
		{"a control character", team + "deploy\x01squad", "deploy\x01squad"},
		{"a delete", team + "deploy\x7fsquad", "deploy\x7fsquad"},
		{"a blank", team + "deploy squad", "deploy squad"},
		{"a star", team + "*", "*"},
		{"a full wildcard", team + ">", ">"},
		{"an empty part", team + "deploy..squad", ""},
		{"a role with a no-break space", contracts.RoleTopicPrefix + "deploy\u00a0lead", "deploy\u00a0lead"},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, refusal := publish(t, row.topic)
			if status != http.StatusBadRequest || !strings.Contains(refusal.Error, "cannot publish to "+row.topic+": ") ||
				!strings.HasSuffix(refusal.Error, "; it holds "+strconv.QuoteToASCII(row.part)) || !reflect.DeepEqual(refusal.Expected, []string{"topic"}) {
				t.Fatalf("publish to %+q: status %d, refusal %+v; want 400 naming the topic, the part %+q and the topic field", row.topic, status, refusal, row.part)
			}
		})
	}
	if after := stored(t); after != before {
		t.Fatalf("the refused publishes moved %s from sequence %d to %d", bus.Stream, before, after)
	}
	if status, refusal := publish(t, team+"größe/~$-_=é\ufffd"); status != http.StatusOK || stored(t) != before+1 {
		t.Fatalf("publish to a team topic of allowed characters: status %d, %+v, and %s at %d; want 200 and %d", status, refusal, bus.Stream, stored(t), before+1)
	}
}
