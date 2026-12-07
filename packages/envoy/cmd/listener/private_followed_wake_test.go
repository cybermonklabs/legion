package main

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects of TestAFollowedTopicWakeOfAPrivateProjectsMessageIsStoredInItsPrivateForm: PRIV,
// whose key the bucket holds with a value that names followedWakePerson, and PUB, which no key
// names.
const (
	followedWakePriv   = "PRIV"
	followedWakePub    = "PUB"
	followedWakePerson = "member@example.com"
)

// storeFollowerRecord writes sessionID's record into the session bucket through js, as the
// registration of person ("" for none) listing projects, last heard past the gone horizon, as the
// record of a stopped or gone follower stands until the bucket drops it, and waits for harness's
// session cache to answer it (session.SessionRegistry.Get), which followedWakeSees reads.
func storeFollowerRecord(t *testing.T, js natsgo.JetStreamContext, harness listenerDeliveryHarness, sessionID, person string, projects ...string) {
	t.Helper()
	heard := time.Now().Add(-(session.LiveWindow + session.GoneHorizon + 10*time.Minute))
	value, err := json.Marshal(session.SessionEntry{SelfSubscribed: true, UpdatedAt: heard.UnixMilli(), Projects: projects, Person: person})
	if err != nil {
		t.Fatalf("encode %s's record: %v", sessionID, err)
	}
	sessions, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := sessions.Put(sessionID, value); err != nil {
		t.Fatalf("store %s's record: %v", sessionID, err)
	}
	testwait.Eventually(t, "the listener's session cache to hold "+sessionID+"'s record", func() bool {
		entry, err := harness.sessions.Get(sessionID)
		return err == nil && slices.Equal(entry.Projects, projects)
	})
}

// followedWakeFollower is a stopped session that follows a row's topic, with its record, which
// lists projects for person, or with no record when projects is nil.
type followedWakeFollower struct {
	session, person string
	projects        []string
}

// With PRIV's key in envoy_private_projects, a stopped session that follows
// notifications.dispatch.issue.PRIV-1.> and whose record sees PRIV, and a message of PRIV stored
// as private.PRIV.notifications.dispatch.issue.PRIV-1.comment, the listener stores one
// followed_topic report naming that session on private.PRIV.notifications.legion.wake and none on
// notifications.legion.wake (private_project). Of the stopped followers of a second message of
// PRIV, only the one whose record sees PRIV gets a report, on the private lane: one whose record
// lists PRIV for a person PRIV's value does not name, and one whose record lists PUB alone, are no
// recipients of the message and get no report in either form (only_followers_that_see_priv). A
// message of the public project PUB that a stopped session with no record follows raises its
// report on notifications.legion.wake, as on main (public_project). The hub's own user stores each
// message, as Dispatch does, and the listener's durable handler takes it with the subject it was
// stored on, so the durable's own decision (durableNeedsDelivery) reads it before the fan-out
// reports the wake (reportFollowedWakes).
//
// The negative controls are removals, each of which fails a row: the report of the PRIV message
// published on the public wake lane (bus.LegionWakeTopic in place of the lane followedWakeLane
// names) fails private_project and only_followers_that_see_priv; the follower match given the
// stored private subject unread (the durable's store.Registry.AnyStopped given private.PRIV.<S> in
// place of S), after which the durable skips the message and no report is stored at all, fails
// both too; and followedWakeSees answering true for every follower fails
// only_followers_that_see_priv.
func TestAFollowedTopicWakeOfAPrivateProjectsMessageIsStoredInItsPrivateForm(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, rig.projectValue(followedWakePriv, nil, []string{followedWakePerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)

	issue := func(key string) string { return contracts.DispatchIssueTopicPrefix + key + ".comment" }
	privLane := contracts.PrivateSubject(followedWakePriv, bus.LegionWakeTopic)
	report := func(lane, sessionID, topic string) string { return lane + " names " + sessionID + " on " + topic }
	for _, row := range []struct {
		name      string
		followers []followedWakeFollower
		key       string
		private   bool
		want      []string
	}{
		{
			name:      "private_project",
			followers: []followedWakeFollower{{session: "ses_follows_priv", person: followedWakePerson, projects: []string{followedWakePriv}}},
			key:       followedWakePriv + "-1", private: true,
			want: []string{report(privLane, "ses_follows_priv", issue(followedWakePriv+"-1"))},
		},
		{
			name: "only_followers_that_see_priv",
			followers: []followedWakeFollower{
				{session: "ses_sees_priv", person: followedWakePerson, projects: []string{followedWakePriv}},
				{session: "ses_unnamed_in_priv", person: "outsider@example.com", projects: []string{followedWakePriv}},
				{session: "ses_lists_pub_alone", person: followedWakePerson, projects: []string{followedWakePub}},
			},
			key: followedWakePriv + "-2", private: true,
			want: []string{report(privLane, "ses_sees_priv", issue(followedWakePriv+"-2"))},
		},
		{
			name:      "public_project",
			followers: []followedWakeFollower{{session: "ses_follows_pub"}},
			key:       followedWakePub + "-1",
			want:      []string{report(bus.LegionWakeTopic, "ses_follows_pub", issue(followedWakePub+"-1"))},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			topic := issue(row.key)
			for _, follower := range row.followers {
				if follower.projects != nil {
					storeFollowerRecord(t, rig.adminJS, rig.harness, follower.session, follower.person, follower.projects...)
				}
				putWakeFollower(t, rig.harness, follower.session, contracts.DispatchIssueTopicPrefix+row.key+".>", true)
			}
			subject := topic
			if row.private {
				subject = contracts.PrivateSubject(followedWakePriv, topic)
			}
			item := newEnvelope("agent", topic, "a comment the stopped sessions follow")
			ack, err := rig.adminJS.Publish(subject, marshalListenerEnvelope(t, item))
			if err != nil {
				t.Fatalf("store the message on %s: %v", subject, err)
			}
			stored, err := rig.adminJS.GetMsg(bus.Stream, ack.Sequence)
			if err != nil {
				t.Fatalf("read the stored message %d: %v", ack.Sequence, err)
			}
			if stored.Subject != subject {
				t.Fatalf("the message is stored on %s, want %s", stored.Subject, subject)
			}
			rig.harness.handler(&natsgo.Msg{Subject: stored.Subject, Data: stored.Data})

			// The handler returns once every report it raised is stored, so the stream holds them now.
			var reports []string
			for _, message := range rig.storedSince(t, ack.Sequence) {
				var wake followedWakeOnWire
				if json.Unmarshal([]byte(message.item.Payload), &wake) != nil || wake.Kind != followedKindOnWire {
					continue
				}
				reports = append(reports, report(message.subject, wake.Session, wake.Topic))
			}
			if !slices.Equal(reports, row.want) {
				t.Fatalf("followed_topic reports stored = %q, want only %q", reports, row.want)
			}
		})
	}
}

