package main

// The two copies of a wake report of a known project: the wake producers (wakeProducers) store
// each report on the shared wake subject, notifications.legion.wake, which every daemon of today
// reads, and on the wake subject of the report's project, notifications.legion.<token>.wake, one
// envelope but for its topic. Each row reads what the stream stores on each subject (readStored),
// never only what a core subscription hears.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// The project of the rows, project A, and its wake subject and another project's, spelled out
// rather than built with contracts.LegionWakeSubject, so a listener that names a project's wake
// subject another way fails the rows.
const (
	wakeRowProject        = "acme"
	wakeRowProjectSubject = "notifications.legion.acme.wake"
	wakeRowOtherSubject   = "notifications.legion.other.wake"
	// wakeRowPrincipal is Dispatch's verified principal on the rows' routes, the one caller whose
	// send may carry a role mark (dispatchFieldRefusal).
	wakeRowPrincipal = "system:serviceaccount:dispatch:wake-rows"
)

// wakeCopiesRig is a listener's /v1 routes and delivery configuration over one bus, its bounds
// held to the give-up (newWakeKeyRig), with a Legion agent registry its hand-off reads and no
// project of which answers, so no message is handed off and every wake is raised. The routes take
// Dispatch's principal (wakeRowPrincipal).
type wakeCopiesRig struct {
	*senderLimitRig
	agents *legionagents.Store
	// issues numbers the issues of the rows' role tokens, so no two rows of a rig name one role.
	issues atomic.Int64
}

func newWakeCopiesRig(t *testing.T) *wakeCopiesRig {
	t.Helper()
	rig := newWakeKeyRig(t)
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1),
		legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	registry := newLegionAgentRegistry(agents)
	handoff := &legionHandoff{client: rig.harness.client, registry: rig.harness.registry, sessions: rig.harness.sessions,
		agents: registry, logger: rig.deps.delivery.logger, clock: heldToTheGiveUp(t)}
	rig.deps.legionAgents = registry
	rig.deps.handoff = handoff
	rig.deps.delivery.handoff = handoff
	useDispatchPrincipal(rig.deps, wakeRowPrincipal)
	return &wakeCopiesRig{senderLimitRig: rig, agents: agents}
}

// cfg is the rig's delivery configuration, the one its routes read (listenerDeps.delivery).
func (rig *wakeCopiesRig) cfg() listenerDeliveryHandlerConfig {
	return *rig.deps.delivery
}

// role is a role token of project, legion-<project>-<project>-<n>-reviewer, of an issue no other
// role of the rig names.
func (rig *wakeCopiesRig) role(project string) string {
	return legionclaim.RoleToken(project, fmt.Sprintf("%s-%d", strings.ToUpper(project), rig.issues.Add(1)), "reviewer")
}

// agentOf writes sessionID's entry in the Legion agent registry, naming project, as the daemon
// writes one (legionagents.Store.Put). The rig writes no answering record of any project, so the
// hand-off answers no message of the session.
func (rig *wakeCopiesRig) agentOf(t *testing.T, sessionID, project string) {
	t.Helper()
	issue := fmt.Sprintf("%s-%d", strings.ToUpper(project), rig.issues.Add(1))
	entry := legionagents.Entry{
		SessionID: sessionID, LegionProject: project, Issue: issue, Role: "implementer",
		RoleToken: legionclaim.RoleToken(project, issue, "implementer"), Title: "a released agent of " + project,
		Harness: "omp", StartedAt: "2026-12-09T00:00:00Z",
	}
	if _, err := rig.agents.Put(testwait.Context(t), entry); err != nil {
		t.Fatalf("write %s's registry entry naming %s: %v", sessionID, project, err)
	}
}

// sendMarked sends a message to target marked with role from Dispatch's principal, naming
// sourceSession as its sender, none where it is empty, and answers the status and body.
func (rig *wakeCopiesRig) sendMarked(t *testing.T, target, role, sourceSession string) (int, string) {
	t.Helper()
	body := map[string]any{"target_session": target, "role": role, "source": "dispatch", "message": "for the role's holder"}
	if sourceSession != "" {
		body["source_session"] = sourceSession
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON("/v1/messages/send", string(encoded))
	request = request.WithContext(withVerifiedPrincipal(request.Context(), wakeRowPrincipal))
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String()
}

// publishToRole publishes a message that names no sender to role's topic through the rig's routes,
// and answers the status and body.
func (rig *wakeCopiesRig) publishToRole(t *testing.T, role string) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", messageJSON(t, map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "message": "is anyone there?",
	}, nil)))
	return recorder.Code, recorder.Body.String()
}

// publishKeptToRole publishes a message from sender to role's topic through the rig's routes, which
// keep it for the role's next holder while no session holds the role, and answers the status and
// body.
func (rig *wakeCopiesRig) publishKeptToRole(t *testing.T, role, sender string) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", messageJSON(t, roleMessage(role, sender, "for the role's next holder"), nil)))
	return recorder.Code, recorder.Body.String()
}

// store stores item on its own topic, as a publisher does, and answers its stream sequence.
func (rig *wakeCopiesRig) store(t *testing.T, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.EventID, item.Topic, err)
	}
	return ack.Sequence
}

// projectCopyHeld is a listener client of the rig's account that reaches the server through a
// proxy holding back each publish on project A's wake subject whose message names name
// (testnats.Proxy.Withhold): that copy's publish is sent and goes unanswered, as one whose answer a
// network lost, until its bound on its caller's clock ends it (wakeReportAttemptBound, which
// endHeldAttempt moves past), while every other publish and read of the client crosses at once.
// The copy that Withheld.Release sends on reaches the stream late, as such a copy does, and the
// next attempt finds it stored under its message id. The client's own timers and its bound on an
// acknowledgement are held to the give-up, so the caller's bound alone ends the held publish.
func (rig *wakeCopiesRig) projectCopyHeld(t *testing.T, name string) (*bus.Client, *testnats.Withheld) {
	t.Helper()
	proxy := testnats.StartProxy(t, rig.url)
	client, err := bus.Connect([]string{proxy.URL()}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)),
		bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	return client, proxy.Withhold(wakeRowProjectSubject, name)
}

