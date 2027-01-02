package main

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	wakeRowProject        = "acme"
	wakeRowProjectSubject = "notifications.legion.acme.wake"
	wakeRowOtherSubject   = "notifications.legion.other.wake"
	wakeRowPrincipal      = "system:serviceaccount:dispatch:wake-rows"
)

type wakeCopiesRig struct {
	*senderLimitRig
	agents *legionagents.Store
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

func (rig *wakeCopiesRig) cfg() listenerDeliveryHandlerConfig {
	return *rig.deps.delivery
}

func (rig *wakeCopiesRig) role(project string) string {
	return legionclaim.RoleToken(project, fmt.Sprintf("%s-%d", strings.ToUpper(project), rig.issues.Add(1)), "reviewer")
}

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

func (rig *wakeCopiesRig) sendMarked(t *testing.T, target, role, sourceSession string) (int, string) {
	t.Helper()
	body := map[string]any{"target_session": target, "role": role, "source": "dispatch", "message": "for the role's holder"}
	if sourceSession != "" {
		body["source_session"] = sourceSession
		project := strings.ToUpper(roleWakeProject(role).token)
		body["payload"] = fmt.Sprintf(`{"id":1,"type":"comment.created","project":%q,"issue_key":%q,"actor":{"kind":"user","id":"alice"},"payload":{}}`, project, project+"-1")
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

func (rig *wakeCopiesRig) publishToRole(t *testing.T, role string) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", messageJSON(t, map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "message": "is anyone there?",
	}, nil)))
	return recorder.Code, recorder.Body.String()
}

func (rig *wakeCopiesRig) publishKeptToRole(t *testing.T, role, sender string) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", messageJSON(t, roleMessage(role, sender, "for the role's next holder"), nil)))
	return recorder.Code, recorder.Body.String()
}

func (rig *wakeCopiesRig) store(t *testing.T, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.EventID, item.Topic, err)
	}
	return ack.Sequence
}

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

type wakeRaised struct {
	kind, name, key string
	messages        []string
}

type wakeProducer struct {
	site  string
	raise func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised
}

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
				return wakeRaised{kind: wakeKindRole, name: role}
			},
		},
		{
			site: "send_role.go keepRoleSend: a marked send kept for the role's next holder",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				status, body := rig.sendMarked(t, "ses_wake_row_kept_"+id.New(), role, "ses_wake_row_kept_sender")
				if status != http.StatusAccepted {
					t.Fatalf("the marked send to %s that names its sender: status %d, body %s; want 202 kept", role, status, body)
				}
				awaitNoWakeInFlight(t, rig.deps.wakes)
				return wakeRaised{kind: wakeKindRole, name: role, messages: []string{answeredEventID(t, body)}}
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
				return wakeRaised{kind: wakeKindRole, name: role}
			},
		},
		{
			site: "confirmed.go roleSend.noHolder: a role publish kept for the role's next holder",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				status, body := rig.publishKeptToRole(t, role, "ses_wake_row_publish_kept_sender")
				if status != http.StatusAccepted {
					t.Fatalf("the publish from a sender to %s, which no session holds: status %d, body %s; want 202 kept", role, status, body)
				}
				awaitNoWakeInFlight(t, rig.deps.wakes)
				return wakeRaised{kind: wakeKindRole, name: role, messages: []string{answeredEventID(t, body)}}
			},
		},
		{
			site: "role_keep_sweep.go raiseKeptRoleWake: the sweep's role wake",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				role := rig.role(project)
				cfg := rig.cfg()
				kept := keptWakingCopy(t, cfg, role, "wake-row-kept-"+role)
				raiseKeptRoleWake(testwait.Context(t), cfg, role, []keptLaneWait{{lane: keptLane{role: role}, from: 1}})
				return wakeRaised{kind: wakeKindRole, name: role, messages: []string{kept}}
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
				return wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, bus.MsgIDKey(contracts.Envelope{DedupeKey: dedupeKey}))}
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
				return wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, bus.MsgIDKey(item))}
			},
		},
		{
			site: "unplaceable_delivery.go reportNoRecordWake: the durable's agent wake for a copy on Dispatch's form",
			raise: func(t *testing.T, rig *wakeCopiesRig, project string) wakeRaised {
				target := "ses_wake_row_form_" + id.New()
				rig.agentOf(t, target, project)
				item := listenerTestEnvelope(contracts.AgentSubject("INFRA", target), "wake-row-form-"+target)
				item.Source = "dispatch"
				ack, err := rig.harness.client.JS().Publish(formSubject(t, "INFRA", target), marshalListenerEnvelope(t, item))
				if err != nil {
					t.Fatalf("store a copy on Dispatch's form for %s: %v", target, err)
				}
				handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), ack.Sequence)
				return wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, bus.MsgIDKey(item))}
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
				return wakeRaised{kind: wakeKindFollowed, name: follower}
			},
		},
	}
}

