package main

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type handedRoute struct {
	client       *bus.Client
	cfg          listenerDeliveryHandlerConfig
	holds, lacks string
	notHeld      string
	mark         func(t *testing.T) string
	next         func(t *testing.T) string
	withheld     func(reason string) float64
}

func handedIssueSubject(project string) string {
	return contracts.DispatchIssueSubject(project, project+"-1", "message.created")
}

func withheldByReason(met *metrics.Registry, series string) func(string) float64 {
	return func(reason string) float64 {
		count, _ := bodySeriesValue(string(met.Text(series)), series+`{reason="`+reason+`"}`)
		return count
	}
}

func throughTheSharedRelay(t *testing.T, sessionID string) handedRoute {
	t.Helper()
	const holds, lacks = "INFRA", "PRIV"
	rig := newGateRig(t)
	private := newPrivateProjects(nil, nil)
	private.view.Store(&privateProjectsView{projects: []string{lacks}, readAt: private.now(), known: true})
	rig.relays.private = private
	rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
	standIn := startCopiesStandIn(t, rig.url, sessionID, answerDone)
	registration := consumerRegistration(sessionID, "epoch-1", handedIssueSubject(holds))
	if recorder := rig.postOn(t, rig.personPodToken(sessionID, gatePerson, holds), "/v1/interests/subscribe", registration); recorder.Code != http.StatusOK {
		t.Fatalf("register %s: status %d %s; want 200", sessionID, recorder.Code, recorder.Body.String())
	}
	return handedRoute{client: rig.harness.client, cfg: rig.harness.config, holds: holds, lacks: lacks, notHeld: withheldPrivateProject,
		withheld: withheldByReason(rig.harness.metrics, "envoy_private_frames_withheld_total"),
		mark: func(t *testing.T) string {
			t.Helper()
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			return marker.EventID
		},
		next: func(t *testing.T) string {
			t.Helper()
			return receiveFrames(t, standIn, 1)[0].item.EventID
		}}
}

func throughTheEdgeSocket(t *testing.T, sessionID string) handedRoute {
	t.Helper()
	const holds, lacks = relaySocketProject, relaySocketOtherProject
	met := metrics.New()
	rig := newRelayScopeRig(t, func(relays *sessionRelays) { relays.repositories.withheld = newEdgeWithheldCounter(met) })
	client, _ := rig.open(t, sessionID, []string{holds}, []string{holds})
	rig.owner.subscribe(t, consumerRegistration(sessionID, "epoch-1", handedIssueSubject(holds)))
	rig.owner.storeProjects(t, sessionID, holds)
	return handedRoute{client: rig.owner.harness.client, cfg: rig.cfg, holds: holds, lacks: lacks, notHeld: withheldProjectNotHeld,
		withheld: withheldByReason(met, "envoy_edge_github_withheld_total"),
		mark: func(t *testing.T) string {
			t.Helper()
			marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			return marker.EventID
		},
		next: func(t *testing.T) string {
			t.Helper()
			frame := nextMsgFrame(t, client)
			client.pub(frame.Reply, bus.RelayReplyDone)
			return envelopeOf(t, frame).EventID
		}}
}

func (r handedRoute) store(t *testing.T, subject string, item contracts.Envelope, origin string) bus.StoredMessage {
	t.Helper()
	msg := &natsgo.Msg{Subject: subject, Data: marshalListenerEnvelope(t, item)}
	if origin != "" {
		msg.Header = natsgo.Header{native.HeaderOriginSubject: {origin}}
	}
	ack, err := r.client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return r.storedAt(t, subject, ack.Sequence)
}

func (r handedRoute) storedAt(t *testing.T, subject string, from uint64) bus.StoredMessage {
	t.Helper()
	stored, err := r.client.NextStoredMessage(testwait.Context(t), subject, from)
	if err != nil {
		t.Fatalf("read the message stored on %s from %d: %v", subject, from, err)
	}
	return stored
}

func (r handedRoute) handOver(t *testing.T, previous, successor string, message bus.StoredMessage) bus.StoredMessage {
	t.Helper()
	frame, err := roleframe.Read(message.Data)
	if err != nil {
		t.Fatalf("read the message's frame: %v", err)
	}
	if err := handOverDirectFrame(testwait.Context(t), r.cfg, previous, successor, frame, message); err != nil {
		t.Fatalf("hand %s's message over to %s: %v", previous, successor, err)
	}
	return r.storedAt(t, contracts.LegacyAgentSubject(successor), message.Sequence+1)
}

func personsMessage(t *testing.T, target, thread, topic string) contracts.Envelope {
	t.Helper()
	payload := message("", "Look at the build.", "session:"+target)
	if thread != "" {
		payload.ThreadTarget = "session:" + thread
	}
	return formsEnvelope(t, withTopic(t, edgeDispatchPayloadTo(t, target, apiEvent("", "message.created", payload),
		map[string]any{"attempt": 1, "mode": "steer"}, id.New()+":steer", ""), topic))
}