// endHeldAttempt waits until withheld holds back the project copy's publish of an attempt bounded
// on fake, and moves fake to that attempt's bound (wakeReportAttemptBound), so the attempt ends
// unanswered. It fails the test when ended reports that the producer ended first, having published
// no project copy.
func endHeldAttempt(t *testing.T, fake *clocktest.Fake, withheld *testnats.Withheld, ended func() bool) {
	t.Helper()
	testwait.Until(t, "the project copy's publish to be held back, or the producer to end", func() (bool, bool) {
		select {
		case <-withheld.Held():
			return true, true
		default:
		}
		return false, ended()
	})
	select {
	case <-withheld.Held():
	default:
		t.Fatalf("the producer ended having published no copy on %s", wakeRowProjectSubject)
	}
	bound := fake.Now().Add(wakeReportAttemptBound())
	fake.AwaitArmedAt(t, "the bound of the attempt whose project copy is held back", bound)
	fake.Set(bound)
}

// wakeRaised is a wake report a row raised: its kind, the role or session it names, and its key,
// the stream message id of its shared copy, or the start of that key where the row cannot know the
// rest of it (a key of the report's own, or of the interval its producer's clock fell in).
type wakeRaised struct {
	kind, name, key string
	keyPrefix       bool
}

// wakeProducer is a row that drives a producer through the listener's own code on a rig, raising
// one wake of a known project.
type wakeProducer struct {
	site  string
	raise func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised
}

// wakeProducers drives the project-bearing wake producers; listener_ready names no project.
func wakeProducers() []wakeProducer {
	return []wakeProducer{
		{
			site: "send_role.go handOffOrKeepRoleSend: a marked send that names no source session, refused 404",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				if status, body := rig.sendMarked(t, "ses_wake_row_unkept_"+id.New(), role, ""); status != http.StatusNotFound {
					t.Fatalf("the marked send to %s that names no source session: status %d, body %s; want 404", role, status, body)
				}
				awaitNoWakeInFlight(t, rig.deps.wakes)
				return wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}
			},
		},
		{
			site: "send_role.go keepRoleSend: a marked send kept for the role's next holder",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				if status, body := rig.sendMarked(t, "ses_wake_row_kept_"+id.New(), role, "ses_wake_row_kept_sender"); status != http.StatusAccepted {
					t.Fatalf("the marked send to %s that names its sender: status %d, body %s; want 202 kept", role, status, body)
				}
				awaitNoWakeInFlight(t, rig.deps.wakes)
				return wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}
			},
		},
		{
			site: "confirmed.go roleSend.noHolder: a role publish no live session holds, that keeps nothing",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
					t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
				}
				awaitNoWakeInFlight(t, rig.deps.wakes)
				return wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}
			},
		},
		{
			site: "confirmed.go roleSend.noHolder: a role publish kept for the role's next holder",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				if status, body := rig.publishKeptToRole(t, role, "ses_wake_row_publish_kept_sender"); status != http.StatusAccepted {
					t.Fatalf("the publish from a sender to %s, which no session holds: status %d, body %s; want 202 kept", role, status, body)
				}
				awaitNoWakeInFlight(t, rig.deps.wakes)
				return wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}
			},
		},
		{
			site: "role_keep_sweep.go raiseKeptRoleWake: the sweep's role wake",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				cfg := rig.cfg()
				keepWakingCopy(t, cfg, role)
				raiseKeptRoleWake(testwait.Context(t), cfg, role, []keptLaneWait{{lane: keptLane{role: role}, from: 1}})
				return wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.role." + role + ".", keyPrefix: true}
			},
		},
		{
			site: "api.go sendHandler: a send to a session that has only a known-session record",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				target := "ses_wake_row_sent_" + id.New()
				rig.agentOf(t, target, project)
				rig.recorded(t, target, nil)
				fields, dedupeKey := underNewIdempotencyKey(target, nil)
				sent := rig.sendFrom(t, "ses_wake_row_sender", target, fields)
				sent.requireStatus(t, "the send to the stopped session", http.StatusOK)
				awaitNoWakeInFlight(t, rig.deps.wakes)
				return wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, dedupeKey)}
			},
		},
		{
			site: "unplaceable_delivery.go reportNoRecordWake: the durable's agent wake",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				target := "ses_wake_row_durable_" + id.New()
				rig.agentOf(t, target, project)
				item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "wake-row-"+target)
				handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), rig.store(t, item))
				if reports := deliveryRecords(t, rig.harness.logs.String(), "listener agent wake reported"); !slices.ContainsFunc(reports, func(r deliveryRecord) bool {
					return r.SessionID == target && r.EventID == item.EventID
				}) {
					t.Fatalf("the durable logged no wake of %s for event %s; its wake lines: %+v", target, item.EventID, reports)
				}
				return wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, item.DedupeKey)}
			},
		},
		{
			site: "followed_wake.go reportFollowedWakes: a message on a topic a stopped session follows",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				follower := "ses_wake_row_follower_" + id.New()
				topic := "notifications.team.wake-row-" + strings.ToLower(id.New())
				rig.agentOf(t, follower, project)
				putWakeFollower(t, rig.harness, follower, topic, true)
				item := listenerTestEnvelope(topic, "wake-row-"+topic)
				handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), rig.store(t, item))
				return wakeRaised{kind: wakeKindFollowed, name: follower, key: "legion.wake.followed." + follower + "." + topic + ".", keyPrefix: true}
			},
		},
	}
}