func keepWakingCopy(t *testing.T, cfg listenerDeliveryHandlerConfig, role string) {
	t.Helper()
	keptWakingCopy(t, cfg, role, "wake-row-kept-"+role)
}

func keptWakingCopy(t *testing.T, cfg listenerDeliveryHandlerConfig, role, key string) string {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on %s's kept lane: %v", role, err)
	}
	if kept.item.EventID == "" {
		t.Fatalf("the copy kept on %s's kept lane has no event id", role)
	}
	return kept.item.EventID
}

func answeredEventID(t *testing.T, body string) string {
	t.Helper()
	var answer struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.EventID == "" {
		t.Fatalf("the kept answer %s names no event id (%v)", body, err)
	}
	return answer.EventID
}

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

func envelopeButTopic(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("decode a stored envelope %s: %v", data, err)
	}
	delete(fields, "topic")
	return fields
}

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
	if raised.key != "" && key != id.Keyed(raised.key) {
		t.Errorf("%s: the shared copy is stored under msg id %q, want %q, which is made of %q", what, key, id.Keyed(raised.key), raised.key)
	}
	if item := shared[0].item; item.Topic != bus.LegionWakeTopic || item.DedupeKey != key || item.EventID != key {
		t.Errorf("%s: the shared copy %v carries topic %s, dedupe key %q and event %s; want %s, and its msg id as both",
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

func TestARacedKeyedWakeStoresTheWinningEnvelopeOnTheProjectSubject(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	role := rig.role(wakeRowProject)
	second := rig.cfg()
	keepWakingCopy(t, second, role)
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
		wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, bus.MsgIDKey(contracts.Envelope{DedupeKey: dedupeKey}))}, privateSubject)
	requireConsumerHoldsNothing(t, rig.harness.client, consumer)
}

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
	key := agentWakeKeyOf(agent, bus.MsgIDKey(contracts.Envelope{DedupeKey: id.New()}))
	report := wakeReport{Kind: wakeKindAgent, Session: agent, At: contracts.NowMillis()}
	item, ok := wakeReportEnvelope(logging.New("test"), report, key)
	if !ok {
		t.Fatal("build the wake report")
	}
	item.Topic = wakeRowProjectSubject
	ack, err := harness.client.JS().Publish(wakeRowProjectSubject, marshalListenerEnvelope(t, item), natsgo.MsgId(bus.ForwardMsgID(item.DedupeKey, wakeRowProjectSubject)))
	if err != nil {
		t.Fatalf("store the project copy: %v", err)
	}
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

