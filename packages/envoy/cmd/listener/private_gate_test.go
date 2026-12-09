package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

// The projects, people, sessions and roles of the delivery gate's rows. PRIV's key is in the bucket,
// naming gateMember and gateLeaver until person_removed_from_value takes gateLeaver out, and
// gateMember and gateOutsider once bucket_lost_fails_closed creates the bucket again; PUB has no
// key until forged_new_key_fails_closed forges one. gateOutsider is a person PRIV's value never
// names before bucket_lost_fails_closed.
const (
	gatePrivate  = "PRIV"
	gatePublic   = "PUB"
	gateMember   = "member@example.com"
	gateLeaver   = "leaver@example.com"
	gateOutsider = "outsider@example.com"

	gateSender         = "ses_gate_sender"
	gateAllowed        = "ses_gate_allowed"
	gateWitness        = "ses_gate_witness"
	gateOtherProject   = "ses_gate_other_project"
	gateNoToken        = "ses_gate_no_token"
	gateStopped        = "ses_gate_stopped"
	gateLeaverSession  = "ses_gate_leaver"
	gateServiceSession = "ses_gate_service"
	gateNotAdmitted    = "ses_gate_not_admitted"
	gateUnseeing       = "ses_gate_unseeing"
	gateSeeing         = "ses_gate_seeing"
	gateTargetPub      = "ses_gate_target_pub"
	gateTargetOutsider = "ses_gate_target_outsider"
	gateTarget         = "ses_gate_target"
	gateLeftOut        = "ses_gate_left_out"
	gateClaimPub       = "ses_gate_claim_pub"
	gateClaimOutsider  = "ses_gate_claim_outsider"
	gateClaimMember    = "ses_gate_claim_member"
	gateLostHolder     = "ses_gate_lost_holder"
	gateNextHolder     = "ses_gate_next_holder"
	gateOrphanHolder   = "ses_gate_orphan_holder"
	gateOrphanHeir     = "ses_gate_orphan_heir"
	gateNakHolder      = "ses_gate_nak_holder"
	gateNakHeir        = "ses_gate_nak_heir"
	gateFailClosed     = "ses_gate_fail_closed"
	gateForgedOutsider = "ses_gate_forged_outsider"
	gateForgedPub      = "ses_gate_forged_pub"
	gateNewMember      = "ses_gate_new_member"
	gateNewService     = "ses_gate_new_service"

	gateClaimRole = "legion-priv-priv-11-reviewer"
	gateKeptRole  = "legion-priv-priv-12-reviewer"
	gateLostRole  = "legion-priv-priv-14-reviewer"
	// gateOrphanRole is a role of no project, whose messages take the form of the project each
	// names.
	gateOrphanRole = "gate-orphan"
	gateTeamTopic  = "notifications.team.gate-fail-closed"
	// gateNotice is a Legion notice of PRIV, which only the publish route stores (in PRIV's form
	// while PRIV's key stands) and no session follows: the rows that read the publish route's
	// answer to a message of a project publish it.
	gateNotice = "notifications.legion.priv.PRIV-30"

	// gateQuiet is how long a row watches for a frame that must not come. A frame the relay sends
	// reaches its stand-in within milliseconds of its store, and each row that waits this long for
	// nothing has first watched a frame of the same publish, or a later one, reach a session.
	gateQuiet = 1500 * time.Millisecond
)

// gateTopic is the topic row n's sessions follow: an issue of PRIV in the old form, as a session
// registers it.
func gateTopic(n int) string {
	return fmt.Sprintf("notifications.dispatch.issue.PRIV-%d.>", n)
}

// gateEvent is the subject of an event of row n's issue, in the new form Dispatch names it in;
// Dispatch's outbox stores it as private.PRIV.<gateEvent(n)> while PRIV's key stands (storeEvent).
func gateEvent(n int) string {
	return fmt.Sprintf("notifications.dispatch.issue.PRIV.PRIV-%d.comment.created", n)
}