// While the view cannot tell PRIV (it has failed closed), the followers of a message stored in
// PRIV's private form are owed its followed-topic wake by the view's last valid value of PRIV's key
// (privateProjects.owesFollowedWake): a stopped follower whose record lists PRIV for a person that
// value names gets the report, on PRIV's private wake lane, and one whose record lists PRIV for a
// person it does not name gets none. The negative controls are removals of that answer's rule for
// an unknown project: with no record seeing an unknown project, the first follower's report fails;
// with the record's projects alone deciding, the second follower's report fails the row.
func TestAFollowerOfAProjectTheViewCannotTellIsWokenByItsLastValidValue(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, rig.projectValue(followedWakePriv, nil, []string{followedWakePerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)

	const named, unnamed = "ses_unknown_priv_named", "ses_unknown_priv_unnamed"
	key := followedWakePriv + "-5"
	topic := contracts.DispatchIssueTopicPrefix + key + ".comment"
	storeFollowerRecord(t, rig.adminJS, rig.harness, named, followedWakePerson, followedWakePriv)
	storeFollowerRecord(t, rig.adminJS, rig.harness, unnamed, "outsider@example.com", followedWakePriv)
	for _, follower := range []string{named, unnamed} {
		putWakeFollower(t, rig.harness, follower, contracts.DispatchIssueTopicPrefix+key+".>", true)
	}
	rig.failClosed(t)
	requireViewAnswer(t, rig.view, followedWakePriv, projectUnknown, "once the view has failed closed")

	subject := contracts.PrivateSubject(followedWakePriv, topic)
	item := newEnvelope("agent", topic, "a comment the stopped sessions follow while the view cannot tell PRIV")
	ack, err := rig.adminJS.Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the message on %s: %v", subject, err)
	}
	stored, err := rig.adminJS.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the stored message %d: %v", ack.Sequence, err)
	}
	rig.harness.handler(&natsgo.Msg{Subject: stored.Subject, Data: stored.Data})

	// The handler returns once every report it raised is stored, so the stream holds them now.
	var reports []string
	for _, message := range rig.storedSince(t, ack.Sequence) {
		var wake followedWakeOnWire
		if json.Unmarshal([]byte(message.item.Payload), &wake) != nil || wake.Kind != followedKindOnWire {
			continue
		}
		reports = append(reports, message.subject+" names "+wake.Session+" on "+wake.Topic)
	}
	want := []string{contracts.PrivateSubject(followedWakePriv, bus.LegionWakeTopic) + " names " + named + " on " + topic}
	if !slices.Equal(reports, want) {
		t.Fatalf("followed_topic reports stored while the view cannot tell PRIV = %q, want only %q", reports, want)
	}
}