func TestTheListenerReadyReportStaysOnTheSharedSubjectAcrossARestart(t *testing.T) {
	t.Parallel()
	reader := setupPublishTestClient(t)
	for start := 1; start <= 2; start++ {
		client := setupPublishTestClient(t)
		ctx, stop := context.WithCancel(t.Context())
		logs := &lockedBuffer{}
		began := time.Now()
		startListenerReadyReports(ctx, newWakeReporter(newTestReportKeeper(t, clock.Real()), client), logging.NewWithWriter("test", logs), time.Hour)
		testwait.Until(t, fmt.Sprintf("start %d's listener_ready report to complete", start), func() (string, bool) {
			shown := logs.String()
			return shown, len(linesIn(shown, "legion wake report published", nil)) == 1 || readyReportFoundStored(shown, began)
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
		if len(report.msgID) != len(id.New()) || report.item.DedupeKey != report.msgID || report.item.EventID != report.msgID {
			t.Errorf("the listener_ready report %v is not stored under an id of its own, which is its dedupe key and event id too", report)
		}
	}
}

func readyReportFoundStored(logs string, began time.Time) bool {
	for _, line := range linesIn(logs, "legion wake report was already stored", nil) {
		logged, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["time"]))
		attempts, counted := line["attempts"].(float64)
		if err == nil && counted && attempts > 1 && logged.Sub(began) >= wakeReportAttempt {
			return true
		}
	}
	return false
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
			client := deniedGrantClient(t, "notifications.legion.*.wake", bus.PrivateLegionWakeSubjects())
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
			cfg := listenerDeliveryHandlerConfig{
				client: client, logger: logging.NewWithWriter("test", &lockedBuffer{}),
				wakesSharedOnly: row.host, deferredUnplaceable: newUnplaceableDeferrals(delay),
				unplaceableRetryWindow: delay, ledger: dedupe.NewMemory(deliveryHandlingLimit + ledgerTakeoverMargin),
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
			answers, err := client.Conn.SubscribeSync(msg.Reply)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = answers.Unsubscribe() })
			if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			reportNoRecordWake(cfg, deliveryMessage{mode: durableDelivery, msg: msg, metadata: first}, item, target, target, read, dedupe.Attempt{})
			if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			want := "-NAK "
			if row.host {
				want = "+ACK"
			}
			if answer, err := answers.NextMsg(0); err != nil || !strings.HasPrefix(string(answer.Data), want) {
				t.Fatalf("the handler's answer to the original message: %v (error %v), want one that starts %q", answer, err, want)
			}
			if row.host {
				testwait.Eventually(t, "JetStream acknowledges the original message", func() bool {
					info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
					return err == nil && info.AckFloor.Stream == first.Sequence.Stream &&
						info.NumAckPending == 0 && info.Delivered.Consumer == 1
				})
			} else {
				repeated, second := take()
				if second.NumDelivered != 2 || second.Sequence.Stream != first.Sequence.Stream {
					t.Fatalf("control's next delivery = %+v, want redelivery of stream sequence %d", second, first.Sequence.Stream)
				}
				reportNoRecordWake(cfg, deliveryMessage{mode: durableDelivery, msg: repeated, metadata: second}, item, target, target, read, dedupe.Attempt{})
			}
			copies := storedWakeCopies(t, client, wakeKindAgent, target)
			if len(copies) != 1 || len(copies[bus.LegionWakeTopic]) != 1 {
				t.Fatalf("wakes = %v, want exactly one shared copy", copies)
			}
		})
	}
}

func TestAHostListenerStoresEachWakeOnTheSharedSubjectAloneWhereItMayPublishTheProjectCopy(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	rig.deps.delivery.wakesSharedOnly = true
	rig.deps.wakes.store = rig.deps.delivery.wakeStore()
	for _, producer := range wakeProducers() {
		t.Run(producer.site, func(t *testing.T) {
			raised := producer.raise(t, rig, wakeRowProject)
			requireSharedWakeAlone(t, producer.site, storedWakeCopies(t, rig.harness.client, raised.kind, raised.name))
		})
	}
}