// A frame of private.PRIV. reaches only a session this listener admitted whose verified token
// lists PRIV and whose person PRIV's value names, and it names the public subject in
// Envoy-Subject; the fan-out, the send route, the session consumer
// filters, the role holder and the relay hold to the same rule, the relay holds private frames,
// unacknowledged, while the view of envoy_private_projects has failed closed, and no forged value
// widens anything. Each row, on one listener whose user holds the private form's grant
// (listenerPrivateGrant):
//
//   - allowed_session: a session whose token lists PRIV and whose person PRIV's value names follows
//     a private filter of its topic and takes the frame, with Envoy-Subject the public topic;
//   - token_lists_other_project, no_broker_token: a session whose token lists only PUB, and one that
//     presented no broker token, take no frame and hold no private filter, while a session that
//     sees PRIV takes the frame of the same publish; and a frame of PRIV that a filter holding
//     PRIV's form lets through (holdPrivateFilter) the relay itself acknowledges undelivered;
//   - token_stopped_listing: after a registration whose token lists only PUB, the session's filters
//     lose PRIV and its next frame of PRIV does not come, and one a filter still holding PRIV's form
//     lets through the relay itself acknowledges undelivered;
//   - person_removed_from_value: a put of PRIV's value without the session's person stops its frames
//     at once: the relay itself acknowledges undelivered the next one, which the consumer, its
//     refilter held, still filters on; and its filters lose PRIV, with no new registration;
//   - token_names_no_person: a service token that lists PRIV takes the frame;
//   - not_admitted_on_this_replica: a session whose admission this listener forgot, as a restart
//     forgets every one, takes no frame of PRIV while its consumer holds it: the relay gives it back
//     unacknowledged and the consumer delivers it again (requireHeld); and it takes the frame once
//     it registers again;
//   - fanout_skips_unseeing_follower: the listener's durable fans a message of PRIV out to the
//     follower that sees PRIV, whose refusal it reports in PRIV's form, and counts nothing of, and
//     reports nothing to, a follower that does not; the recipients a publish answer counts for
//     PRIV's topic (recipientCounts) are the follower that sees PRIV alone;
//   - send_refused_403: a send naming PRIV to a session whose token does not list PRIV, or whose
//     person PRIV's value does not name, is answered 403, and to one that sees PRIV 200; the
//     registry's record of a session names its person, and GET /v1/sessions names none;
//   - private_topic_left_out: a registration naming private.PRIV.notifications.dispatch.> is told
//     the topic was left out, and neither its filter nor its row holds it, while the session's own
//     private filters come from its admission;
//   - role_claim_refused: a claim of a role of PRIV is answered 403 role_not_in_project for a session
//     whose token does not list PRIV and for one whose person PRIV's value does not name;
//   - role_message_kept: a role message of PRIV whose holder's token stopped listing PRIV is kept for
//     the next holder, not forwarded to the holder, and drained to the next holder that sees PRIV;
//     a message of PRIV to a role of no project is kept, not forwarded to a live holder that does
//     not see PRIV, and drained to the next holder that does; and a role message of PRIV forwarded
//     to a holder that refuses it until its token stops listing PRIV is copied to the role's kept
//     lane in PRIV's form, reaches that holder no more, and reaches the next holder that sees PRIV;
//   - fail_closed_holds_frames: with the probe's answers held and the view's clock moved past
//     privatebucket.FailClosedAfter, a publish of PRIV is 503, and to a session whose token
//     lists PRIV and names no person (a token that names a person has every frame held while the
//     view cannot tell who is limited) the frames of PRIV the stream stores are held
//     unacknowledged while a team frame is relayed, and once the view is confirmed again each
//     held frame is relayed once and a publish of PRIV is 200;
//   - forged_project_value: a value shaped as a JetStream API answer on PRIV's key changes no
//     delivery, and the relay itself acknowledges undelivered the frame of PRIV that a filter
//     holding PRIV's form lets through to an outsider and to a session whose token lists only PUB;
//   - forged_new_key_fails_closed: a value that is no record on PUB's key, which has no valid
//     value, makes PUB answer unknown: its next publish is 503 and stored in neither form, each
//     session whose token lists PUB filters on PUB's private form, and a message of PUB, which the
//     relay holds unacknowledged (requireHeld), reaches neither a session of a person nor a service;
//   - bucket_lost_fails_closed: the hub loses the bucket while the view holds PRIV's key, and the
//     view fails closed rather than read no project as private: a publish of PRIV is 503 and the
//     stream stores it in neither form, and no person's limitation can be told; once the bucket is
//     created again with PRIV's key, naming gateMember and gateOutsider, the view takes that value
//     and is current, and a publish of PRIV is 200 and stored in PRIV's form;
//   - empty_bucket_lost_reads_missing: a bucket the view holds no key of, which holds the empty key
//     list alone, that the hub loses reads as one that does not exist: the view is current, and a
//     publish of PUB is 200 and stored in the public form;
//   - recreated_empty_keeps_the_lost_keys: the hub loses the bucket while the view holds PRIV's
//     key, and the bucket is created again holding the empty key list alone, as Dispatch's
//     reconcile creates it once PRIV is public: once the view has read the new bucket whole it is
//     current again, and PRIV, whose key it carries from the lost bucket, answers unknown, so a
//     publish of PRIV is 503 and stored in neither form; one privatebucket.ReconcileEvery later on
//     the view's clock, with still no key of PRIV and a key list that leaves it out, it answers
//     PRIV public.
//
// The messages of PRIV the sessions follow are issue events, which Dispatch's outbox, not a
// listener route, stores (storeEvent); the publish route's answers are read on a Legion notice of
// the project (gateNotice), which no session follows.
func TestListenerDeliversPrivatePrefixOnlyToAllowedTokens(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true, knownSessions: true})
	revision := rig.putValue(t, rig.projectValue(gatePrivate, nil, []string{gateMember, gateLeaver}))
	rig.startView(t)
	rig.awaitApplied(t, revision)

	senderToken := rig.token(gateSender, gateMember, gatePrivate, gatePublic)
	publish := func(t *testing.T, topic, message string) string {
		t.Helper()
		answer := rig.post(t, senderToken, "/v1/messages/publish", publishFields(gateSender, topic, message))
		requireStatus(t, answer, http.StatusOK, "a publish to "+topic)
		return eventOf(t, answer)
	}
	// storeEventAt stores an event of row n's issue of PRIV as Dispatch's outbox stores one while
	// PRIV's key stands, in PRIV's form, and returns its event id and the sequence it is stored at.
	storeEventAt := func(t *testing.T, n int, message string) (string, uint64) {
		t.Helper()
		item := newEnvelope("agent", gateEvent(n), message)
		return item.EventID, storeAsDispatch(t, rig, contracts.PrivateSubject(gatePrivate, gateEvent(n)), item)
	}
	// storeEvent is storeEventAt's event id.
	storeEvent := func(t *testing.T, n int, message string) string {
		t.Helper()
		event, _ := storeEventAt(t, n, message)
		return event
	}
	// requireDropped stores an event of row n's issue of PRIV while s's consumer filters on its
	// private form (holdPrivateFilter), and fails the test unless the relay itself withholds it
	// from s, acknowledged undelivered (dropPrivateFrame).
	requireDropped := func(t *testing.T, s *privateSession, n int, message string) {
		t.Helper()
		from := rig.harness.logs.Len()
		rig.requireWithheld(t, s, relayDroppedLine, from, contracts.PrivateSubject(gatePrivate, gateEvent(n)), storeEvent(t, n, message))
	}
	allowed := rig.startSession(t, rig.token(gateAllowed, gateMember, gatePrivate), gateAllowed, gateTopic(1))
	witness := rig.startSession(t, rig.token(gateWitness, gateMember, gatePrivate), gateWitness, gateTopic(2), gateTopic(3))

	t.Run("allowed_session", func(t *testing.T) {
		requirePrivateFilter(t, rig, gateAllowed, gateTopic(1))
		event := storeEvent(t, 1, "an event of PRIV to a session that sees PRIV")
		if subject := envoySubject(allowed.awaitFrame(t, event)); subject != gateEvent(1) {
			t.Fatalf("the frame of a message of PRIV names %q in Envoy-Subject, want the public %s", subject, gateEvent(1))
		}
	})

	t.Run("token_lists_other_project", func(t *testing.T) {
		requirePrivateFilter(t, rig, gateWitness, gateTopic(2))
		other := rig.startSession(t, rig.token(gateOtherProject, gateMember, gatePublic), gateOtherProject, gateTopic(2))
		requireNoPrivateFilter(t, rig, gateOtherProject)
		event := storeEvent(t, 2, "an event of PRIV to a follower whose token lists only PUB")
		witness.awaitFrame(t, event)
		other.requireNoFrame(t, event, gateQuiet)
		// The relay itself withholds a frame of PRIV that the consumer's filter lets through.
		release := rig.holdPrivateFilter(t, gateOtherProject, gatePrivate, gateTopic(2))
		requireDropped(t, other, 2, "an event of PRIV that the consumer of a follower whose token lists only PUB filters on")
		release()
	})

	t.Run("no_broker_token", func(t *testing.T) {
		requirePrivateFilter(t, rig, gateWitness, gateTopic(3))
		bare := rig.startOpenSession(t, gateNoToken, gateTopic(3))
		requireNoPrivateFilter(t, rig, gateNoToken)
		event := storeEvent(t, 3, "an event of PRIV to a follower with no broker token")
		witness.awaitFrame(t, event)
		bare.requireNoFrame(t, event, gateQuiet)
		release := rig.holdPrivateFilter(t, gateNoToken, gatePrivate, gateTopic(3))
		requireDropped(t, bare, 3, "an event of PRIV that the consumer of a follower with no broker token filters on")
		release()
	})

	t.Run("token_stopped_listing", func(t *testing.T) {
		stopped := rig.startSession(t, rig.token(gateStopped, gateMember, gatePrivate), gateStopped, gateTopic(4))
		requirePrivateFilter(t, rig, gateStopped, gateTopic(4))
		stopped.awaitFrame(t, storeEvent(t, 4, "an event of PRIV while the session's token lists PRIV"))
		rig.register(t, rig.namedToken(gateStopped, gateMember, gatePublic), gateStopped, gateTopic(4))
		requireNoPrivateFilter(t, rig, gateStopped)
		stopped.requireNoFrame(t, storeEvent(t, 4, "an event of PRIV once the session's token lists only PUB"), gateQuiet)
		// A filter that still holds PRIV's form, as one written before this registration does,
		// lets the next frame of PRIV through to the relay, which withholds it.
		release := rig.holdPrivateFilter(t, gateStopped, gatePrivate, gateTopic(4))
		requireDropped(t, stopped, 4, "an event of PRIV that the consumer filters on once the session's token lists only PUB")
		release()
	})

	t.Run("person_removed_from_value", func(t *testing.T) {
		leaver := rig.startSession(t, rig.token(gateLeaverSession, gateLeaver, gatePrivate), gateLeaverSession, gateTopic(5))
		requirePrivateFilter(t, rig, gateLeaverSession, gateTopic(5))
		leaver.awaitFrame(t, storeEvent(t, 5, "an event of PRIV while PRIV's value names the session's person"))
		// The refilter the put starts is held at the session's lock, so the consumer still filters
		// on PRIV's form when the event is stored: the relay's own check of the view stops the
		// frame. Once the lock is let go, the refilter takes PRIV's form away.
		release := rig.holdPrivateFilter(t, gateLeaverSession, gatePrivate, gateTopic(5))
		rig.awaitApplied(t, rig.putValue(t, rig.projectValue(gatePrivate, nil, []string{gateMember})))
		requireDropped(t, leaver, 5, "an event of PRIV once PRIV's value no longer names the session's person")
		release()
		testwait.Eventually(t, "the leaver's consumer filters to lose PRIV", func() bool { return !hasPrivateFilter(rig.filters(t, gateLeaverSession)) })
	})

	t.Run("token_names_no_person", func(t *testing.T) {
		service := rig.startSession(t, rig.token(gateServiceSession, "", gatePrivate), gateServiceSession, gateTopic(6))
		requirePrivateFilter(t, rig, gateServiceSession, gateTopic(6))
		service.awaitFrame(t, storeEvent(t, 6, "an event of PRIV to a service whose token lists PRIV"))
	})

	t.Run("not_admitted_on_this_replica", func(t *testing.T) {
		token := rig.token(gateNotAdmitted, gateMember, gatePrivate)
		session := rig.startSession(t, token, gateNotAdmitted, gateTopic(7))
		requirePrivateFilter(t, rig, gateNotAdmitted, gateTopic(7))
		// The listener forgets the session's admission, as a restart forgets every admission: the
		// session's record and its consumer, filtered on PRIV's form, stand.
		rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(sessionID string) bool { return sessionID == gateNotAdmitted })
		event, seq := storeEventAt(t, 7, "an event of PRIV to a session this listener has not admitted")
		rig.requireHeld(t, session, seq, event)
		rig.register(t, token, gateNotAdmitted, gateTopic(7))
		session.awaitFrame(t, event)
	})

	t.Run("fanout_skips_unseeing_follower", func(t *testing.T) {
		unseeing := rig.startSession(t, rig.token(gateUnseeing, gateMember, gatePublic), gateUnseeing, gateTopic(8))
		seeing := rig.startSession(t, rig.token(gateSeeing, gateMember, gatePrivate), gateSeeing, gateTopic(8))
		// The seeing follower's record names a consumer start past every message the stream will
		// hold, so the listener's durable reads its consumer as holding none of them and fans the
		// message out (durableNeedsDelivery); its own consumer holds the message all the same.
		entry, err := rig.harness.sessions.Get(gateSeeing)
		if err != nil {
			t.Fatalf("read the record of %s: %v", gateSeeing, err)
		}
		entry.ConsumerStart = 1 << 40
		if err := rig.harness.sessions.Put(gateSeeing, entry); err != nil {
			t.Fatalf("write the record of %s: %v", gateSeeing, err)
		}
		testwait.Eventually(t, "the cached record of "+gateSeeing+" to name its consumer start", func() bool {
			cached, err := rig.harness.sessions.Get(gateSeeing)
			return err == nil && cached.ConsumerStart == 1<<40
		})
		private := contracts.PrivateSubject(gatePrivate, gateEvent(8))
		logs := rig.bindDurable(t, "gate-fanout", private)
		// The recipients a publish answer names for PRIV's topic (recipientCounts, which the publish
		// route answers with): the follower that sees PRIV, and not the one that does not. The
		// publish route refuses Dispatch's lane, the one family a session follows that names a
		// project, so the count is read where the route reads it.
		testwait.Eventually(t, "the known-session store to open", rig.deps.known.Opened)
		answer := rig.deps.topicAnswer(gateEvent(8))
		recipients, connected := recipientCounts(t.Context(), rig.deps, gateEvent(8), gateSender, answer, rig.deps.client.PublishTakesJetStream(t.Context(), answer.form(gateEvent(8))))
		if recipients == nil || *recipients != 1 || connected == nil || *connected != 1 {
			t.Fatalf("a publish to %s counts recipients %s and connected %s; want 1 and 1, the follower that sees PRIV alone", gateEvent(8), countOf(recipients), countOf(connected))
		}
		// The exception lane of an issue topic travels over core NATS in either form, as no
		// stream subject captures it (publishOn), so the row hears it there.
		exceptions := rig.watchCore(t, bus.ExceptionTopicPrefix+">", contracts.PrivateSubject("*", bus.ExceptionTopicPrefix+">"))
		// A delivery mode neither follower advertises is a refusal of each follower the fan-out
		// weighs, which it reports with a delivery exception.
		item := newEnvelope("agent", gateEvent(8), "a message of PRIV in a delivery mode neither follower advertises")
		item.Payload = `{"delivery":{"mode":"steer"}}`
		stored := storeAsDispatch(t, rig, private, item)
		awaitDurableState(t, rig.harness.client, "gate-fanout", 0, stored)
		want := contracts.PrivateSubject(gatePrivate, bus.ExceptionSubject(gateEvent(8)))
		var seeingOn []string
		for _, message := range exceptions.heard(gateQuiet) {
			if exceptionNames(message.Data, item.EventID, gateUnseeing) {
				t.Fatalf("the fan-out reported a delivery exception to %s, which does not see PRIV, on %s", gateUnseeing, message.Subject)
			}
			if exceptionNames(message.Data, item.EventID, gateSeeing) {
				seeingOn = append(seeingOn, message.Subject)
			}
		}
		if len(seeingOn) != 1 || seeingOn[0] != want {
			t.Fatalf("the fan-out reported the refusal of %s, which sees PRIV, on %v; want once, on %s", gateSeeing, seeingOn, want)
		}
		if strings.Contains(logs.String(), gateUnseeing) {
			t.Fatalf("the fan-out weighed %s, which does not see PRIV, as a recipient:\n%s", gateUnseeing, logs.String())
		}
		seeing.awaitFrame(t, item.EventID)
		unseeing.requireNoFrame(t, item.EventID, gateQuiet)
	})

	t.Run("send_refused_403", func(t *testing.T) {
		for _, target := range []struct{ session, person, project string }{
			{gateTargetPub, gateMember, gatePublic},
			{gateTargetOutsider, gateOutsider, gatePrivate},
			{gateTarget, gateMember, gatePrivate},
		} {
			rig.register(t, rig.token(target.session, target.person, target.project), target.session)
		}
		for _, target := range []string{gateTargetPub, gateTargetOutsider} {
			answer := rig.post(t, senderToken, "/v1/messages/send", sendFields(gateSender, target, "a send naming PRIV to a session that does not see PRIV", gatePrivate))
			requireStatus(t, answer, http.StatusForbidden, "a send naming PRIV to "+target)
			var refusal listenerwire.EdgeRefusal
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Reason != edgeSessionNotInProject {
				t.Fatalf("the send naming PRIV to %s was refused %s (%v), want reason %s", target, answer.Body.String(), err, edgeSessionNotInProject)
			}
		}
		requireStatus(t, rig.post(t, senderToken, "/v1/messages/send", sendFields(gateSender, gateTarget, "a send naming PRIV to a session that sees PRIV", gatePrivate)),
			http.StatusOK, "a send naming PRIV to "+gateTarget)

		entry, err := rig.harness.sessions.Get(gateTarget)
		if err != nil {
			t.Fatalf("read the record of %s: %v", gateTarget, err)
		}
		if record, _ := json.Marshal(entry); !strings.Contains(string(record), `"person":"`+gateMember+`"`) {
			t.Fatalf("the registry's record of %s names no person: %s", gateTarget, record)
		}
		list := rig.call(t, http.MethodGet, senderToken, "/v1/sessions", "")
		requireStatus(t, list, http.StatusOK, "GET /v1/sessions")
		if !strings.Contains(list.Body.String(), gateTarget) {
			t.Fatalf("GET /v1/sessions does not list %s: %s", gateTarget, list.Body.String())
		}
		if strings.Contains(list.Body.String(), `"person"`) {
			t.Fatalf("GET /v1/sessions names a session's person: %s", list.Body.String())
		}
	})

	t.Run("private_topic_left_out", func(t *testing.T) {
		privateTopic := contracts.PrivateSubject(gatePrivate, "notifications.dispatch.>")
		token := rig.token(gateLeftOut, gateMember, gatePrivate)
		answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(gateLeftOut, "epoch-1", gateTopic(10), privateTopic))
		requireStatus(t, answer, http.StatusOK, "a registration naming "+privateTopic)
		var registered listenerwire.SubscribeResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
			t.Fatalf("decode the registration's answer %s: %v", answer.Body.String(), err)
		}
		if !slices.ContainsFunc(registered.Warnings, func(warning string) bool { return strings.HasPrefix(warning, privateTopic+" was not registered") }) {
			t.Fatalf("the registration naming %s was not told it was left out: %v", privateTopic, registered.Warnings)
		}
		filters := rig.filters(t, gateLeftOut)
		for _, filter := range filters {
			if bus.SubjectContains(filter, privateTopic) || strings.HasPrefix(filter, contracts.PrivateSubject(gatePrivate, privateTopic)) {
				t.Fatalf("the consumer of %s filters on %s, from the private-form topic its registration named: %v", gateLeftOut, filter, filters)
			}
		}
		// Its private filters are the admission's alone: PRIV's form of the topic it follows and
		// of its own agent subject.
		requirePrivateFilter(t, rig, gateLeftOut, gateTopic(10))
		row, err := rig.harness.registry.Get(context.Background(), gateLeftOut)
		if err != nil {
			t.Fatalf("read the interest row of %s: %v", gateLeftOut, err)
		}
		if slices.Contains(row.Topics, privateTopic) {
			t.Fatalf("the interest row of %s holds %s: %v", gateLeftOut, privateTopic, row.Topics)
		}
	})

	t.Run("role_claim_refused", func(t *testing.T) {
		for _, claimant := range []struct{ session, person, project string }{
			{gateClaimPub, gateMember, gatePublic},
			{gateClaimOutsider, gateOutsider, gatePrivate},
		} {
			token := rig.token(claimant.session, claimant.person, claimant.project)
			rig.register(t, token, claimant.session)
			answer := rig.post(t, token, "/v1/roles/set", map[string]any{"session_id": claimant.session, "role": gateClaimRole})
			requireStatus(t, answer, http.StatusForbidden, claimant.session+"'s claim of "+gateClaimRole)
			var refusal listenerwire.EdgeRefusal
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Reason != edgeRoleNotInProject {
				t.Fatalf("%s's claim of %s was refused %s (%v), want reason %s", claimant.session, gateClaimRole, answer.Body.String(), err, edgeRoleNotInProject)
			}
		}
		memberToken := rig.token(gateClaimMember, gateMember, gatePrivate)
		rig.register(t, memberToken, gateClaimMember)
		rig.claim(t, memberToken, gateClaimMember, gateClaimRole, "")
	})

	t.Run("role_message_kept", func(t *testing.T) {
		roleTopic := contracts.RoleTopicPrefix + gateKeptRole
		holderToken := rig.token(gateLostHolder, gateMember, gatePrivate)
		lost := rig.startSession(t, holderToken, gateLostHolder)
		rig.claim(t, holderToken, gateLostHolder, gateKeptRole, "")
		rig.register(t, rig.namedToken(gateLostHolder, gateMember, gatePublic), gateLostHolder)

		before := rig.lastSeq(t)
		answer := rig.post(t, senderToken, "/v1/messages/publish", publishFields(gateSender, roleTopic, "a role message of PRIV whose holder no longer sees PRIV"))
		requireStatus(t, answer, http.StatusAccepted, "a role message of PRIV whose holder no longer sees PRIV")
		event := eventOf(t, answer)
		keptSubject := contracts.PrivateSubject(gatePrivate, bus.KeptRoleSubject(gateKeptRole))
		requireStoredOn(t, rig, before, "the kept copy", func(message privateRigStored) bool {
			return message.item.EventID == event && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
		}, keptSubject)

		nextToken := rig.token(gateNextHolder, gateMember, gatePrivate)
		next := rig.startSession(t, nextToken, gateNextHolder)
		rig.claim(t, nextToken, gateNextHolder, gateKeptRole, "")
		requireForwardStored(t, rig, before, "the kept copy's forward to the next holder", event, agentIn(gatePrivate, gateNextHolder), roleTopic)
		next.awaitFrame(t, event)
		lost.requireNoFrame(t, event, gateQuiet)

		// A message of PRIV to a role of no project, which Dispatch sends on the private role lane:
		// its kept copy, in PRIV's form, is forwarded to no live holder that does not see PRIV and
		// waits on the lane for one that does.
		orphanToken := rig.token(gateOrphanHolder, gateMember, gatePublic)
		orphan := rig.startSession(t, orphanToken, gateOrphanHolder)
		rig.claim(t, orphanToken, gateOrphanHolder, gateOrphanRole, "")
		before = rig.lastSeq(t)
		orphanItem := sendOnPrivateRoleLane(t, rig, gateOrphanRole, "a message of PRIV to a role of no project whose holder does not see PRIV")
		requireStoredOn(t, rig, before, "the kept copy of a message of PRIV to a role of no project", func(message privateRigStored) bool {
			return message.item.EventID == orphanItem.EventID && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
		}, contracts.PrivateSubject(gatePrivate, bus.KeptRoleSubject(gateOrphanRole)))
		orphan.requireNoFrame(t, orphanItem.EventID, gateQuiet)
		requireNoForward(t, rig, before, "a message of PRIV to a role of no project whose holder does not see PRIV", orphanItem.EventID)
		heirToken := rig.token(gateOrphanHeir, gateMember, gatePrivate)
		heir := rig.startSession(t, heirToken, gateOrphanHeir)
		rig.claim(t, heirToken, gateOrphanHeir, gateOrphanRole, "")
		requireForwardStored(t, rig, before, "the kept copy's forward to a holder of the role that sees PRIV", orphanItem.EventID, agentIn(gatePrivate, gateOrphanHeir), orphanItem.Topic)
		heir.awaitFrame(t, orphanItem.EventID)

		// A role message of PRIV forwarded to a holder that sees PRIV, which refuses its frame (nak)
		// until its token stops listing PRIV: the relay then copies the frame to the role's kept lane
		// in PRIV's form rather than drop it, the holder is sent it no more, and the role's next
		// holder that sees PRIV gets it.
		nakToken := rig.token(gateNakHolder, gateMember, gatePrivate)
		refusing := &privateSession{id: gateNakHolder, token: nakToken, standIn: startSessionStandIn(t, rig.adminURL, gateNakHolder, answerNak)}
		rig.register(t, nakToken, gateNakHolder)
		rig.claim(t, nakToken, gateNakHolder, gateLostRole, "")
		before = rig.lastSeq(t)
		lostTopic := contracts.RoleTopicPrefix + gateLostRole
		forwarded := rig.post(t, senderToken, "/v1/messages/publish", publishFields(gateSender, lostTopic, "a role message of PRIV its holder refuses until it no longer sees PRIV"))
		requireStatus(t, forwarded, http.StatusOK, "a role message of PRIV to a holder that sees PRIV")
		lostEvent := eventOf(t, forwarded)
		requireForwardStored(t, rig, before, "the forward to the holder that sees PRIV", lostEvent, agentIn(gatePrivate, gateNakHolder), lostTopic)
		refusing.awaitFrame(t, lostEvent)
		rig.register(t, rig.namedToken(gateNakHolder, gateMember, gatePublic), gateNakHolder)
		keptLost := contracts.PrivateSubject(gatePrivate, bus.KeptRoleSubject(gateLostRole))
		testwait.Eventually(t, "the refused forward copied to the role's kept lane in PRIV's form", func() bool {
			return slices.ContainsFunc(rig.storedSince(t, before), func(message privateRigStored) bool {
				return message.item.EventID == lostEvent && message.subject == keptLost
			})
		})
		took := refusing.framesOf(lostEvent, 0)
		if again := refusing.framesOf(lostEvent, gateQuiet); again != took {
			t.Fatalf("the holder whose token stopped listing PRIV was sent %d more frames of %s after its copy was kept", again-took, lostEvent)
		}
		nakHeirToken := rig.token(gateNakHeir, gateMember, gatePrivate)
		nakHeir := rig.startSession(t, nakHeirToken, gateNakHeir)
		rig.claim(t, nakHeirToken, gateNakHeir, gateLostRole, "")
		nakHeir.awaitFrame(t, lostEvent)
	})

	t.Run("fail_closed_holds_frames", func(t *testing.T) {
		held := rig.startSession(t, rig.token(gateFailClosed, "", gatePrivate), gateFailClosed, gateTopic(13), gateTeamTopic)
		requirePrivateFilter(t, rig, gateFailClosed, gateTopic(13))
		release := rig.failClosed(t)

		refused := rig.post(t, senderToken, "/v1/messages/publish", publishFields(gateSender, gateNotice, "a publish of PRIV with the view failed closed"))
		requireStatus(t, refused, http.StatusServiceUnavailable, "a publish of PRIV with the view failed closed")
		if code := answerCode(refused); code != privateProjectsUnconfirmedCode {
			t.Fatalf("a publish of PRIV with the view failed closed answered code %q, want %q", code, privateProjectsUnconfirmedCode)
		}
		private := contracts.PrivateSubject(gatePrivate, gateEvent(13))
		first := newEnvelope("agent", gateEvent(13), "the first message of PRIV the stream stores while the view has failed closed")
		second := newEnvelope("agent", gateEvent(13), "the second message of PRIV the stream stores while the view has failed closed")
		firstSeq := storeAsDispatch(t, rig, private, first)
		storeAsDispatch(t, rig, private, second)
		// A team frame stored after both is relayed while they are held.
		held.awaitFrame(t, publish(t, gateTeamTopic, "a team publish while the view has failed closed"))
		held.requireNoFrame(t, first.EventID, gateQuiet)
		held.requireNoFrame(t, second.EventID, 0)
		info, err := rig.consumers.Info(context.Background(), gateFailClosed)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", gateFailClosed, err)
		}
		if info.AckFloor.Stream >= firstSeq {
			t.Fatalf("the consumer of %s acknowledged through sequence %d with the view failed closed, past the held message at %d", gateFailClosed, info.AckFloor.Stream, firstSeq)
		}

		release()
		rig.awaitCurrent(t)
		held.awaitFrame(t, first.EventID)
		held.awaitFrame(t, second.EventID)
		for _, event := range []string{first.EventID, second.EventID} {
			if took := held.framesOf(event, gateQuiet); took != 1 {
				t.Fatalf("session %s took %d frames of the held event %s once the view was confirmed again, want 1", gateFailClosed, took, event)
			}
		}
		publish(t, gateNotice, "a publish of PRIV once the view is confirmed again")
		held.awaitFrame(t, storeEvent(t, 13, "an event of PRIV once the view is confirmed again"))
	})

	t.Run("forged_project_value", func(t *testing.T) {
		outsider := rig.startSession(t, rig.token(gateForgedOutsider, gateOutsider, gatePrivate), gateForgedOutsider, gateTopic(1))
		pub := rig.startSession(t, rig.token(gateForgedPub, gateMember, gatePublic), gateForgedPub, gateTopic(1))
		rig.awaitApplied(t, rig.forgeValue(t, gatePrivate, []byte(forgedValue)))
		requirePrivateFilter(t, rig, gateAllowed, gateTopic(1))
		event := storeEvent(t, 1, "an event of PRIV once a forged value stands on PRIV's key")
		allowed.awaitFrame(t, event)
		outsider.requireNoFrame(t, event, gateQuiet)
		pub.requireNoFrame(t, event, 0)
		requireNoPrivateFilter(t, rig, gateForgedOutsider)
		requireNoPrivateFilter(t, rig, gateForgedPub)
		// The relay itself withholds from both a frame of PRIV that their consumers' filters let
		// through.
		releaseOutsider := rig.holdPrivateFilter(t, gateForgedOutsider, gatePrivate, gateTopic(1))
		releasePub := rig.holdPrivateFilter(t, gateForgedPub, gatePrivate, gateTopic(1))
		from := rig.harness.logs.Len()
		withheld := storeEvent(t, 1, "an event of PRIV that the consumers of an outsider and of a follower whose token lists only PUB filter on")
		for _, s := range []*privateSession{outsider, pub} {
			rig.requireWithheld(t, s, relayDroppedLine, from, contracts.PrivateSubject(gatePrivate, gateEvent(1)), withheld)
		}
		releaseOutsider()
		releasePub()
	})

	t.Run("forged_new_key_fails_closed", func(t *testing.T) {
		const notice = "notifications.legion.pub.PUB-20"
		const followed, issueEvent = "notifications.dispatch.issue.PUB-20.>", "notifications.dispatch.issue.PUB.PUB-20.comment.created"
		member := rig.startSession(t, rig.token(gateNewMember, gateMember, gatePublic), gateNewMember, followed)
		service := rig.startSession(t, rig.token(gateNewService, "", gatePublic), gateNewService, followed)
		rig.awaitApplied(t, rig.forgeValue(t, gatePublic, []byte(`{"project":"PUB","people":["member@example.com"]}`)))
		before := rig.lastSeq(t)
		refused := rig.post(t, senderToken, "/v1/messages/publish", publishFields(gateSender, notice, "a publish of PUB once a value that is no record stands on PUB's key"))
		requireStatus(t, refused, http.StatusServiceUnavailable, "a publish of PUB once a value that is no record stands on PUB's key")
		if code := answerCode(refused); code != privateProjectsUnconfirmedCode {
			t.Fatalf("a publish of PUB with no valid value on its key answered code %q, want %q", code, privateProjectsUnconfirmedCode)
		}
		if stored := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return item.Topic == notice }); len(stored) != 0 {
			t.Fatalf("the refused publish of PUB was stored on %v, want nothing in either form", stored)
		}
		// PUB answers unknown, so each session whose token lists it filters on its private form
		// (the refilter of the forged put gives it, restarting the consumer at the key's time), and
		// the relay holds a message of PUB's private form, unacknowledged, rather than a filter
		// passing over it for good.
		for _, session := range []string{gateNewMember, gateNewService} {
			rig.awaitConsumer(t, "the consumer of "+session+" to filter on PUB's private form", session, func(info *jetstream.ConsumerInfo) bool {
				return slices.Contains(consumerFilters(info), contracts.PrivateSubject(gatePublic, followed))
			})
		}
		item := newEnvelope("agent", issueEvent, "an event of PUB once a value that is no record stands on PUB's key")
		seq := storeAsDispatch(t, rig, contracts.PrivateSubject(gatePublic, issueEvent), item)
		rig.requireHeld(t, member, seq, item.EventID)
		rig.requireHeld(t, service, seq, item.EventID)
	})

	t.Run("bucket_lost_fails_closed", func(t *testing.T) {
		rig.awaitCurrent(t)
		if err := rig.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
			t.Fatalf("delete the bucket: %v", err)
		}
		testwait.Eventually(t, "the view to end its watch of the deleted bucket", func() bool {
			rig.view.mu.Lock()
			defer rig.view.mu.Unlock()
			return rig.view.watcher == nil
		})
		before := rig.lastSeq(t)
		refused := rig.post(t, senderToken, "/v1/messages/publish", publishFields(gateSender, gateNotice, "a publish of PRIV with the bucket lost"))
		requireStatus(t, refused, http.StatusServiceUnavailable, "a publish of PRIV with the bucket lost")
		if code := answerCode(refused); code != privateProjectsUnconfirmedCode {
			t.Fatalf("a publish of PRIV with the bucket lost answered code %q, want %q", code, privateProjectsUnconfirmedCode)
		}
		if stored := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return item.Topic == gateNotice }); len(stored) != 0 {
			t.Fatalf("the refused publish of PRIV with the bucket lost was stored on %v, want nothing in either form", stored)
		}
		if limit := rig.view.limitation(gateMember, []string{gatePrivate}); limit.state != limitUnknown {
			t.Fatalf("the view that lost its bucket answers %s's limitation %d, want it unknown", gateMember, limit.state)
		}

		rig.createBucket(t)
		rig.putValue(t, rig.projectValue(gatePrivate, nil, []string{gateMember, gateOutsider}))
		testwait.Eventually(t, "the view to be current with the recreated bucket's value of PRIV", func() bool {
			return rig.view.project(gatePrivate).seenBy([]string{gatePrivate}, gateOutsider)
		})
		if limit := rig.view.limitation(gateMember, []string{gatePrivate}); limit.state != limitNone {
			t.Fatalf("the view answers %s's limitation %d once the bucket answers again, want no one limited", gateMember, limit.state)
		}
		before = rig.lastSeq(t)
		event := publish(t, gateNotice, "a publish of PRIV once the bucket answers again")
		requireTopicStoredOnce(t, rig, before, "a publish of PRIV once the bucket answers again", event, contracts.PrivateSubject(gatePrivate, gateNotice), gateNotice)
	})

	t.Run("empty_bucket_lost_reads_missing", func(t *testing.T) {
		kv := rig.openOrCreateBucket(t)
		keys, err := kv.Keys()
		if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
			t.Fatalf("list the bucket's keys: %v", err)
		}
		for _, key := range keys {
			if key != privatebucket.KeyListKey {
				rig.deleteKey(t, key)
			}
		}
		// The key of PRIV that bucket_lost_fails_closed's lost bucket held is carried for one
		// privatebucket.ReconcileEvery after the view found the new bucket: the view's clock moves
		// past it, so the view holds no key, and its copy the empty key list alone.
		rig.clock.advance(privatebucket.ReconcileEvery + time.Second)
		testwait.Eventually(t, "the view to watch the bucket, current and holding no key", func() bool {
			if anyPrivate, anyUnknown := rig.view.answers(); anyPrivate || anyUnknown {
				return false
			}
			rig.view.mu.Lock()
			defer rig.view.mu.Unlock()
			list, listed := rig.view.listLocked()
			return rig.view.watcher != nil && listed && len(list.Keys()) == 0 && rig.view.values.Len() == 1 && rig.view.currentLocked()
		})
		if err := rig.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
			t.Fatalf("delete the bucket: %v", err)
		}
		testwait.Eventually(t, "the view to read the deleted bucket as missing", func() bool { return rig.viewState() == privateProjectsMissing })
		if limit := rig.view.limitation(gateMember, []string{gatePrivate}); !rig.viewCurrent() || limit.state != limitNone {
			t.Fatalf("the view of a missing bucket it held no key of is current %t, answers %s's limitation %d; want current and no one limited",
				rig.viewCurrent(), gateMember, limit.state)
		}
		const notice = "notifications.legion.pub.PUB-22"
		before := rig.lastSeq(t)
		event := publish(t, notice, "a publish of PUB with no bucket")
		requireTopicStoredOnce(t, rig, before, "a publish of PUB with no bucket", event, notice, notice)
	})

	t.Run("recreated_empty_keeps_the_lost_keys", func(t *testing.T) {
		const notice = "notifications.legion.priv.PRIV-31"
		rig.openOrCreateBucket(t)
		rig.putValue(t, rig.projectValue(gatePrivate, nil, []string{gateMember}))
		testwait.Eventually(t, "the view to watch the bucket, current, with PRIV's key", func() bool {
			return rig.viewState() == privateProjectsWatched && rig.view.project(gatePrivate).state == projectPrivate
		})
		if err := rig.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
			t.Fatalf("delete the bucket: %v", err)
		}
		testwait.Eventually(t, "the view to lose the deleted bucket", func() bool { return rig.viewState() == privateProjectsLost })

		// The bucket is created again with its empty key list and no key, as the reconcile creates
		// it once PRIV is public.
		rig.createBucket(t)
		rig.listKeys(t)
		testwait.Eventually(t, "the view to read the recreated bucket whole and serve again", func() bool {
			return rig.viewState() == privateProjectsWatched && rig.viewCurrent()
		})
		// PRIV's key is carried from the lost bucket and the new one does not hold it, so PRIV
		// answers unknown: its publish is refused, and stored in neither form.
		if answer := rig.view.project(gatePrivate); answer.state != projectUnknown {
			t.Fatalf("the view answers PRIV %s once its watch has read the recreated, still empty bucket, want unknown", answer.state)
		}
		before := rig.lastSeq(t)
		refused := rig.post(t, senderToken, "/v1/messages/publish", publishFields(gateSender, notice, "a publish of PRIV once the view has read the recreated bucket, before any put of PRIV"))
		requireStatus(t, refused, http.StatusServiceUnavailable, "a publish of PRIV before any put of PRIV in the recreated bucket")
		if stored := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return item.Topic == notice }); len(stored) != 0 {
			t.Fatalf("the refused publish of PRIV was stored on %v, want nothing in either form", stored)
		}

		rig.clock.advance(privatebucket.ReconcileEvery + time.Second)
		testwait.Eventually(t, "the view to read PRIV as public one reconcile period after it found the new bucket", func() bool { return rig.view.project(gatePrivate).public() })
		before = rig.lastSeq(t)
		event := publish(t, notice, "a publish of PRIV once the carry of the lost bucket's keys has ended")
		requireTopicStoredOnce(t, rig, before, "a publish of PRIV once the carry has ended", event, notice, notice)
	})
}

