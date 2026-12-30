package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (p *privateRig) writeSlackEntry(t *testing.T, value string) {
	t.Helper()
	if _, err := p.bucket.Put("PRIV", []byte(value)); err != nil {
		t.Fatalf("write PRIV's entry %q: %v", value, err)
	}
	p.read(t)
}

func TestFourFollowersOfASlackWorkspaceGetOnlyTheChannelsTheyMaySee(t *testing.T) {
	t.Parallel()
	r := newCipherMailRigBeforeTheClick(t)
	const subscribe = "/v1/interests/subscribe"
	const privateChannel, publicChannel = "notifications.slack.T123.C123", "notifications.slack.T123.C999"
	_, before := r.storeEvent(t, publicChannel+".message")
	older, _ := r.storeEvent(t, privateChannel+".message")
	r.writeSlackEntry(t, `123 committed ["C123"]`)

	registration := func(id string) string {
		return string(mustJSON(t, map[string]any{
			"session_id": id, "self_subscribed": true, "topics": []string{"notifications.slack.>"},
			"delivery": map[string]any{
				"consumer": true, "epoch": "epoch-1",
				"resume": map[string]any{"stream_id": r.streamID(t), "seq": before},
			},
		}))
	}
	followers := []struct {
		id       string
		register func(id string) *httptest.ResponseRecorder
	}{
		{"ses_slack_member", func(id string) *httptest.ResponseRecorder {
			return r.call(t, http.MethodPost, r.mint(t, id, true), subscribe, registration(id))
		}},
		{"ses_slack_nonmember", func(id string) *httptest.ResponseRecorder {
			return r.call(t, http.MethodPost, r.mintOutsider(t, id, "INFRA"), subscribe, registration(id))
		}},
		{"ses_slack_tokenless", func(id string) *httptest.ResponseRecorder {
			return r.services(t)["open loopback"](http.MethodPost, subscribe, registration(id))
		}},
		{"ses_slack_shared_key", func(id string) *httptest.ResponseRecorder {
			return r.callShared(t, http.MethodPost, subscribe, registration(id))
		}},
	}
	stands := make([]*sessionStandIn, len(followers))
	for i, follower := range followers {
		stands[i] = startSessionStandIn(t, r.url, follower.id, answerDone)
		requireStatus(t, follower.register(follower.id), http.StatusOK, follower.id+"'s follow of the workspace")
	}

	channel, _ := r.storeEvent(t, privateChannel+".message")
	thread, _ := r.storeEvent(t, privateChannel+".thread.1700000000_000100.message")
	public, _ := r.storeEvent(t, publicChannel+".message")
	requireFrames(t, stands[0].receive(t, 4), older, channel, thread, public)
	for i, follower := range followers[1:] {
		requireMarkerFirst(t, follower.id, stands[i+1], public)
	}
}

func TestSlackMailOfAnUnknownChannelWaitsWhileOtherWorkGoesOn(t *testing.T) {
	t.Parallel()
	r := newCipherMailRigBeforeTheClick(t)
	const member, outsider = "ses_slack_waiting_member", "ses_slack_waiting_nonmember"
	follows := []string{"notifications.slack.>", "notifications.team.>"}
	r.writeSlackEntry(t, `123 committed`)
	memberStand := startSessionStandIn(t, r.url, member, answerDone)
	outsiderStand := startSessionStandIn(t, r.url, outsider, answerDone)
	requireStatus(t, r.subscribe(t, r.mint(t, member, true), member, follows...), http.StatusOK, "the member's registration while the channels are unknown")
	token := r.mintOutsider(t, outsider, "INFRA")
	requireStatus(t, r.subscribe(t, token, outsider, follows...), http.StatusOK, "the nonmember's registration while the channels are unknown")

	slack, sequence := r.storeEvent(t, "notifications.slack.T123.C123.message")
	marker, markerSequence := r.storeEvent(t, "notifications.team.open-event")
	requireFrames(t, memberStand.receive(t, 2), slack, marker)
	requireMarkerFirst(t, outsider, outsiderStand, marker)
	testwait.Until(t, "the Slack message to wait beside the message that was delivered after it", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, r.privateRig, outsider)
		return info, info.AckFloor.Stream < sequence && info.NumAckPending == 1 && info.Delivered.Stream >= markerSequence
	})
	requireStatus(t, r.subscribe(t, token, outsider, follows...), http.StatusOK, "the nonmember's next registration while the Slack message waits")

	r.writeSlackEntry(t, `123 committed ["C456"]`)
	requireFrames(t, outsiderStand.receive(t, 1), slack)
}
