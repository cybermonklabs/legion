package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	twoAnswersSession = "ses_two_answers"
	twoAnswersEvent   = "two-answers-"
)

type projectsAnswer int32

const (
	projectsHeld projectsAnswer = iota
	projectsLost
	projectsUnchecked
)

type dispatchAnswer int32

const (
	dispatchAllows dispatchAnswer = iota
	dispatchRefuses
	dispatchSilent
)

type twoAnswers struct {
	projects projectsAnswer
	dispatch dispatchAnswer
}

type twoAnswersRig struct {
	*privateRig
	standIn  *sessionStandIn
	dispatch atomic.Int32
	asked    atomic.Int32
	askedAs  atomic.Pointer[listenerwire.SessionCredential]
}

func newTwoAnswersRig(t *testing.T) *twoAnswersRig {
	t.Helper()
	rig := &twoAnswersRig{privateRig: newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond})}
	rig.makePrivate(t, "PRIV")
	listenerAccessService(t, rig.privateRig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil || !strings.HasPrefix(request.Item.EventID, twoAnswersEvent) {
			return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
		}
		rig.asked.Add(1)
		rig.askedAs.Store(request.Credential)
		switch dispatchAnswer(rig.dispatch.Load()) {
		case dispatchRefuses:
			return bus.DispatchSessionAccessAnswer{}, nil
		case dispatchSilent:
			return bus.DispatchSessionAccessAnswer{}, errors.New("Dispatch cannot judge the item")
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	rig.standIn = startSessionStandIn(t, rig.url, twoAnswersSession, answerDone)
	return rig
}

func (r *twoAnswersRig) token(projects projectsAnswer) string {
	token, answer := fmt.Sprintf("two-answers-token-%d", projects), sessionAnswer(twoAnswersSession, "outside@example.com", r.caller.JKT())
	answer.Projects, answer.IssuedProjects = []string{"INFRA", "PRIV"}, []string{"INFRA", "PRIV"}
	switch projects {
	case projectsLost:
		answer.Projects = []string{"INFRA"}
	case projectsUnchecked:
		answer.ProjectsCheckedAt = time.Now().Add(-mailProjectCheckLifetime).UnixMilli()
	}
	r.broker.Says(token, answer)
	return token
}

func (r *twoAnswersRig) set(t *testing.T, answers twoAnswers, resume *listenerwire.SubscribeResume) {
	t.Helper()
	r.dispatch.Store(int32(answers.dispatch))
	body := string(mustJSON(t, listenerwire.SubscribeRequest{
		SessionID: twoAnswersSession, SelfSubscribed: true, Topics: []string{issueWild, "notifications.dispatch.record.>"},
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1", Resume: resume},
	}))
	requireStatus(t, r.call(t, http.MethodPost, r.token(answers.projects), subscribeRoute, body), http.StatusOK, "the session's registration")
}

func (r *twoAnswersRig) requireWithheld(t *testing.T, reason string) {
	t.Helper()
	want := map[string]int64{withheldPrivateProject: -1, withheldRecipientRefused: -1}
	if reason != "" {
		want[reason] = 2
	}
	for counted, times := range want {
		if got := r.withheld(t, counted); got != times {
			t.Errorf("%d frames were ended as %s, want %d", got, counted, times)
		}
	}
}

func TestAFrameOfAPrivateProjectNeedsTheSessionsProjectsAndDispatchsAnswer(t *testing.T) {
	t.Parallel()
	const record = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	both := twoAnswers{projectsHeld, dispatchAllows}
	for _, row := range []struct {
		name    string
		answers twoAnswers
		waits   bool
		then    twoAnswers
		ends    string
	}{
		{"control: the session's projects hold it and Dispatch allows it", both, false, both, ""},
		{"Dispatch allows it, and the session's person lost the project", twoAnswers{projectsLost, dispatchAllows}, false, both, withheldPrivateProject},
		{"Dispatch refuses it, and the session's projects hold it", twoAnswers{projectsHeld, dispatchRefuses}, false, both, withheldRecipientRefused},
		{"Dispatch allows it, and the project check no longer counts", twoAnswers{projectsUnchecked, dispatchAllows}, true, both, ""},
		{"Dispatch refuses it, and the project check no longer counts", twoAnswers{projectsUnchecked, dispatchRefuses}, true, twoAnswers{projectsHeld, dispatchRefuses}, withheldRecipientRefused},
		{"Dispatch allows it, and the check that no longer counts ends in a refusal", twoAnswers{projectsUnchecked, dispatchAllows}, true, twoAnswers{projectsLost, dispatchAllows}, withheldPrivateProject},
		{"Dispatch does not answer, and the session's projects hold it", twoAnswers{projectsHeld, dispatchSilent}, true, both, ""},
		{"Dispatch does not answer, and the session's person lost the project", twoAnswers{projectsLost, dispatchSilent}, false, both, withheldPrivateProject},
		{"neither is known", twoAnswers{projectsUnchecked, dispatchSilent}, true, both, ""},
	} {
		for _, replayed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, replayed=%t", row.name, replayed), func(t *testing.T) {
				t.Parallel()
				rig := newTwoAnswersRig(t)
				_, before := rig.storeEvent(t, infraEvent)
				streamID, _, err := rig.consumers.StreamIDAndFirstSequence(testwait.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				if !replayed {
					rig.set(t, row.answers, nil)
				}
				want := []string{
					storePrivateRecord(t, rig.privateRig, privEvent, "PRIV", "PRIV-1", "comment.created", twoAnswersEvent+"event").EventID,
					storePrivateRecord(t, rig.privateRig, record, "PRIV", "PRIV-1", "plan.recorded", twoAnswersEvent+"record").EventID,
				}
				if replayed {
					rig.set(t, row.answers, &listenerwire.SubscribeResume{StreamID: streamID, Seq: &before})
				}

				if row.waits {
					rig.noneThroughMarker(t, rig.standIn, twoAnswersSession)
					awaitConsumer(t, "both frames to wait unacknowledged behind the marker", rig.privateRig, twoAnswersSession, func(info *natsgo.ConsumerInfo) bool {
						return info.AckFloor.Stream <= before && info.NumAckPending == len(want) && info.NumRedelivered == len(want)
					})
					rig.requireWithheld(t, "")
					if asked := rig.asked.Load(); (asked > 0) != (row.answers.projects == projectsHeld) {
						t.Errorf("Dispatch was asked %d times about frames whose project check counts: %t", asked, row.answers.projects == projectsHeld)
					}
					rig.set(t, row.then, nil)
				}
				if row.ends == "" {
					got := frameEventIDs(receiveFrames(t, rig.standIn, len(want)))
					if slices.Sort(got); !slices.Equal(got, want) {
						t.Fatalf("the session received %v, want %v", got, want)
					}
				}
				marker := rig.noneThroughMarker(t, rig.standIn, twoAnswersSession)
				awaitAcked(t, rig.consumers, twoAnswersSession, marker.seq)
				rig.requireWithheld(t, row.ends)
				if row.answers.projects == projectsLost && rig.asked.Load() != 0 {
					t.Errorf("Dispatch was asked %d times about frames that the session's projects refuse", rig.asked.Load())
				}
			})
		}
	}
}