// keepWakingCopy keeps one message on role's kept lane that the sweep's read of the lane wakes
// its role for (keptLaneWakesItsRole): a copy the listener kept, young, with its hour ahead of it.
func keepWakingCopy(t *testing.T, cfg listenerDeliveryHandlerConfig, role string) {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "wake-row-kept-"+role)
	if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep a copy on %s's kept lane: %v", role, err)
	}
}

// wakeCopy is one copy of a wake report the stream holds on a wake subject: its sequence, the
// subject that stores it, its stream message id, its bytes, and its envelope and payload.
type wakeCopy struct {
	seq     uint64
	subject string
	msgID   string
	data    []byte
	item    contracts.Envelope
	report  wakeReport
}

func (c wakeCopy) String() string {
	return fmt.Sprintf("{seq %d on %s, msg id %q, event %s, dedupe key %q, topic %s}", c.seq, c.subject, c.msgID, c.item.EventID, c.item.DedupeKey, c.item.Topic)
}

// storedWakeReports is every copy of a wake report that the stream on client's server holds on any
// wake subject (bus.IsLegionWakeSubject), in stream order, read from the stream itself.
func storedWakeReports(t *testing.T, client *bus.Client) []wakeCopy {
	t.Helper()
	messages, err := readStored(testwait.Context(t), client, contracts.LegionNoticeTopicPrefix+">")
	if err != nil {
		t.Fatalf("read what the stream holds under %s>: %v", contracts.LegionNoticeTopicPrefix, err)
	}
	var copies []wakeCopy
	for _, message := range messages {
		if !bus.IsLegionWakeSubject(message.Subject) {
			continue
		}
		copy := wakeCopy{seq: message.Sequence, subject: message.Subject, msgID: message.MsgID, data: message.Data}
		if err := json.Unmarshal(message.Data, &copy.item); err != nil {
			t.Fatalf("decode the wake report at %d on %s: %v", message.Sequence, message.Subject, err)
		}
		if err := json.Unmarshal([]byte(copy.item.Payload), &copy.report); err != nil {
			t.Fatalf("decode the payload of the wake report at %d on %s: %v", message.Sequence, message.Subject, err)
		}
		copies = append(copies, copy)
	}
	return copies
}

// storedWakeCopies is every copy of a wake report of kind naming name (wakeNamed) that the stream
// on client's server holds on any wake subject (storedWakeReports), by subject, in stream order.
func storedWakeCopies(t *testing.T, client *bus.Client, kind, name string) map[string][]wakeCopy {
	t.Helper()
	copies := map[string][]wakeCopy{}
	for _, copy := range storedWakeReports(t, client) {
		if wakeNamed(copy.report, kind, name) {
			copies[copy.subject] = append(copies[copy.subject], copy)
		}
	}
	return copies
}

// envelopeButTopic is a stored envelope's fields, every one but its topic.
func envelopeButTopic(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("decode a stored envelope %s: %v", data, err)
	}
	delete(fields, "topic")
	return fields
}

// requireOneWakeOnEachSubject fails the test unless copies, a wake's copies as storedWakeCopies
// reads them, are one copy on the shared subject and one on projectSubject and none on any other
// subject: the shared copy under raised's key, as its stream message id and its dedupe key, with
// the event id keyedEventID makes of it, the project copy under that key with its subject
// appended (bus.ForwardMsgID), each copy's topic the subject that stores it, and the two one
// envelope but for their topics. It answers the shared copy.
func requireOneWakeOnEachSubject(t *testing.T, what string, copies map[string][]wakeCopy, raised wakeRaised, projectSubject string) wakeCopy {
	t.Helper()
	for subject, held := range copies {
		if subject != bus.LegionWakeTopic && subject != projectSubject {
			t.Errorf("%s: the stream holds %v on %s, which is neither the shared wake subject nor %s", what, held, subject, projectSubject)
		}
	}
	shared, project := copies[bus.LegionWakeTopic], copies[projectSubject]
	if len(shared) != 1 || len(project) != 1 {
		t.Fatalf("%s: the stream holds %v on %s and %v on %s, want one copy on each", what, shared, bus.LegionWakeTopic, project, projectSubject)
	}
	key := shared[0].msgID
	if raised.keyPrefix && !strings.HasPrefix(key, raised.key) || !raised.keyPrefix && key != raised.key {
		t.Errorf("%s: the shared copy is stored under msg id %q, want the report's key %q (a prefix: %t)", what, key, raised.key, raised.keyPrefix)
	}
	if item := shared[0].item; item.Topic != bus.LegionWakeTopic || item.DedupeKey != key || item.EventID != keyedEventID(key) {
		t.Errorf("%s: the shared copy %v carries topic %s, dedupe key %q and event %s; want %s, its msg id, and the event id made of it",
			what, shared[0], item.Topic, item.DedupeKey, item.EventID, bus.LegionWakeTopic)
	}
	if want := bus.ForwardMsgID(key, projectSubject); project[0].msgID != want {
		t.Errorf("%s: the project copy is stored under msg id %q, want %q", what, project[0].msgID, want)
	}
	if project[0].item.Topic != projectSubject {
		t.Errorf("%s: the project copy carries topic %s, want the subject that stores it, %s", what, project[0].item.Topic, projectSubject)
	}
	if sharedFields, projectFields := envelopeButTopic(t, shared[0].data), envelopeButTopic(t, project[0].data); !reflect.DeepEqual(sharedFields, projectFields) {
		t.Errorf("%s: the two copies differ but for their topic:\nshared:  %s\nproject: %s", what, shared[0].data, project[0].data)
	}
	return shared[0]
}