func TestAListenerStartedWithTheHostRoleStoresARouteWakeOnTheSharedSubjectAlone(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{})
	publishToRole := func(t *testing.T, listener *listenerProcess, _ *bus.Client) (kind, field, name string) {
		t.Helper()
		role := legionclaim.RoleToken(wakeRowProject, "ACME-1", "reviewer")
		status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish",
			fmt.Sprintf(`{"topic":%q,"message":"is anyone there?"}`, contracts.RoleTopicPrefix+role))
		if status != http.StatusNotFound {
			t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
		}
		return wakeKindRole, "role", role
	}
	// The shared token may not publish to a private project's role, and no such rule holds for Dispatch's endpoint.
	sendToAgent := func(t *testing.T, listener *listenerProcess, reader *bus.Client) (kind, field, name string) {
		t.Helper()
		const target = "ses_private_wake_target"
		agents, err := legionagents.Open(testwait.Context(t), reader.Conn, legionagents.WithReplicas(1))
		if err != nil {
			t.Fatalf("open the legion agent registry: %v", err)
		}
		putLegionAgent(t, agents, legionagents.Entry{
			SessionID: target, LegionProject: wakeRowProject, Issue: "ACME-1", Role: "implementer",
			RoleToken: legionclaim.RoleToken(wakeRowProject, "ACME-1", "implementer"), Title: "a released agent of " + wakeRowProject,
			Harness: "omp", StartedAt: "2026-12-09T00:00:00Z",
		})
		listener.awaitEndpoints(t, true)
		// An endpoint drops a request whose answer would go outside Dispatch's own inbox.
		dispatch := testnats.Connect(t, reader.Conn.ConnectedUrl(), natsgo.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)))
		request := resolveRequest(dispatchItem(target), target, map[string]any{"handoff": false})
		testwait.Until(t, "the listener to answer Dispatch that it knows no session "+target, func() (map[string]any, bool) {
			got := askEndpoint(t, dispatch, native.DispatchEndpointSendsResolve, request)
			return got, got["outcome"] == listenerwire.DispatchOutcomeUnknown
		})
		return wakeKindAgent, "session", target
	}
	for _, row := range []struct {
		name, machine string
		env           []string
		private       string
		raise         func(*testing.T, *listenerProcess, *bus.Client) (kind, field, name string)
		shared        int
		projectCopies int
	}{
		{"host", "host-wake-host", []string{bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost}, "VAULT", publishToRole, 1, 0},
		{"control: a listener of no role", "host-wake-plain", nil, "VAULT", publishToRole, 1, 1},
		{"a listener of no role, and the project is private", endpointsMachine, []string{dispatchEndpointsEnv + "=on"}, "ACME", sendToAgent, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			reader := setupPublishTestClientOn(t, uri)
			if _, err := createSyncedBucket(t, reader.JS()).Put(row.private, []byte("private")); err != nil {
				t.Fatalf("make %s private: %v", row.private, err)
			}
			listener := startListenerProcess(t, binary, uri, row.machine, row.env...)
			listener.waitHealthy(t)
			kind, field, name := row.raise(t, listener, reader)
			testwait.Until(t, "the listener's record that it stored every copy of the wake of "+name, func() (string, bool) {
				output := listener.Output.String()
				return output, storedWakeRecorded(output, kind, field, name)
			})
			copies := storedWakeCopies(t, reader, kind, name)
			if len(copies[bus.LegionWakeTopic]) != row.shared || len(copies[wakeRowProjectSubject]) != row.projectCopies {
				t.Fatalf("the stream holds the wake of %s %v, want %d copies on %s and %d on %s", name, copies, row.shared, bus.LegionWakeTopic, row.projectCopies, wakeRowProjectSubject)
			}
		})
	}
}

