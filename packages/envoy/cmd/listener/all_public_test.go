package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

// The public project of every row, which no key of envoy_private_projects names, its Legion
// deployment's project token, and the sessions and roles of the rows.
const (
	allPublicProject    = "PUB"
	allPublicHolder     = "ses_pub_holder"
	allPublicFollower   = "ses_pub_follower"
	allPublicSender     = "ses_pub_sender"
	allPublicNamed      = "ses_pub_named"
	allPublicGone       = "ses_pub_gone"
	allPublicHeldRole   = "legion-pub-pub-1-reviewer"
	allPublicUnheldRole = "legion-pub-pub-2-architect"
	allPublicChannel    = "C0PUB"
)

// allPublicTopics are the topics the follower registers for: a team topic, a Slack channel and an
// issue of the public project in the old form. A Legion notice lane and the state lane are no
// session's to follow (a registration leaves them out), so their messages reach no session.
var allPublicTopics = []string{
	"notifications.team.pub-alpha",
	"notifications.slack." + privateRigSlackTeam + "." + allPublicChannel + ".>",
	"notifications.dispatch.issue.PUB-1.>",
}

// An all-public listener behaves as main's once it watches a complete generation. The refused
// and missing rows first prove unknown, then give it the read grant and a complete empty bucket.
//
//   - stored_subjects: a team publish, a role message, a Legion notice, a state-lane publish, a
//     send, a role wake, an agent wake and a signed Slack event are each stored once, on the
//     literal subject main stores it on;
//   - consumer_filters: a session's consumer filters are the literal list main builds for its
//     topics;
//   - envoy_subject: each frame names its stored subject in Envoy-Subject;
//   - no_bucket_503: with the view's clock moved past privatebucket.FailClosedAfter while the hub
//     answers, no request is answered 503;
//   - starting_gate: a /v1 request and a Slack event made before the view's first answer get their
//     gate's "service starting", never 503 private_projects_unconfirmed; on bucket_refused the
//     first answer is the refusal read as bus.ErrPublishDenied, before the JetStream request wait
//     (5 seconds) passes;
//   - role_lane_serves (bucket_refused): the role lane's private subscription is refused, and a
//     role message on the core lane still reaches its holder as on main.
//
// The negative controls include missing grants and incomplete snapshots, which must answer
// unknown before readiness for absent rows. Changed subjects, filters or Envoy-Subject fail
// their existing assertions after the complete snapshot.
func TestAnAllPublicListenerIsUnchanged(t *testing.T) {
	t.Parallel()
	for _, hub := range []struct {
		name    string
		options privateRigOptions
		first   privateProjectsState
	}{
		{name: "bucket_refused", options: privateRigOptions{grant: listenerStaticGrant, roleLane: true}, first: privateProjectsRefused},
		{name: "bucket_empty", options: privateRigOptions{grant: listenerBucketGrant, bucket: true}, first: privateProjectsWatched},
		{name: "bucket_missing", options: privateRigOptions{grant: listenerBucketGrant}, first: privateProjectsMissing},
	} {
		t.Run(hub.name, func(t *testing.T) {
			rig := newPrivateRig(t, hub.options)
			holderToken := rig.token(allPublicHolder, "holder@example.com", allPublicProject)
			ready := func(t *testing.T) {
				t.Helper()
				rig.startView(t)
				if hub.first != privateProjectsWatched && !rig.view.project(allPublicProject).public() {
					if hub.first == privateProjectsRefused {
						reconnects := rig.roleLane.Connection().Stats().Reconnects
						rig.restartHub(t, listenerBucketGrant)
						rig.awaitRoleLaneSubscribed(t, reconnects)
					}
					rig.openOrCreateBucket(t)
					rig.markComplete(t)
					testwait.Eventually(t, "the complete empty bucket to answer public", func() bool {
						return rig.view.project(allPublicProject).public()
					})
				}
			}
			followerToken := rig.token(allPublicFollower, "follower@example.com", allPublicProject)
			senderToken := rig.token(allPublicSender, "", allPublicProject)
			namedToken := rig.namedToken(allPublicNamed, "named@example.com", allPublicProject)

			t.Run("starting_gate", func(t *testing.T) {
				notice := rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, "notifications.legion.pub.PUB-1", "before the view answered"))
				requireServiceStarting(t, notice, "a publish of a Legion notice of "+allPublicProject+" before the view's first answer")
				slack, _ := rig.slackEvent(t, allPublicChannel, "before the view answered")
				requireServiceStarting(t, slack, "a Slack event before the view's first answer")

				took := rig.startView(t)
				state, err := rig.firstAnswer()
				if state != hub.first {
					t.Fatalf("the view's first answer is %s (%v), want %s", state, err, hub.first)
				}
				switch hub.first {
				case privateProjectsRefused:
					if !errors.Is(err, bus.ErrPublishDenied) {
						t.Fatalf("the view's first answer carried %v, want the hub's refusal read as bus.ErrPublishDenied", err)
					}
					if took >= 5*time.Second {
						t.Fatalf("the view's first answer, the refusal, took %s, want it before the JetStream request wait of 5s passed", took)
					}
				case privateProjectsMissing:
					if !bus.BucketMissing(err) {
						t.Fatalf("the view's first answer carried %v, want the hub's answer that the bucket does not exist", err)
					}
				default:
					if err != nil {
						t.Fatalf("the view's first answer carried %v, want its copy's first complete read", err)
					}
				}
				t.Logf("the view's first answer: %s after %s (%v)", state, took, err)
				if hub.first != privateProjectsWatched {
					requireViewAnswer(t, rig.view, allPublicProject, projectUnknown, "before a complete readable snapshot")
					refused := rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, "notifications.legion.pub.PUB-1", "before a complete snapshot"))
					requireStatus(t, refused, http.StatusServiceUnavailable, "an absent project before completeness")
					slack, _ := rig.slackEvent(t, allPublicChannel, "before a complete snapshot")
					requireStatus(t, slack, http.StatusServiceUnavailable, "Slack before completeness")
				}
				ready(t)

				notice = rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, "notifications.legion.pub.PUB-1", "after the view answered"))
				requireStatus(t, notice, http.StatusOK, "a publish of a Legion notice of "+allPublicProject+" after the view's first answer")
				slack, _ = rig.slackEvent(t, allPublicChannel, "after the view answered")
				requireStatus(t, slack, http.StatusOK, "a Slack event after the view's first answer")
			})
			// The rows below need the view's answer, which starting_gate makes; a run that leaves
			// that row out starts the view here.
			ready(t)

			holder := rig.startSession(t, holderToken, allPublicHolder)
			follower := rig.startSession(t, followerToken, allPublicFollower, allPublicTopics...)
			requireStatus(t, rig.post(t, holderToken, "/v1/roles/set", map[string]any{"session_id": allPublicHolder, "role": allPublicHeldRole}),
				http.StatusOK, allPublicHolder+"'s claim of "+allPublicHeldRole)

			t.Run("stored_subjects", func(t *testing.T) {
				for _, publish := range []struct{ what, topic, stored string }{
					{"a team publish", "notifications.team.pub-alpha", "notifications.team.pub-alpha"},
					{"a role message to a role with a live holder", "notifications.role." + allPublicHeldRole, "notifications.agent.ses_pub_holder"},
					{"a Legion notice", "notifications.legion.pub.PUB-1", "notifications.legion.pub.PUB-1"},
					{"a state-lane publish", "notifications.legion.pub.state", "notifications.legion.pub.state"},
				} {
					before := rig.lastSeq(t)
					answer := rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, publish.topic, publish.what))
					requireStatus(t, answer, http.StatusOK, publish.what)
					requireStoredOnce(t, rig, before, publish.what, eventOf(t, answer), publish.stored)
				}

				before := rig.lastSeq(t)
				send := rig.post(t, senderToken, "/v1/messages/send", sendFields(allPublicSender, allPublicHolder, "a send", ""))
				requireStatus(t, send, http.StatusOK, "a send to "+allPublicHolder)
				requireStoredOnce(t, rig, before, "a send", eventOf(t, send), "notifications.agent.ses_pub_holder")

				before = rig.lastSeq(t)
				kept := rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, "notifications.role."+allPublicUnheldRole, "a role message nobody holds"))
				requireStatus(t, kept, http.StatusAccepted, "a role message to "+allPublicUnheldRole+", which no session holds")
				requireStoredOnce(t, rig, before, "the kept copy of a role message nobody holds", eventOf(t, kept),
					"notifications.envoy.kept.role.legion-pub-pub-2-architect")
				requireWakeStoredOnce(t, rig, before, "a role wake", `"kind":"role_message","role":"legion-pub-pub-2-architect"`, "notifications.legion.wake", "notifications.legion.pub.wake")

				before = rig.lastSeq(t)
				gone := rig.post(t, senderToken, "/v1/messages/send", sendFields(allPublicSender, allPublicGone, "a send to a session with no record", ""))
				requireStatus(t, gone, http.StatusNotFound, "a send to "+allPublicGone+", which has no record")
				requireWakeStoredOnce(t, rig, before, "an agent wake", `"kind":"agent_message","session":"ses_pub_gone"`, "notifications.legion.wake")

				before = rig.lastSeq(t)
				slack, key := rig.slackEvent(t, allPublicChannel, "a Slack event")
				requireStatus(t, slack, http.StatusOK, "a signed Slack event")
				if subjects := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return item.DedupeKey == key }); !slices.Equal(subjects, []string{"notifications.slack.T0RIG.C0PUB.message"}) {
					t.Fatalf("a signed Slack event of %s is stored on %v, want once on notifications.slack.T0RIG.C0PUB.message", allPublicChannel, subjects)
				}
			})

			t.Run("consumer_filters", func(t *testing.T) {
				want := []string{
					"notifications.agent.*.ses_pub_follower",
					"notifications.agent.ses_pub_follower",
					"notifications.dispatch.issue.PUB-1.>",
					"notifications.dispatch.issue.PUB.PUB-1.>",
					"notifications.slack.T0RIG.C0PUB.>",
					"notifications.team.pub-alpha",
				}
				if got := rig.filters(t, allPublicFollower); !slices.Equal(got, want) {
					t.Fatalf("%s's consumer filters, following %v: %v; want %v", allPublicFollower, allPublicTopics, got, want)
				}
				if got, want := rig.filters(t, allPublicHolder), []string{"notifications.agent.*.ses_pub_holder", "notifications.agent.ses_pub_holder"}; !slices.Equal(got, want) {
					t.Fatalf("%s's consumer filters, following no topic: %v; want %v", allPublicHolder, got, want)
				}
			})

			t.Run("envoy_subject", func(t *testing.T) {
				for _, frame := range []struct {
					what, topic, stored string
					session             *privateSession
				}{
					{"a team publish", "notifications.team.pub-alpha", "notifications.team.pub-alpha", follower},
					{"a role message", "notifications.role." + allPublicHeldRole, "notifications.agent.ses_pub_holder", holder},
				} {
					answer := rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, frame.topic, frame.what+" relayed"))
					requireStatus(t, answer, http.StatusOK, frame.what)
					requireEnvoySubject(t, frame.session, frame.what, eventOf(t, answer), frame.stored)
				}
				// A Dispatch issue event, stored as Dispatch's outbox stores one, in the new form,
				// by the hub's own user: no listener route publishes Dispatch's lane.
				issue := listenerTestEnvelope("notifications.dispatch.issue.PUB.PUB-1.comment.created", "all-public-issue-event")
				if _, err := rig.adminJS.Publish(issue.Topic, marshalListenerEnvelope(t, issue)); err != nil {
					t.Fatalf("store an issue event of %s: %v", allPublicProject, err)
				}
				requireEnvoySubject(t, follower, "an issue event", issue.EventID, "notifications.dispatch.issue.PUB.PUB-1.comment.created")
				send := rig.post(t, senderToken, "/v1/messages/send", sendFields(allPublicSender, allPublicHolder, "a send relayed", ""))
				requireStatus(t, send, http.StatusOK, "a send to "+allPublicHolder)
				requireEnvoySubject(t, holder, "a send", eventOf(t, send), "notifications.agent.ses_pub_holder")

				before := rig.lastSeq(t)
				slack, key := rig.slackEvent(t, allPublicChannel, "a Slack event relayed")
				requireStatus(t, slack, http.StatusOK, "a signed Slack event")
				stored := rig.awaitStored(t, before, "the Slack event stored", func(message privateRigStored) bool { return message.item.DedupeKey == key })
				requireEnvoySubject(t, follower, "a Slack event", stored.item.EventID, "notifications.slack.T0RIG.C0PUB.message")
			})

			t.Run("no_bucket_503", func(t *testing.T) {
				rig.clock.advance(privatebucket.FailClosedAfter + time.Second)
				rig.awaitCurrent(t)
				if state := rig.viewState(); state != privateProjectsWatched {
					t.Fatalf("the complete watched view is %s with its clock moved past %s, want watched", state, privatebucket.FailClosedAfter)
				}
				withProject := sendFields(allPublicSender, allPublicHolder, "a send naming its project", allPublicProject)
				named := sendFields(allPublicNamed, allPublicHolder, "a send from a token held to one project", "")
				for _, request := range []struct {
					what   string
					answer func() *httptest.ResponseRecorder
					status int
				}{
					{"a team publish", func() *httptest.ResponseRecorder {
						return rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, "notifications.team.pub-alpha", "past the bound"))
					}, http.StatusOK},
					{"a publish of a Legion notice of " + allPublicProject, func() *httptest.ResponseRecorder {
						return rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, "notifications.legion.pub.PUB-1", "past the bound"))
					}, http.StatusOK},
					{"a role message", func() *httptest.ResponseRecorder {
						return rig.post(t, senderToken, "/v1/messages/publish", publishFields(allPublicSender, "notifications.role."+allPublicHeldRole, "past the bound"))
					}, http.StatusOK},
					{"a send naming " + allPublicProject, func() *httptest.ResponseRecorder {
						return rig.post(t, senderToken, "/v1/messages/send", withProject)
					}, http.StatusOK},
					{"a send from a token held to " + allPublicProject, func() *httptest.ResponseRecorder {
						return rig.post(t, namedToken, "/v1/messages/send", named)
					}, http.StatusOK},
					{"a signed Slack event", func() *httptest.ResponseRecorder {
						answer, _ := rig.slackEvent(t, allPublicChannel, "past the bound")
						return answer
					}, http.StatusOK},
					{"a registration", func() *httptest.ResponseRecorder {
						return rig.call(t, http.MethodPost, followerToken, "/v1/interests/subscribe", consumerRegistration(allPublicFollower, "epoch-1", allPublicTopics...))
					}, http.StatusOK},
				} {
					answer := request.answer()
					if answer.Code == http.StatusServiceUnavailable {
						t.Fatalf("%s with the view's clock past %s: 503 %s, want no 503", request.what, privatebucket.FailClosedAfter, answer.Body.String())
					}
					requireStatus(t, answer, request.status, request.what+" with the view's clock past "+privatebucket.FailClosedAfter.String())
				}
			})

			if hub.first == privateProjectsRefused {
				t.Run("role_lane_serves", func(t *testing.T) {
					if !strings.Contains(rig.harness.logs.String(), "may not subscribe to the private role lanes") {
						t.Fatalf("the role lane logged no refusal of its private subscription under the static grant:\n%s", rig.harness.logs.String())
					}
					before := rig.lastSeq(t)
					item := publishRoleMessage(t, rig.admin, allPublicHeldRole, "on the core role lane")
					if err := rig.admin.Flush(); err != nil {
						t.Fatalf("flush the core publish on %s: %v", item.Topic, err)
					}
					stored := rig.awaitStored(t, before, "the role lane's forward stored", func(message privateRigStored) bool { return message.item.EventID == item.EventID })
					if stored.subject != "notifications.agent.ses_pub_holder" {
						t.Fatalf("the role lane forwarded the core role message on %s, want notifications.agent.ses_pub_holder", stored.subject)
					}
					requireEnvoySubject(t, holder, "the role lane's forward", item.EventID, "notifications.agent.ses_pub_holder")
				})
			}
		})
	}
}