// requireSharedWakeAlone fails the test unless copies are one copy on the shared wake subject and
// none on any other wake subject, and answers it.
func requireSharedWakeAlone(t *testing.T, what string, copies map[string][]wakeCopy) wakeCopy {
	t.Helper()
	for subject, held := range copies {
		if subject != bus.LegionWakeTopic {
			t.Errorf("%s: the stream holds %v on %s, want the wake on %s alone", what, held, subject, bus.LegionWakeTopic)
		}
	}
	shared := copies[bus.LegionWakeTopic]
	if len(shared) != 1 {
		t.Fatalf("%s: the stream holds %v on %s, want one copy", what, shared, bus.LegionWakeTopic)
	}
	return shared[0]
}

// wakeSubjectConsumer is a pull consumer on the rig's stream that filters subject alone, as a
// daemon's wake durable filters its wake subject, made before anything is stored there so it
// reads from the stream's start.
func wakeSubjectConsumer(t *testing.T, client *bus.Client, name, subject string) *natsgo.Subscription {
	t.Helper()
	js := client.JS()
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: name, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy, DeliverPolicy: natsgo.DeliverAllPolicy,
	}); err != nil {
		t.Fatalf("create the consumer %s of %s: %v", name, subject, err)
	}
	t.Cleanup(func() { _ = js.DeleteConsumer(bus.Stream, name) })
	subscription, err := js.PullSubscribe(subject, name, natsgo.Bind(bus.Stream, name))
	if err != nil {
		t.Fatalf("bind the consumer %s: %v", name, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	return subscription
}

// consumedWakes fetches n messages from consumer, each acknowledged, with a waiting pull bound by
// the test's own deadline, and then requires the consumer to hold no message more, and answers the
// wake reports they carry.
func consumedWakes(t *testing.T, client *bus.Client, consumer *natsgo.Subscription, name string, n int) []wakeCopy {
	t.Helper()
	var read []wakeCopy
	for len(read) < n {
		messages, err := consumer.Fetch(n-len(read), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("the consumer %s read %d messages, want %d: %v", name, len(read), n, err)
		}
		for _, message := range messages {
			copy := wakeCopy{subject: message.Subject, msgID: message.Header.Get(natsgo.MsgIdHdr), data: message.Data}
			if err := json.Unmarshal(message.Data, &copy.item); err != nil {
				t.Fatalf("decode the message %s read on %s: %v", message.Data, message.Subject, err)
			}
			if err := json.Unmarshal([]byte(copy.item.Payload), &copy.report); err != nil {
				t.Fatalf("decode the payload of the message read on %s: %v", message.Subject, err)
			}
			if err := message.Ack(); err != nil {
				t.Fatalf("acknowledge the message read on %s: %v", message.Subject, err)
			}
			read = append(read, copy)
		}
	}
	info, err := client.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the consumer %s: %v", name, err)
	}
	if info.NumPending != 0 {
		t.Fatalf("the consumer %s holds %d messages past the %d it was to read", name, info.NumPending, n)
	}
	return read
}

// requireConsumerHoldsNothing fails the test when the consumer name has any message to deliver.
func requireConsumerHoldsNothing(t *testing.T, client *bus.Client, name string) {
	t.Helper()
	info, err := client.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the consumer %s: %v", name, err)
	}
	if info.NumPending != 0 || info.Delivered.Stream != 0 {
		t.Fatalf("the consumer %s holds %d messages and has delivered through %d, want none", name, info.NumPending, info.Delivered.Stream)
	}
}

// A daemon of today reads the shared wake subject alone, on a consumer that filters it. During the
// move it still gets one wake of each producer of a project's wake, whose project copy it never
// reads.
func TestAWakeOnTheSharedSubjectStillReachesADaemonThatReadsOnlyIt(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	consumer := wakeSubjectConsumer(t, rig.harness.client, "daemon-of-today", bus.LegionWakeTopic)
	producers := wakeProducers()
	raised := make([]wakeRaised, len(producers))
	for i, producer := range producers {
		raised[i] = producer.raise(t, rig, wakeRowProject)
	}
	read := consumedWakes(t, rig.harness.client, consumer, "daemon-of-today", len(producers))
	for i, producer := range producers {
		var got []wakeCopy
		for _, copy := range read {
			if wakeNamed(copy.report, raised[i].kind, raised[i].name) {
				got = append(got, copy)
			}
		}
		if len(got) != 1 || got[0].subject != bus.LegionWakeTopic || got[0].item.Topic != bus.LegionWakeTopic {
			t.Errorf("%s: the daemon that reads %s alone read %v of the wake, want one copy there", producer.site, bus.LegionWakeTopic, got)
		}
	}
}