func frameEventIDs(frames []relayedFrame) []string {
	ids := make([]string, len(frames))
	for i, frame := range frames {
		ids[i] = frame.item.EventID
	}
	return ids
}

func TestDispatchIsAskedAboutASessionThatLostAProjectByAllThatItsTokenNames(t *testing.T) {
	t.Parallel()
	rig := newTwoAnswersRig(t)
	rig.set(t, twoAnswers{projectsLost, dispatchAllows}, nil)
	own := storePrivateRecord(t, rig.privateRig, infraEvent, "INFRA", "INFRA-1", "comment.created", twoAnswersEvent+"own")
	requireFrames(t, receiveFrames(t, rig.standIn, 1), own)
	want := listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"INFRA", "PRIV"}, Broker: true}
	if got := rig.askedAs.Load(); got == nil || !got.Equal(want) {
		t.Errorf("Dispatch was asked about the credential %+v, want %+v", got, want)
	}
}

func TestAKeptCopyOfAPrivateProjectNeedsBothAnswersAboutItsHolder(t *testing.T) {
	t.Parallel()
	const role = "two-answers-lead"
	for _, row := range []struct {
		name    string
		answers twoAnswers
		taken   bool
	}{
		{"control: the holder's projects hold it and Dispatch allows it", twoAnswers{projectsHeld, dispatchAllows}, true},
		{"Dispatch allows it, and the holder's person lost the project", twoAnswers{projectsLost, dispatchAllows}, false},
		{"Dispatch refuses it, and the holder's projects hold it", twoAnswers{projectsHeld, dispatchRefuses}, false},
		{"Dispatch allows it, and the project check no longer counts", twoAnswers{projectsUnchecked, dispatchAllows}, false},
		{"Dispatch does not answer, and the holder's projects hold it", twoAnswers{projectsHeld, dispatchSilent}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTwoAnswersRig(t)
			rig.set(t, row.answers, nil)
			requireStatus(t, rig.claimAs(t, rig.token(row.answers.projects), twoAnswersSession, role), http.StatusOK, "the holder's claim")
			cfg := *rig.deps.delivery
			awaitKeptHandoversIdle(t, &cfg, role)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, twoAnswersEvent+"kept")
			item.EventID, item.Source = twoAnswersEvent+"kept", "dispatch"
			var event contracts.Envelope
			if err := json.Unmarshal(routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private")), item.Topic, ""), &event); err != nil {
				t.Fatal(err)
			}
			item.Payload = event.Payload
			kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
			if err != nil {
				t.Fatal(err)
			}
			settled := func() bool {
				t.Helper()
				if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
					t.Fatal(err)
				}
				cursor, err := rig.harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
				if err != nil {
					t.Fatal(err)
				}
				return cursor.Cursor.Settled(kept.sequence)
			}

			if taken := settled(); taken != row.taken {
				t.Fatalf("the walk settled the copy: %t, want %t", taken, row.taken)
			}
			if !row.taken {
				rig.noneThroughMarker(t, rig.standIn, twoAnswersSession)
				if count := storedForwards(t, rig.harness.client, contracts.LegacyAgentSubject(twoAnswersSession)); count != 1 {
					t.Fatalf("the holder's agent subject holds %d messages, want the marker alone", count)
				}
				rig.set(t, twoAnswers{projectsHeld, dispatchAllows}, nil)
				if !settled() {
					t.Fatal("the copy still waits for a holder that both let have it")
				}
			}
			if got := receiveFrames(t, rig.standIn, 1)[0].item.EventID; got != item.EventID {
				t.Fatalf("the holder received %s, want the kept copy %s", got, item.EventID)
			}
		})
	}
}