func TestAPersonsDirectMessageReachesTheSuccessorOfTheSessionItNames(t *testing.T) {
	t.Parallel()
	const replaced, between, successor, third = "ses_handed_replaced", "ses_handed_between", "ses_handed_successor", "ses_handed_third"
	own := contracts.LegacyAgentSubject(successor)
	form := formSubject(t, contracts.NoProject, replaced)
	rows := []struct {
		name     string
		withheld string
		store    func(t *testing.T, route handedRoute) string
	}{
		{"handed over once", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, "", form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"handed over once, in a thread of the replaced session", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, replaced, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"handed over twice", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, replaced, form)
			once := route.handOver(t, replaced, between, route.store(t, form, item, ""))
			route.handOver(t, between, successor, once)
			return item.EventID
		}},
		{"first published on the replaced session's agent subject", "", func(t *testing.T, route handedRoute) string {
			subject := contracts.LegacyAgentSubject(replaced)
			item := personsMessage(t, replaced, replaced, subject)
			route.handOver(t, replaced, successor, route.store(t, subject, item, ""))
			return item.EventID
		}},
		{"a payload that names the successor itself", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, successor, successor, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a copy with no origin header", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, "", own)
			route.store(t, own, item, "")
			return item.EventID
		}},
		{"a payload that names a third session", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, third, "", form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a thread of a third session", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, third, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a message to the replaced session in a thread of the successor", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, successor, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a form of a project the successor does not hold", withheldProjectNotHeld, func(t *testing.T, route handedRoute) string {
			subject := formSubject(t, route.lacks, replaced)
			item := personsMessage(t, replaced, "", subject)
			route.handOver(t, replaced, successor, route.store(t, subject, item, ""))
			return item.EventID
		}},
		{"a subject that is not the successor's own", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			subject := handedIssueSubject(route.holds)
			item := personsMessage(t, replaced, "", subject)
			route.store(t, subject, item, form)
			return item.EventID
		}},
		{"an origin on a subject where it is not trusted", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			subject := contracts.AgentSubject(route.holds, successor)
			item := personsMessage(t, replaced, "", subject)
			route.store(t, subject, item, form)
			return item.EventID
		}},
	}
	for _, through := range []struct {
		name string
		open func(*testing.T, string) handedRoute
	}{{"a shared listener's relay", throughTheSharedRelay}, {"an edge listener's relay socket", throughTheEdgeSocket}} {
		t.Run(through.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					route := through.open(t, successor)
					eventID := row.store(t, route)
					marker := route.mark(t)
					next := route.next(t)
					if shown := next == eventID; shown != (row.withheld == "") {
						t.Fatalf("the successor's next message is %s; the handed message %s shown = %t, want it withheld for %q before the marker %s", next, eventID, shown, row.withheld, marker)
					}
					if row.withheld == "" {
						next = route.next(t)
					}
					if next != marker {
						t.Fatalf("the successor's message after it is %s, want the marker %s", next, marker)
					}
					reason := row.withheld
					if reason == withheldProjectNotHeld {
						reason = route.notHeld
					}
					if count := route.withheld(reason); reason != "" && count != 1 {
						t.Errorf("the relay counts %v frames withheld for %s, want 1", count, reason)
					}
				})
			}
		})
	}
}

func TestADirectPostReachesOnlyTheSuccessorOfTheSessionItNames(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/release_one_direct_post_frames.json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []releaseOneFrame
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	entries = slices.DeleteFunc(entries, func(e releaseOneFrame) bool { return e.Withheld })
	if len(entries) != len(releaseOneFrameKinds) {
		t.Fatalf("%d kinds of frame, want %d", len(entries), len(releaseOneFrameKinds))
	}
	const between, successor, third = "ses_post_between", "ses_post_successor", "ses_post_third"
	own := contracts.LegacyAgentSubject(successor)
	rows := []struct {
		name  string
		shown bool
		store func(t *testing.T, route handedRoute, named string, item contracts.Envelope)
	}{
		{"handed over from the session it names", true, func(t *testing.T, route handedRoute, named string, item contracts.Envelope) {
			route.handOver(t, named, successor, route.store(t, contracts.LegacyAgentSubject(named), item, ""))
		}},
		{"handed over twice", true, func(t *testing.T, route handedRoute, named string, item contracts.Envelope) {
			once := route.handOver(t, named, between, route.store(t, contracts.LegacyAgentSubject(named), item, ""))
			route.handOver(t, between, successor, once)
		}},
		{"handed over from a third session", false, func(t *testing.T, route handedRoute, _ string, item contracts.Envelope) {
			route.handOver(t, third, successor, route.store(t, contracts.LegacyAgentSubject(third), item, ""))
		}},
		{"on the subject of a session that did not take over", false, func(t *testing.T, route handedRoute, _ string, item contracts.Envelope) {
			route.store(t, own, item, "")
		}},
	}
	for _, through := range []struct {
		name string
		open func(*testing.T, string) handedRoute
	}{{"a shared listener's relay", throughTheSharedRelay}, {"an edge listener's relay socket", throughTheEdgeSocket}} {
		for _, row := range rows {
			t.Run(through.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				route := through.open(t, successor)
				withheld := 0
				for _, entry := range entries {
					named := releaseOneDirectSession(t, entry.Frame)
					item := releaseOneSent(t, named, entry.Kind, entry.Frame)
					row.store(t, route, named, item)
					marker, next := route.mark(t), route.next(t)
					shown := next != marker
					if shown && next != item.EventID {
						t.Fatalf("%s: the successor got %s, neither the post %s nor the marker %s", entry.Kind, next, item.EventID, marker)
					}
					if shown != row.shown {
						t.Errorf("%s: the successor got the post = %t, want %t", entry.Kind, shown, row.shown)
					}
					if shown {
						if next = route.next(t); next != marker {
							t.Fatalf("%s: after the post came %s, want the marker %s", entry.Kind, next, marker)
						}
					} else {
						withheld++
					}
				}
				if count := route.withheld(withheldDispatchProjectUnread); count != float64(withheld) {
					t.Errorf("the relay counts %v withheld frames, want %d", count, withheld)
				}
			})
		}
	}
}