// Two listeners build one keyed wake, the sweep's role wake of one interval, each at a time of its
// own clock. The first stores its shared copy, and its project copy's publish goes unanswered and
// never reaches the stream (projectCopyHeld, never released); the second meets the duplicate answer
// on the shared subject and stores the project copy, which completes the report, so it logs it
// published. The project copy is the shared copy the stream holds, the first listener's, but for
// its topic, and each subject holds one copy.
func TestARacedKeyedWakeStoresTheWinningEnvelopeOnTheProjectSubject(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	role := rig.role(wakeRowProject)
	second := rig.cfg()
	keepWakingCopy(t, second, role)
	// Both clocks fall in one interval of the sweep (roleWakeInterval), so both name one report
	// (sweptRoleWakeID), a second apart.
	at := time.Now().Truncate(roleWakeInterval).Add(time.Second)
	first := second
	first.now = func() time.Time { return at }
	held, withheld := rig.projectCopyHeld(t, role)
	attemptClock := clocktest.New(time.Unix(0, 0))
	first.client, first.clock = held, attemptClock
	second.client = setupPublishTestClient(t)
	second.now = func() time.Time { return at.Add(time.Second) }
	secondLogs := &lockedBuffer{}
	second.logger = logging.NewWithWriter("second-listener", secondLogs)
	waiting := []keptLaneWait{{lane: keptLane{role: role}, from: 1}}

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		raiseKeptRoleWake(testwait.Context(t), first, role, waiting)
	}()
	endHeldAttempt(t, attemptClock, withheld, func() bool {
		select {
		case <-passed:
			return true
		default:
			return false
		}
	})
	testwait.Receive(t, "the first listener's pass to end", passed)
	if copies := storedWakeCopies(t, rig.harness.client, wakeKindRole, role); len(copies[bus.LegionWakeTopic]) != 1 || len(copies[wakeRowProjectSubject]) != 0 {
		t.Fatalf("the first listener's sweep left %v, want its shared copy alone", copies)
	}
	raiseKeptRoleWake(testwait.Context(t), second, role, waiting)
	if published := secondLogs.Lines("legion wake report published"); !strings.Contains(published, role) || !strings.Contains(published, wakeRowProjectSubject) {
		t.Errorf("the second listener did not log the report it completed as published on both subjects; its log:\n%s", secondLogs.String())
	}
	key := sweptRoleWakeID(role, at)
	shared := requireOneWakeOnEachSubject(t, "the raced sweep wake", storedWakeCopies(t, rig.harness.client, wakeKindRole, role),
		wakeRaised{kind: wakeKindRole, name: role, key: key}, wakeRowProjectSubject)
	if shared.report.At != at.UnixMilli() {
		t.Errorf("the shared copy is dated %d, want the first listener's %d", shared.report.At, at.UnixMilli())
	}
}

// This covers project isolation, not private subject forms, which contracts does not define.
func TestAWakeOfAProjectReachesNoOtherProjectsSubject(t *testing.T) {
	t.Parallel()
	const private, privateSubject = "vault", "notifications.legion.vault.wake"
	rig := newWakeCopiesRig(t)
	consumer := "daemon-of-" + wakeRowProject
	wakeSubjectConsumer(t, rig.harness.client, consumer, wakeRowProjectSubject)
	target := "ses_wake_of_p_" + id.New()
	rig.agentOf(t, target, private)
	rig.recorded(t, target, nil)
	fields, dedupeKey := underNewIdempotencyKey(target, nil)
	sent := rig.sendFrom(t, "ses_wake_of_p_sender", target, fields)
	sent.requireStatus(t, "the send to P's stopped session", http.StatusOK)
	stored, _ := storedCopyOn(t, rig.harness.client, target)
	handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), stored.Sequence)
	awaitNoWakeInFlight(t, rig.deps.wakes)
	requireOneWakeOnEachSubject(t, "P's agent wake", storedWakeCopies(t, rig.harness.client, wakeKindAgent, target),
		wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, dedupeKey)}, privateSubject)
	requireConsumerHoldsNothing(t, rig.harness.client, consumer)
}

// A project's copy of a wake, read by the listener's own durable, is a private stream subject's
// message (bus.ReachesPrivateStreamSubject): it makes no delivery to a session whose row follows
// notifications.legion.>, live or stopped, and no wake of any kind: every wake subject holds the
// planted copy alone before and after the durable reads it (storedWakeReports). The rows are
// written straight to the interest bucket, as a listener of a release that took such a row did,
// the live one's session on consumer delivery, as every live registration is. A session receives
// what its own consumer delivers and nothing else, and the consumer the listener builds for the
// live row (sessionConsumerFilter) filters no subject the copy is on, while the fan-out logs no
// failed delivery of it either. The control is a message on a team topic both rows follow too:
// the live row's consumer filters it, and it wakes the stopped one.
func TestAProjectWakeCopyRaisesNoDeliveryAndNoWake(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const live, stopped = "ses_live_legion_follower", "ses_stopped_legion_follower"
	control := "notifications.team.wake-copy-control"
	topics := []string{contracts.LegionNoticeTopicPrefix + ">", control}
	interests, err := harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	for sessionID, machine := range map[string]string{live: harness.config.machineID, stopped: ""} {
		row := fmt.Appendf(nil, `{"session_id":%q,"machine_id":%q,"topics":[%q,%q],"updated_at":%d,"stopped":%t}`,
			sessionID, machine, topics[0], topics[1], time.Now().UnixMilli(), machine == "")
		if _, err := interests.Put(sessionID, row); err != nil {
			t.Fatalf("store %s's interest row: %v", sessionID, err)
		}
		testwait.Eventually(t, "the listener to hold "+sessionID+"'s interest row", func() bool {
			cached, held := harness.registry.Cached(sessionID)
			return held && cached.MachineID == machine
		})
	}
	if err := harness.sessions.Put(live, session.SessionEntry{
		SelfSubscribed: true, MachineID: harness.config.machineID, Delivery: session.DeliveryConsumer, Epoch: "e",
	}); err != nil {
		t.Fatalf("register %s: %v", live, err)
	}
	testwait.Eventually(t, "the listener's session cache to hold "+live+"'s entry", func() bool {
		_, err := harness.sessions.Get(live)
		return err == nil
	})
	handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
	filters := func(subject string) bool {
		return slices.ContainsFunc(sessionConsumerFilter(live, topics), func(filter string) bool {
			return slices.ContainsFunc(contracts.TopicForms(subject), func(form string) bool { return bus.SubjectContains(filter, form) })
		})
	}

	agent := "ses_wake_copy_subject"
	key := agentWakeKeyOf(agent, id.New())
	report := wakeReport{Kind: wakeKindAgent, Session: agent, At: contracts.NowMillis()}
	item, ok := wakeReportEnvelope(logging.New("test"), report, keyedEventID(key), key)
	if !ok {
		t.Fatal("build the wake report")
	}
	item.Topic = wakeRowProjectSubject
	ack, err := harness.client.JS().Publish(wakeRowProjectSubject, marshalListenerEnvelope(t, item), natsgo.MsgId(bus.ForwardMsgID(key, wakeRowProjectSubject)))
	if err != nil {
		t.Fatalf("store the project copy: %v", err)
	}
	// requirePlantedCopyAlone fails the test unless the stream holds, on its wake subjects, the
	// planted project copy and no other wake report, of any kind or name.
	requirePlantedCopyAlone := func(when string) {
		t.Helper()
		if held := storedWakeReports(t, harness.client); len(held) != 1 || held[0].seq != ack.Sequence || held[0].subject != wakeRowProjectSubject {
			t.Errorf("%s, the stream holds %v on its wake subjects, want the project copy at %d on %s alone", when, held, ack.Sequence, wakeRowProjectSubject)
		}
	}
	requirePlantedCopyAlone("before the durable reads the project copy")
	handFollowedMessage(t, harness.client, handler, ack.Sequence)
	if filters(wakeRowProjectSubject) {
		t.Errorf("the consumer of %s's row %v filters %s, so its relay would deliver the project copy", live, topics, wakeRowProjectSubject)
	}
	if lines := sessionLinesOf(t, harness.logs.String(), item.EventID); len(lines) != 0 {
		t.Errorf("the project copy made the delivery lines %+v, want none", lines)
	}
	requirePlantedCopyAlone("once the durable has read the project copy")

	controlItem := listenerTestEnvelope(control, "wake-copy-control")
	controlAck, err := harness.client.JS().Publish(control, marshalListenerEnvelope(t, controlItem))
	if err != nil {
		t.Fatalf("store the control message: %v", err)
	}
	handFollowedMessage(t, harness.client, handler, controlAck.Sequence)
	if !filters(control) {
		t.Errorf("control: the consumer of %s's row %v does not filter %s", live, topics, control)
	}
	if copies := storedWakeCopies(t, harness.client, wakeKindFollowed, stopped); len(copies[bus.LegionWakeTopic]) != 1 {
		t.Errorf("control: the team message woke %s %v, want one wake on the shared subject", stopped, copies)
	}
}