// hasPrivateFilter reports whether a consumer's filters hold a subject in a private form.
func hasPrivateFilter(filters []string) bool {
	return slices.ContainsFunc(filters, func(filter string) bool {
		_, _, private := contracts.SplitPrivate(filter)
		return private || strings.HasPrefix(filter, contracts.PrivateSubject("*", ""))
	})
}

// requirePrivateFilter fails the test unless session's consumer filters on PRIV's form of topic and
// of the session's own agent subject, the filters its admission gives it.
func requirePrivateFilter(t *testing.T, rig *privateRig, session, topic string) {
	t.Helper()
	filters := rig.filters(t, session)
	for _, want := range []string{contracts.PrivateSubject(gatePrivate, topic), contracts.PrivateSubject(gatePrivate, contracts.LegacyAgentSubject(session))} {
		if !slices.Contains(filters, want) {
			t.Fatalf("the consumer of %s does not filter on %s: %v", session, want, filters)
		}
	}
}

// requireNoPrivateFilter fails the test when session's consumer filters on any private form.
func requireNoPrivateFilter(t *testing.T, rig *privateRig, session string) {
	t.Helper()
	if filters := rig.filters(t, session); hasPrivateFilter(filters) {
		t.Fatalf("the consumer of %s filters on a private form: %v", session, filters)
	}
}