func TestAListenerStartedWithTheHostRoleAcknowledgesAnAgentWakeUnderAProjectPublishDeny(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{})
	const target = "ses_host_deny_target"
	reported := fmt.Sprintf("%s{delivery_status=%q}", listenerDurableOutcomesMetric, "wake_reported")
	const naked = "envoy_messages_naked_total"
	for _, row := range []struct {
		name, machine string
		env           []string
		host          bool
	}{
		{"host", "host-deny-host", []string{bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost}, true},
		{"control: a listener of no role", "host-deny-plain", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			seed, public := testnats.User(t)
			uri := testnats.StartNkeyDenied(t, public, "notifications.legion.*.wake", bus.PrivateLegionWakeSubjects())
			reader := setupPublishTestClientOn(t, uri)
			agents, err := legionagents.Open(ctx, reader.Conn, legionagents.WithReplicas(1))
			if err != nil {
				t.Fatalf("open the legion agent registry: %v", err)
			}
			if _, err := agents.Put(ctx, legionagents.Entry{
				SessionID: target, LegionProject: wakeRowProject, Issue: "ACME-1", Role: "implementer",
				RoleToken: legionclaim.RoleToken(wakeRowProject, "ACME-1", "implementer"), Title: "a released agent of " + wakeRowProject,
				Harness: "omp", StartedAt: "2026-12-09T00:00:00Z",
			}); err != nil {
				t.Fatalf("write %s's registry entry naming %s: %v", target, wakeRowProject, err)
			}
			env := append([]string{bus.NkeySeedEnvVar + "=" + seed, "ENVOY_UNPLACEABLE_RETRY_WINDOW=1s"}, row.env...)
			listener := startListenerProcess(t, binary, uri, row.machine, env...)
			listener.waitHealthy(t)
			testwait.Until(t, "the listener to read "+target+"'s registry entry", func() (string, bool) {
				status, body := callListener(t, listener.port, http.MethodGet, "/v1/legion/agents/sessions/"+target, "")
				if status != http.StatusOK {
					return body, false
				}
				var entry struct {
					LegionProject string `json:"legion_project"`
				}
				return body, json.Unmarshal([]byte(body), &entry) == nil && entry.LegionProject == wakeRowProject
			})
			subject := contracts.LegacyAgentSubject(target)
			item := listenerTestEnvelope(subject, "host-deny-original")
			stored, err := reader.PublishStoredAck(ctx, subject, item, item.DedupeKey)
			if err != nil {
				t.Fatal(err)
			}
			scraped := testwait.Until(t, "the listener to report the wake or give the message back after its retry wait", func() (string, bool) {
				status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
				return body, status == http.StatusOK && (counterValue(t, body, reported) > 0 || counterValue(t, body, naked) > 1)
			})
			if got := counterValue(t, scraped, reported) > 0; got != row.host {
				t.Fatalf("the listener reported the wake: %t, want %t; its /metrics:\n%s", got, row.host, scraped)
			}
			if row.host {
				durable := bus.ListenerDurable(row.machine)
				testwait.Until(t, "the durable "+durable+" to acknowledge the original message", func() (string, bool) {
					info, err := reader.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
					if err != nil {
						return err.Error(), false
					}
					return fmt.Sprintf("acknowledgement floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= stored.Sequence
				})
			}
			copies := storedWakeCopies(t, reader, wakeKindAgent, target)
			if len(copies) != 1 || len(copies[bus.LegionWakeTopic]) != 1 {
				t.Fatalf("the stream holds the agent wake %v, want one copy on %s alone", copies, bus.LegionWakeTopic)
			}
		})
	}
}

func storedWakeRecorded(output, kind, field, name string) bool {
	for line := range strings.Lines(output) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		if _, stored := record["subjects"]; stored && record["kind"] == kind && record[field] == name {
			return true
		}
	}
	return false
}

func TestEachRoleWakeNamesTheKeptMessagesItIsForAndAWakeThatKeepsNothingNamesNone(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	named := map[string]string{}
	for _, producer := range wakeProducers() {
		raised := producer.raise(t, rig, wakeRowProject)
		shared := storedWakeCopies(t, rig.harness.client, raised.kind, raised.name)[bus.LegionWakeTopic]
		if len(shared) != 1 {
			t.Errorf("%s: the stream holds %v on %s, want one wake", producer.site, shared, bus.LegionWakeTopic)
			continue
		}
		if got := shared[0].report.Messages; !slices.Equal(got, raised.messages) {
			t.Errorf("%s: the wake names the messages %q, want %q", producer.site, got, raised.messages)
		}
		for _, message := range shared[0].report.Messages {
			if earlier, twice := named[message]; twice {
				t.Errorf("%s: the wake names %s, which the wake of %s named", producer.site, message, earlier)
			}
			named[message] = producer.site
		}
	}
	if len(named) != 3 {
		t.Errorf("the wakes name %d kept messages, want the three kept copies: %v", len(named), named)
	}
}