// sessionLinesOf is every line of the delivery log that names eventID and a session.
func sessionLinesOf(t *testing.T, logs, eventID string) []deliveryRecord {
	t.Helper()
	var found []deliveryRecord
	for line := range strings.Lines(strings.TrimSpace(logs)) {
		var record deliveryRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		if record.EventID == eventID && record.SessionID != "" {
			found = append(found, record)
		}
	}
	return found
}

// The listener_ready report names no project, so it goes on the shared wake subject alone: two
// starts of the ready reports on one server, as a listener's restart makes, each store a report
// there, each under a key of its own, and none on a project's wake subject.
func TestTheListenerReadyReportStaysOnTheSharedSubjectAcrossARestart(t *testing.T) {
	t.Parallel()
	reader := setupPublishTestClient(t)
	for start := 1; start <= 2; start++ {
		client := setupPublishTestClient(t)
		ctx, stop := context.WithCancel(t.Context())
		logs := &lockedBuffer{}
		startListenerReadyReports(ctx, client, logging.NewWithWriter("test", logs), time.Hour)
		// A shared copy precedes the project copy. Wait for the completed report, not just
		// the first stored copy, so cancellation cannot hide an erroneous project publish.
		testwait.Until(t, fmt.Sprintf("start %d's listener_ready report to complete", start), func() (string, bool) {
			shown := logs.String()
			return shown, strings.Contains(shown, "legion wake report published")
		})
		stop()
	}
	copies := storedWakeCopies(t, reader, wakeKindReady, "")
	for subject, held := range copies {
		if subject != bus.LegionWakeTopic {
			t.Errorf("the stream holds the listener_ready reports %v on %s, want them on %s alone", held, subject, bus.LegionWakeTopic)
		}
	}
	reports := copies[bus.LegionWakeTopic]
	if len(reports) != 2 || reports[0].msgID == reports[1].msgID {
		t.Fatalf("the stream holds the listener_ready reports %v, want one for each start, under keys of their own", reports)
	}
	for _, report := range reports {
		if !strings.HasPrefix(report.msgID, "legion.wake.") || report.item.DedupeKey != report.msgID || report.item.EventID != keyedEventID(report.msgID) {
			t.Errorf("the listener_ready report %v is not stored under a key of its own (legion.wake.<id>) with the event id made of it", report)
		}
	}
}