// storeAsDispatch stores item on subject as the hub's own user, as Dispatch's outbox stores a
// message of a private project, and returns the sequence the stream stored it at.
func storeAsDispatch(t *testing.T, rig *privateRig, subject string, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.adminJS.Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.EventID, subject, err)
	}
	return ack.Sequence
}

// exceptionNames reports whether data, an envelope as it travels, is the delivery exception of event
// that names session as its recipient (deliveryExceptionPayload).
func exceptionNames(data []byte, event, session string) bool {
	var item contracts.Envelope
	if json.Unmarshal(data, &item) != nil || !strings.HasPrefix(item.Topic, bus.ExceptionTopicPrefix) {
		return false
	}
	var payload deliveryExceptionPayload
	return json.Unmarshal([]byte(item.Payload), &payload) == nil && payload.EventID == event && payload.RecipientSession == session
}

// countOf is a recipient count as a row's failure names it: "nil" for a count left out.
func countOf(count *int) string {
	if count == nil {
		return "nil"
	}
	return fmt.Sprint(*count)
}

// requireNoForward fails the test when the stream holds, past sequence before, a copy of event on
// an agent subject in either form: a forward to some session.
func requireNoForward(t *testing.T, rig *privateRig, before uint64, what, event string) {
	t.Helper()
	for _, message := range rig.storedSince(t, before) {
		if message.item.EventID == event && strings.HasPrefix(contracts.PublicForm(message.subject), contracts.AgentTopicPrefix) {
			t.Fatalf("%s was forwarded on %s (message %d)", what, message.subject, message.seq)
		}
	}
}

// answerNak refuses each frame (nak), as a session that does not take it yet does: the relay gives
// it back to the server, which delivers it again.
func answerNak(relayedFrame) []string { return []string{relayReplyNak} }