// eventOf is the event id a publish's or a send's answer names.
func eventOf(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	var envelope struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &envelope); err != nil || envelope.EventID == "" {
		t.Fatalf("the answer %s names no event id (%v)", answer.Body.String(), err)
	}
	return envelope.EventID
}

// requireServiceStarting fails the test unless answer is a closed gate's 503 "service starting",
// never the view's 503 private_projects_unconfirmed.
func requireServiceStarting(t *testing.T, answer *httptest.ResponseRecorder, what string) {
	t.Helper()
	if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), `"service starting"`) || answerCode(answer) != "" {
		t.Fatalf("%s: %d %s; want the gate's 503 service starting", what, answer.Code, answer.Body.String())
	}
}

// requireStoredOnce fails the test unless the stream holds, past sequence before, the message of
// eventID once, on stored.
func requireStoredOnce(t *testing.T, rig *privateRig, before uint64, what, eventID, stored string) {
	t.Helper()
	if subjects := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return item.EventID == eventID }); !slices.Equal(subjects, []string{stored}) {
		t.Fatalf("%s (event %s) is stored on %v, want once on %s", what, eventID, subjects, stored)
	}
}

// requireWakeStoredOnce requires one report, stored once on every expected subject.
// Waiting for the final copy also waits for the producer's shared-first publication.
func requireWakeStoredOnce(t *testing.T, rig *privateRig, before uint64, what, payload string, stored ...string) {
	t.Helper()
	isWake := func(item contracts.Envelope) bool { return strings.Contains(item.Payload, payload) }
	rig.awaitStored(t, before, what+" stored", func(message privateRigStored) bool {
		return isWake(message.item) && message.subject == stored[len(stored)-1]
	})
	if subjects := rig.subjectsOf(t, before, isWake); !slices.Equal(subjects, stored) {
		t.Fatalf("%s (%s) is stored on %v, want one report on %v", what, payload, subjects, stored)
	}
}

// requireEnvoySubject fails the test unless session took the frame of eventID naming stored, its
// stored subject, in Envoy-Subject.
func requireEnvoySubject(t *testing.T, session *privateSession, what, eventID, stored string) {
	t.Helper()
	if got := envoySubject(session.awaitFrame(t, eventID)); got != stored {
		t.Fatalf("%s's frame of %s names %s %q, want %q", session.id, what, relayHeaderSubject, got, stored)
	}
}