func TestASweptWakeNamesEachWaitingCopyOnceInReportsOfAtMostTheCap(t *testing.T) {
	t.Parallel()
	var ids []string
	for i := range listenerwire.MaxLegionWakeMessages + 1 {
		ids = append(ids, fmt.Sprintf("event-%d", i))
	}
	reports := sweptWakeMessages(append(append([]string{"", ids[0]}, ids...), ids[listenerwire.MaxLegionWakeMessages], ""))
	if len(reports) != 2 || !slices.Equal(reports[0], ids[:listenerwire.MaxLegionWakeMessages]) || !slices.Equal(reports[1], ids[listenerwire.MaxLegionWakeMessages:]) {
		t.Errorf("the reports of %d distinct events, twice two of them and two empty ids name %q, want the first %d and then the last one",
			len(ids), reports, listenerwire.MaxLegionWakeMessages)
	}
	if none := sweptWakeMessages([]string{"", ""}); len(none) != 1 || none[0] != nil {
		t.Errorf("the reports of no event name %q, want one report that names none", none)
	}
}

func TestASweepAfterARestartNamesTheCopiesTheFirstReportLeftOutInEachLaterSweep(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	role := rig.role(wakeRowProject)
	first := rig.cfg()
	var kept []string
	for i := range listenerwire.MaxLegionWakeMessages + 1 {
		kept = append(kept, keptWakingCopy(t, first, role, fmt.Sprintf("wake-row-many-%s-%d", role, i)))
	}
	at := time.Now().Truncate(roleWakeInterval).Add(time.Second)
	most := listenerwire.MaxLegionWakeMessages
	first.wakeStore().publishSweptRoleWake(testwait.Context(t), first.clk(), first.client, first.logger, first.wakesWithoutProject, role, at,
		append(append([]string{""}, kept[:most]...), kept[0]))
	if shared := storedWakeCopies(t, rig.harness.client, wakeKindRole, role)[bus.LegionWakeTopic]; len(shared) != 1 || !slices.Equal(shared[0].report.Messages, kept[:most]) {
		t.Fatalf("the first listener's one report left %v, want one wake that names the first %d copies", shared, most)
	}

	waiting := []keptLaneWait{{lane: keptLane{role: role}, from: 1}}
	replaced := rig.cfg()
	replaced.client = setupPublishTestClient(t)
	replaced.now = func() time.Time { return at }
	raiseKeptRoleWake(testwait.Context(t), replaced, role, waiting)
	if shared := storedWakeCopies(t, rig.harness.client, wakeKindRole, role)[bus.LegionWakeTopic]; len(shared) != 2 ||
		!slices.Equal(shared[0].report.Messages, kept[:most]) || !slices.Equal(shared[1].report.Messages, kept[most:]) {
		t.Fatalf("the same-interval sweep left %v, want the original report and one report for the 33rd copy", shared)
	}
	for sweep := 1; sweep <= 2; sweep++ {
		restarted := rig.cfg()
		restarted.client = setupPublishTestClient(t)
		later := at.Add(time.Duration(sweep) * roleWakeInterval)
		restarted.now = func() time.Time { return later }
		raiseKeptRoleWake(testwait.Context(t), restarted, role, waiting)
		key := sweptRoleWakeID(role, later)
		firstKey := id.Keyed(listenerwire.WakeDeliveryKey(key, kept[:most]))
		secondKey := id.Keyed(listenerwire.WakeDeliveryKey(key, kept[most:]))
		named := map[string]int{}
		reports := 0
		for _, copy := range storedWakeCopies(t, rig.harness.client, wakeKindRole, role)[bus.LegionWakeTopic] {
			if copy.msgID != firstKey && copy.msgID != secondKey {
				continue
			}
			reports++
			if len(copy.report.Messages) > most {
				t.Errorf("sweep %d: the wake %s names %d messages, more than %d", sweep, copy, len(copy.report.Messages), most)
			}
			for _, message := range copy.report.Messages {
				named[message]++
			}
		}
		if reports != 2 || len(named) != len(kept) {
			t.Errorf("sweep %d after the restart stored %d reports that name %d distinct copies, want 2 reports that name all %d",
				sweep, reports, len(named), len(kept))
		}
		for _, message := range kept {
			if named[message] != 1 {
				t.Errorf("sweep %d after the restart names the copy %s %d times, want once", sweep, message, named[message])
			}
		}
	}
}
