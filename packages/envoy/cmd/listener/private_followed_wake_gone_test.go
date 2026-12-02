package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// With PRIV's key in envoy_private_projects, a follower of notifications.dispatch.issue.PRIV-<n>.>
// whose session record is gone gets the followed_topic report of a message of PRIV, on PRIV's
// private form of the wake lane and on no public one, as the same follower of a public project's
// topic gets it on notifications.legion.wake
// (TestAFollowedTopicWakeOfAPrivateProjectsMessageIsStoredInItsPrivateForm/public_project). A
// released session has no record by design, and main's followed-topic wake (#6686) is for exactly
// that session, whose released pod it brings back; only PRIV's readers read the private lane, and
// PRIV's daemon wakes only a session whose claim it holds. Two rows reach a follower with no record:
// a stopped interest row whose session left no record (stopped_interest), and a session that
// registered with a broker token listing PRIV, followed the topic and deleted its own registration,
// as a clean stop or the plugin's shutdown does, whose interest row this listener still holds
// (deregistered). A follower whose record exists and does not see PRIV gets none
// (TestAFollowedTopicWakeOfAPrivateProjectsMessageIsStoredInItsPrivateForm/only_followers_that_see_priv).
func TestAFollowerOfAPrivateProjectWhoseRegistrationIsGoneIsWoken(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, privatebucket.NewProject(followedWakePriv, nil, []string{followedWakePerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)

	for _, row := range []struct {
		name, follower, key string
		follow              func(t *testing.T, follower, topic string)
	}{
		{"stopped_interest", "ses_gone_stopped_priv", followedWakePriv + "-3", func(t *testing.T, follower, topic string) {
			putWakeFollower(t, rig.harness, follower, topic, true)
		}},
		{"deregistered", "ses_gone_deregistered_priv", followedWakePriv + "-4", func(t *testing.T, follower, topic string) {
			token := rig.token(follower, followedWakePerson, followedWakePriv)
			rig.register(t, token, follower, topic)
			requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+follower, ""), http.StatusOK, "the deregistration of "+follower)
			testwait.Eventually(t, "the listener to read "+follower+" as gone", func() bool {
				_, state := rig.harness.sessions.Lookup(follower)
				return state == session.Gone
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			topic := contracts.DispatchIssueTopicPrefix + row.key + ".comment"
			row.follow(t, row.follower, contracts.DispatchIssueTopicPrefix+row.key+".>")
			subject := contracts.PrivateSubject(followedWakePriv, topic)
			item := newEnvelope("agent", topic, "a comment the gone session follows")
			ack, err := rig.adminJS.Publish(subject, marshalListenerEnvelope(t, item))
			if err != nil {
				t.Fatalf("store the message on %s: %v", subject, err)
			}
			stored, err := rig.adminJS.GetMsg(bus.Stream, ack.Sequence)
			if err != nil {
				t.Fatalf("read the stored message %d: %v", ack.Sequence, err)
			}
			rig.harness.handler(&natsgo.Msg{Subject: stored.Subject, Data: stored.Data})

			var reports []string
			for _, message := range rig.storedSince(t, ack.Sequence) {
				var wake followedWakeOnWire
				if json.Unmarshal([]byte(message.item.Payload), &wake) != nil || wake.Kind != followedKindOnWire || wake.Session != row.follower {
					continue
				}
				reports = append(reports, message.subject+" names "+wake.Session+" on "+wake.Topic)
			}
			want := []string{contracts.PrivateSubject(followedWakePriv, bus.LegionWakeTopic) + " names " + row.follower + " on " + topic}
			if !slices.Equal(reports, want) {
				t.Fatalf("followed_topic reports stored = %q, want only %q", reports, want)
			}
		})
	}
}