func TestHostWakeAcknowledgesTheOriginalUnderAProjectPublishDeny(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		host bool
	}{
		{"host-acknowledges", true},
		{"both-copies-control-redelivers", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			client := deniedGrantClientOwnedWith(t, nil, nil,
				"notifications.legion.*.wake", "private.*.notifications.legion.*.wake")
			const target = "ses_host_wake_target"
			const durable = "host-wake-proof"
			subject := contracts.LegacyAgentSubject(target)
			js := client.JS()
			sub, err := js.PullSubscribe(subject, durable, natsgo.BindStream(bus.Stream), natsgo.ManualAck(), natsgo.AckWait(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			item := listenerTestEnvelope(subject, "host-wake-original")
			if _, err := client.PublishStoredAck(ctx, subject, item, item.DedupeKey); err != nil {
				t.Fatal(err)
			}
			read := legionEntryRead{made: true, entry: &legionagents.Entry{LegionProject: "acme"}}
			const delay = time.Millisecond
			met := metrics.New()
			var store wakeStore
			if row.host {
				store.hostDropped = met.NewCounter("test_host_wakes_dropped", "Host reports not stored")
			}
			cfg := listenerDeliveryHandlerConfig{
				client: client, logger: logging.NewWithWriter("test", &lockedBuffer{}),
				wakeStore: store, deferredUnplaceable: newUnplaceableDeferrals(delay),
				unplaceableRetryWindow: delay, attemptCache: dedupe.New[bus.MsgKey](time.Minute),
				messagesDelivered: met.NewCounter("test_delivered", "Delivery outcomes"),
				messagesNAKed:     met.NewCounter("test_naked", "Messages given back"),
			}
			take := func() (*natsgo.Msg, *natsgo.MsgMetadata) {
				t.Helper()
				msgs, err := sub.Fetch(1, natsgo.Context(ctx))
				if err != nil || len(msgs) != 1 {
					t.Fatalf("pull original message: got %d, error %v", len(msgs), err)
				}
				metadata, err := msgs[0].Metadata()
				if err != nil {
					t.Fatal(err)
				}
				return msgs[0], metadata
			}
			msg, first := take()
			reportNoRecordWake(cfg, deliveryMessage{mode: durableDelivery, msg: msg, metadata: first}, item, target, read)
			if row.host {
				testwait.Eventually(t, "JetStream acknowledges the original message", func() bool {
					info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
					return err == nil && info.AckFloor.Stream == first.Sequence.Stream &&
						info.NumAckPending == 0
				})
			} else {
				repeated, second := take()
				if second.NumDelivered != 2 || second.Sequence.Stream != first.Sequence.Stream {
					t.Fatalf("control's next delivery = %+v, want redelivery of stream sequence %d", second, first.Sequence.Stream)
				}
				reportNoRecordWake(cfg, deliveryMessage{mode: durableDelivery, msg: repeated, metadata: second}, item, target, read)
			}
			wantCopies := 1
			if row.host {
				wantCopies = 0
			}
			if copies := storedWakeCopies(t, client, wakeKindAgent, target); len(copies) != wantCopies || len(copies[bus.LegionWakeTopic]) != wantCopies {
				t.Fatalf("wakes = %v, want %d shared copies", copies, wantCopies)
			}

			const role = "legion-acme-acme-1-reviewer"
			logs := &lockedBuffer{}
			reporter := newWakeReporter(ctx, client)
			reporter.store = store
			reportRoleWake(&listenerDeps{wakes: reporter}, logging.NewWithWriter("test", logs), role, false)
			if row.host {
				body := registryBody(t, met)
				for _, kind := range []string{"agent_message", "role_message"} {
					if !slices.Contains(strings.Split(body, "\n"), `test_host_wakes_dropped{kind="`+kind+`"} 1`) {
						t.Errorf("missing counted host drop for %s", kind)
					}
				}
				if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies) != 0 {
					t.Fatalf("host stored role wakes: %v", copies)
				}
				return
			}
			testwait.Eventually(t, "the route reports the wake outcome under the same policy", func() bool {
				return logRecords(logs.String(), "legion wake report not published", func(row map[string]any) bool {
					return row["level"] == "WARN" && row["role"] == role
				}) == 1
			})
			if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies) != 1 || len(copies[bus.LegionWakeTopic]) != 1 {
				t.Fatalf("route wakes = %v, want one shared copy", copies)
			}
		})
	}
}

