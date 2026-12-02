package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestALowMessageASessionSentOnAFollowedTopicStillWakesTheFollower holds the other side of the
// rule that TestALowMessageOnAFollowedTopicWakesNothing holds (wakesItsRole): only a low message
// that no session sent wakes nothing. A low message on a followed topic that another session sent,
// named by its source_session or by the sender stamp the publish route sets, still wakes the
// stopped follower, as a low message from an agent session still wakes its role. R5 of
// dispatch://INFRA-3686 keeps the daemon's own low texts from waking a released pod, and no other
// message. (INFRA-3686 tester red test, round 18)
func TestALowMessageASessionSentOnAFollowedTopicStillWakesTheFollower(t *testing.T) {
	t.Parallel()
	const sender = "ses_low_sender"
	for _, form := range []struct {
		name string
		sign func(*contracts.Envelope)
	}{
		{"named by its source_session", func(item *contracts.Envelope) { item.SourceSession = sender }},
		{"stamped with its sender", func(item *contracts.Envelope) {
			item.Sender = &contracts.EnvelopeSender{SessionID: sender}
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			const follower = "ses_low_sent_follower"
			putWakeFollower(t, harness, follower, followedTeamTopic, true)
			handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
			conn := harness.client.Conn
			reports := subscribeWakes(t, conn)
			item := listenerTestEnvelope(followedTeamTopic, "followed-low-from-a-session")
			item.Urgency = "low"
			form.sign(&item)
			ack, err := harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
			if err != nil {
				t.Fatalf("store the session's low message: %v", err)
			}
			handFollowedMessage(t, harness.client, handler, ack.Sequence)
			requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), followedTeamTopic, follower)
		})
	}
}