func TestHostWakeStartupSuppressesProjectReports(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		host, private, unresolved bool
	}{
		{name: "host_private", host: true, private: true},
		{name: "host_public", host: true},
		{name: "host_unresolved", host: true, unresolved: true},
		{name: "non_host_public"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			permissions := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
			if row.private {
				permissions.PublishDeny = append(
					[]string{"notifications.legion.*.wake", "private.*.notifications.legion.*.wake"},
					natsgrant.PrivateProjectsRead()...)
			}
			_, uri := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization { users: [
  { user: provisioner, password: provisioner },
  { user: listener, password: listener, permissions: %s }
] }`, grantPermissions(permissions)), []string{"-js"}, false)
			writerURI, listenerURI := asUser(t, uri, "provisioner"), asListenerUser(t, uri)
			bustest.ProvisionURL(t, writerURI, 1)
			client, err := bus.ConnectOwningStream([]string{writerURI}, bus.WithName("host-wake-observer"), bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly("")))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			if row.private {
				bucket := createSyncedBucket(t, client.JS())
				if _, err := bucket.Put("INFRA", []byte("private")); err != nil {
					t.Fatal(err)
				}
				if _, err := bucket.Get("INFRA"); err != nil {
					t.Fatalf("the provisioner could not read the seeded private project: %v", err)
				}
				reader, err := bus.Connect([]string{listenerURI}, bus.WithEnvironment(testnats.SeedOnly("")))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(reader.Close)
				if _, err := bus.OpenKeyValue(t.Context(), reader.Conn, reader.JS(), bus.PrivateProjectsBucket); !errors.Is(err, bus.ErrPublishDenied) {
					t.Fatalf("the listener's listing read = %v; want a broker permission refusal", err)
				}
			}
			agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			const target = "ses_host_wake_startup"
			if !row.unresolved {
				putLegionAgent(t, agents, legionAgentEntry(target, "INFRA-204", "implementer"))
			}

			acks := watchAcks(t, writerURI)
			const machine = "host-wake-startup"
			env := []string{"ENVOY_UNPLACEABLE_RETRY_WINDOW=100ms"}
			if row.host {
				env = append(env, "ENVOY_LISTENER_ROLE=host")
			}
			listener := startListenerProcessAsIs(t, aloneListenerBinary(t), listenerURI, machine, env...)
			t.Cleanup(func() {
				if t.Failed() {
					t.Log(listener.Output.String())
				}
			})
			listener.waitHealthy(t)
			rig := processRig{publisher: client}
			_, seq := rig.store(t, target)
			durable := bus.ListenerDurable(machine)
			if first := acks.answer(t, durable, seq, 1); !first.waited(100 * time.Millisecond) {
				t.Fatalf("initial missing-session wait: %s", first)
			}
			second := acks.answer(t, durable, seq, 2)
			copies := storedWakeCopies(t, client, wakeKindAgent, target)
			want := 2
			if row.host {
				want = 0
			}
			if row.host && len(copies) != 0 || !row.host && (len(copies) != 2 || len(copies[bus.LegionWakeTopic]) != 1 || len(copies[contracts.LegionWakeSubject("infra")]) != 1) {
				t.Fatalf("wake copies = %v, want %d; ack outcome %s", copies, want, second)
			}
			if !second.acknowledged() {
				t.Fatalf("host listener did not acknowledge the original: %s", second)
			}
			testwait.Eventually(t, "JetStream settles the original without a wake retry", func() bool {
				info, err := client.JS().ConsumerInfo(bus.Stream, durable)
				return err == nil && info.AckFloor.Stream >= seq && info.NumAckPending == 0
			})
			if row.host {
				status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
				if status != http.StatusOK || !slices.ContainsFunc(strings.Split(body, "\n"), func(line string) bool {
					return strings.HasPrefix(line, "envoy_listener_host_wakes_dropped_total{") &&
						strings.Contains(line, `kind="agent_message"`) && strings.HasSuffix(line, "} 1")
				}) {
					t.Fatalf("host listener did not count the dropped wake; metrics status %d", status)
				}
			}
			const role = "legion-infra-infra-205-reviewer"
			status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish",
				`{"topic":"notifications.role.`+role+`","message":"wake the unheld role"}`)
			if status != http.StatusNotFound {
				t.Fatalf("publish to unheld role returned %d: %s", status, body)
			}
			if row.host {
				status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
				if status != http.StatusOK || !slices.Contains(strings.Split(body, "\n"), `envoy_listener_host_wakes_dropped_total{kind="role_message"} 1`) {
					t.Fatalf("the role route did not count the host drop, metrics status %d", status)
				}
				if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies) != 0 {
					t.Fatalf("the role route stored host wakes: %v", copies)
				}
			} else {
				testwait.Eventually(t, "the non-host role route retains both wake copies", func() bool {
					copies := storedWakeCopies(t, client, wakeKindRole, role)
					return len(copies) == 2 && len(copies[bus.LegionWakeTopic]) == 1 &&
						len(copies[contracts.LegionWakeSubject("infra")]) == 1
				})
			}
			if row.host {
				const direct = "ses_host_wake_direct"
				status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/send",
					`{"target_session":"`+direct+`","message":"wake the missing agent"}`)
				if status != http.StatusNotFound {
					t.Fatalf("send to the missing agent returned %d: %s", status, body)
				}
				status, body = callListener(t, listener.port, http.MethodGet, "/metrics", "")
				if status != http.StatusOK || !slices.Contains(strings.Split(body, "\n"), `envoy_listener_host_wakes_dropped_total{kind="agent_message"} 2`) {
					t.Fatalf("the send route did not count the second agent drop, metrics status %d", status)
				}
				if copies := storedWakeCopies(t, client, wakeKindAgent, direct); len(copies) != 0 {
					t.Fatalf("the send route stored host wakes: %v", copies)
				}
			}
			testwait.Eventually(t, "the listener stores readiness on the shared subject", func() bool {
				copies := storedWakeCopies(t, client, wakeKindReady, "")
				return len(copies) == 1 && len(copies[bus.LegionWakeTopic]) == 1
			})
		})
	}
}

func TestHostWakeSweepAndFollowedReportsSettleWithoutStoring(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	cfg := rig.cfg()
	met := metrics.New()
	cfg.wakeStore.hostDropped = met.NewCounter("test_host_wakes_dropped", "Host reports not stored")
	cfg.wakesWithoutProject = newWakesWithoutProjectCounter(met)

	role := rig.role(wakeRowProject)
	keepWakingCopy(t, cfg, role)
	raiseKeptRoleWake(testwait.Context(t), cfg, role, []keptLaneWait{{lane: keptLane{role: role}, from: 1}})
	if copies := storedWakeCopies(t, rig.harness.client, wakeKindRole, role); len(copies) != 0 {
		t.Fatalf("host sweep stored role wakes: %v", copies)
	}

	const follower = "ses_host_wake_followed"
	const topic = "notifications.team.host-wake-followed"
	putWakeFollower(t, rig.harness, follower, topic, true)
	cfg.clock = clocktest.New(cfg.now().Truncate(followedWakeInterval).Add(time.Minute))
	item := listenerTestEnvelope(topic, "host-followed-original")
	message := deliveryMessage{metadata: &natsgo.MsgMetadata{NumDelivered: 1}}
	for range 2 {
		if reportFollowedWakes(cfg, message, item, nil) {
			t.Fatal("a suppressed followed wake requested redelivery")
		}
	}
	if copies := storedWakeCopies(t, rig.harness.client, wakeKindFollowed, follower); len(copies) != 0 {
		t.Fatalf("host follower stored wakes: %v", copies)
	}
	body := registryBody(t, met)
	for _, kind := range []string{"role_message", "followed_topic"} {
		if !slices.Contains(strings.Split(body, "\n"), `test_host_wakes_dropped{kind="`+kind+`"} 1`) {
			t.Errorf("expected one counted host drop for %s", kind)
		}
	}
	if got, shown := noProjectCounts(t, met)[[2]string{wakeKindFollowed, "no_entry"}]; !shown || got != 0 {
		t.Fatalf("the host follower looked up a missing project entry for a report it must drop: metric %d (shown: %t), want 0", got, shown)
	}
}
