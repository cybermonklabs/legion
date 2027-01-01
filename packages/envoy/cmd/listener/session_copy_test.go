package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const formEpoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"

func startGrantedServer(t *testing.T, grant natsgrant.Permissions) (server *testnats.Granted, seed string) {
	t.Helper()
	seed, public := testnats.User(t)
	server = testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	bustest.ProvisionURL(t, server.AdminURL, 1)
	return server, seed
}

func connectOwner(t *testing.T, server *testnats.Granted) *bus.Client {
	t.Helper()
	owner, err := bus.ConnectOwningStream([]string{server.AdminURL}, heldClient(t, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly("")))...)
	if err != nil {
		t.Fatalf("create the stream as the admin: %v", err)
	}
	t.Cleanup(owner.Close)
	return owner
}

func grantsBesideDispatch(machine string) map[string]natsgrant.Permissions {
	return map[string]natsgrant.Permissions{
		natsgrant.KindDispatch:         natsgrant.FamilyDeny(natsgrant.Dispatch(machine, storeWords), natsgrant.FamilyGrantDispatch),
		natsgrant.KindDispatchListener: natsgrant.FamilyDeny(natsgrant.DispatchListener(machine, storeWords), natsgrant.FamilyGrantDispatchListener),
	}
}

// newDispatchSendRig serves the send route on a NATS user that holds grant and nothing more. The rig's
// own stores and its reads of the stream use the server's admin.
func newDispatchSendRig(t *testing.T, grant natsgrant.Permissions) *senderLimitRig {
	t.Helper()
	server, seed := startGrantedServer(t, grant)
	return newDispatchSendRigThrough(t, server, seed, server.URL())
}

func newDispatchSendRigThrough(t *testing.T, server *testnats.Granted, seed, url string) *senderLimitRig {
	t.Helper()
	owner := connectOwner(t, server)
	granted, err := bus.Connect([]string{url}, heldClient(t, bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(granted.Close)
	rig := newSenderLimitRigOn(t, owner, server.AdminURL)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	rig.deps.client = granted
	rig.deps.delivery.client, rig.deps.delivery.keepPublish = granted, granted.PublishStoredAckKeptFor
	rig.deps.consumers.relay = &originRelay{origins: &sessionRelays{
		ctx: t.Context(), cfg: listenerDeliveryHandlerConfig{client: granted}, logger: rig.harness.config.logger,
	}}
	return rig
}

// originRelay runs no relay, and writes a direct Send's origin with the listener's own code.
type originRelay struct {
	recordingRelay
	origins *sessionRelays
}

func (r *originRelay) recordDirectSendOrigin(attempt bus.DirectSendAttempt, publication bus.DirectSendPublication) <-chan struct{} {
	return r.origins.recordDirectSendOrigin(attempt, publication)
}

func (rig *senderLimitRig) sendAs(t *testing.T, principal, target string, fields map[string]any) limitedAnswer {
	t.Helper()
	request := postJSON("/v1/messages/send", messageJSON(t, map[string]any{
		"target_session": target, "source": "dispatch", "message": countedMessage, "idempotency_key": uuid.NewString(),
	}, fields))
	if principal != "" {
		request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
	}
	return serveLimited(t, rig.mux, rig.harness.logs.String, request)
}

func (rig *senderLimitRig) enroll(t *testing.T, target string) map[string]any {
	t.Helper()
	if err := rig.deps.sessions.Put(target, session.SessionEntry{
		MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"steer"}, Delivery: session.DeliveryConsumer, Epoch: formEpoch,
	}); err != nil {
		t.Fatalf("register %s: %v", target, err)
	}
	return map[string]any{"message_id": uuid.NewString(), "attempt": 1}
}

func (rig *senderLimitRig) storedBy(t *testing.T, act func()) (copies []*natsgo.RawStreamMsg, enrolledOrigins int) {
	t.Helper()
	js := rig.harness.client.JS()
	before := len(streamMessages(t, js, bus.Stream))
	act()
	for _, msg := range streamMessages(t, js, bus.Stream)[before:] {
		if strings.HasPrefix(msg.Subject, bus.DirectSendReceiptPrefix) {
			enrolledOrigins++
		} else {
			copies = append(copies, msg)
		}
	}
	return copies, enrolledOrigins
}

func decodeStored(t *testing.T, msg *natsgo.RawStreamMsg) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		t.Fatalf("decode the message on %s: %v", msg.Subject, err)
	}
	return item
}

// TestEachPublisherWritesItsOwnSessionForm proves, under the grant that each publisher holds, where the
// listener stores each copy for one session, and that the copy keeps the message id and the dedupe key
// that it has on the agent subject.
func TestEachPublisherWritesItsOwnSessionForm(t *testing.T) {
	t.Parallel()
	for kind, grant := range grantsBesideDispatch("form-dispatch") {
		t.Run("the send route, for Dispatch, as "+kind, func(t *testing.T) {
			t.Parallel()
			rig := newDispatchSendRig(t, grant)
			for _, row := range []struct {
				name, target, project string
				enrolled, marked      bool
				unkeyed               bool
				keepFor               string
			}{
				{name: "a direct message for a project", target: "ses_form_project", project: formProject},
				{name: "a direct message without a project", target: "ses_form_projectless", project: contracts.NoProject},
				{name: "a message without an idempotency key", target: "ses_form_unkeyed", project: formProject, unkeyed: true},
				{name: "an enrolled direct send", target: "ses_form_enrolled", project: formProject, enrolled: true},
				{name: "a send marked with a role that its target holds", target: "ses_form_marked", project: formProject, marked: true},
				{name: "a marked send with a keep time", target: "ses_form_timed", project: formProject, marked: true, keepFor: "1h"},
				{name: "a direct message that names no project", target: "ses_form_absent"},
				{name: "an enrolled direct send that names no project", target: "ses_form_absent_enrolled", enrolled: true},
			} {
				t.Run(row.name, func(t *testing.T) {
					agent, key := contracts.LegacyAgentSubject(row.target), uuid.NewString()
					subject, topic, epoch, wantOrigins := agent, agent, "", 0
					fields := map[string]any{"idempotency_key": key}
					if row.project != "" {
						fields["project"] = row.project
						subject, topic = "notifications.dispatch.agent."+row.project+"."+row.target, "notifications.agent."+row.project+"."+row.target
					}
					if row.unkeyed {
						fields["idempotency_key"] = nil
					}
					if row.keepFor != "" {
						fields["keep_for"] = row.keepFor
					}
					switch {
					case row.enrolled:
						fields["direct_send"], epoch, wantOrigins = rig.enroll(t, row.target), formEpoch, 1
					case row.marked:
						fields["role"] = row.target
						claimRole(t, rig.deps, row.target, row.target)
					default:
						rig.live(t, row.target, nil)
					}

					var answer limitedAnswer
					stored, origins := rig.storedBy(t, func() { answer = rig.sendAs(t, testDispatchPrincipal, row.target, fields) })

					answer.requireStatus(t, row.name, http.StatusOK)
					if len(stored) != 1 || stored[0].Subject != subject {
						t.Fatalf("the send stored %d messages, the first on %s; want one, on %s", len(stored), firstSubject(stored), subject)
					}
					item := decodeStored(t, stored[0])
					if item.EventID != answer.EventID || item.Topic != topic {
						t.Errorf("the copy is event %s with the topic %s, want the answer's %s with %s", item.EventID, item.Topic, answer.EventID, topic)
					}
					if want := "agent." + row.target + "." + key; !row.unkeyed && item.DedupeKey != want {
						t.Errorf("the copy's dedupe key is %q, want %q", item.DedupeKey, want)
					}
					if got, want := stored[0].Header.Get(natsgo.MsgIdHdr), bus.KeyedMsgID(item, agent); got != want {
						t.Errorf("the copy's message id is %q, want %q, which its agent subject gives it", got, want)
					}
					if got := stored[0].Header.Get(bus.FirstHandlingHeader); got != epoch || origins != wantOrigins {
						t.Errorf("the copy is enrolled under %q with %d origin records, want %q with %d", got, origins, epoch, wantOrigins)
					}
					if got := stored[0].Header.Values(native.HeaderOriginSubject); len(got) != 0 {
						t.Errorf("the copy names %q as an earlier subject, want none: it was first published on this one", got)
					}
				})
			}
			t.Run("a send marked with a role that nobody holds, which is kept", func(t *testing.T) {
				const target, role = "ses_form_kept", "form-unheld"
				answer := rig.sendAs(t, testDispatchPrincipal, target, map[string]any{"project": formProject, "role": role, "keep_for": "1h"})
				answer.requireStatus(t, "the send", http.StatusAccepted)
				requireOrigin(t, "the copy on the role's kept lane", originsOf(t, rig.harness.client, bus.KeptRoleForSubject(time.Hour, role), answer.EventID), formSubject(t, formProject, target))
			})
		})
	}

	for _, row := range []struct {
		name, subject string
		env           []string
	}{
		{"the webhook listener's merge-state copy", "notifications.github._._.merge_state.ses_form_conflict.acme.widgets_js.7", []string{"ENVOY_GITHUB_MERGE_STATE_FORM=on"}},
		{"the webhook listener's merge-state copy with the switch off", contracts.LegacyAgentSubject("ses_form_conflict"), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const machine, follower = "form-webhook", "ses_form_conflict"
			pull := mergestate.PullRequest{Owner: "acme", Repo: "widgets.js", Number: "7"}
			conflict := mergestate.Event{Head: "head", Base: "main", ConfirmedAt: 1}
			server, seed := startGrantedServer(t, natsgrant.WebhookListener(machine, storeWords))
			owner := connectOwner(t, server)
			seedConflict(t, owner, pull, conflict, follower)

			startCILaneListener(t, server.URL(), machine, false, append(ciLaneListenerEnv(row.env...), bus.NkeySeedEnvVar+"="+seed)...)

			msg := testwait.Until(t, "the listener to store the merge-state copy", func() (*natsgo.RawStreamMsg, bool) {
				for _, msg := range streamMessages(t, owner.JS(), bus.Stream) {
					if strings.Contains(msg.Subject, follower) {
						return msg, true
					}
				}
				return nil, false
			})
			item, today := decodeStored(t, msg), mergestate.Copy(pull, conflict, follower)
			if msg.Subject != row.subject || item.Topic != today.Topic {
				t.Errorf("the copy lies on %s with the topic %s, want %s with %s", msg.Subject, item.Topic, row.subject, today.Topic)
			}
			if got, want := msg.Header.Get(natsgo.MsgIdHdr), bus.KeyedMsgID(today, contracts.LegacyAgentSubject(follower)); got != want || item.DedupeKey != today.DedupeKey {
				t.Errorf("the copy's message id is %q for the key %s, want %q for %s", got, item.DedupeKey, want, today.DedupeKey)
			}
			var payload mergestate.Payload
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil || item.Payload != today.Payload || payload.Repo != "acme/widgets.js" {
				t.Errorf("the copy's payload is %s (%v), want %s, which names the repository acme/widgets.js", item.Payload, err, today.Payload)
			}
		})
	}
}

func TestADirectSendIsEnrolledWhileItsProbeWaits(t *testing.T) {
	t.Parallel()
	server, seed := startGrantedServer(t, natsgrant.Dispatch("form-slow-probe", storeWords))
	calls := testnats.StartProxy(t, server.URL())
	rig := newDispatchSendRigThrough(t, server, seed, calls.URL())
	const target = "ses_form_slow_probe"
	fields := map[string]any{"direct_send": rig.enroll(t, target)}
	fake := clocktest.New(time.Now())
	rig.deps.clock = fake
	enrolledBy := fake.Now().Add(listenerSendRequestBudget - sendRequestBound(directSendPublishReserve))
	lookup := calls.Withhold(bus.ExceptionTopicPrefix+contracts.LegacyAgentSubject(target), "")
	t.Cleanup(lookup.Release)
	wire, reads, giveUp := testnats.Connect(t, rig.url), make(chan *natsgo.Msg, 1<<10), testwait.Context(t)
	if _, err := wire.ChanSubscribe("$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, reads); err != nil {
		t.Fatalf("subscribe to the reads of the sessions' entries: %v", err)
	}
	if err := wire.FlushWithContext(giveUp); err != nil {
		t.Fatalf("flush that subscription: %v", err)
	}
	var readFirst, slow atomic.Bool
	go func() {
		select {
		case <-lookup.Held():
			fake.Advance(1700 * time.Millisecond)
			slow.Store(true)
			lookup.Release()
		case <-giveUp.Done():
		}
	}()
	rig.deps.probeRequest = func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
		for !readFirst.Load() && giveUp.Err() == nil {
			select {
			case read := <-reads:
				readFirst.Store(strings.Contains(string(read.Data), testnats.KVSubject(bus.SessionBucket, target)))
			case <-giveUp.Done():
			}
		}
		for readFirst.Load() && slices.ContainsFunc(fake.Armed(), enrolledBy.Equal) && giveUp.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		fake.Advance(connectionProbeTimeout)
		return nil, bus.ErrNoReply
	}

	stored, origins := rig.storedBy(t, func() {
		rig.sendAs(t, testDispatchPrincipal, target, fields).requireStatus(t, "the direct send", http.StatusOK)
	})

	if !slow.Load() {
		t.Error("UNKNOWN: the listener looked up no stored copy before it enrolled the send")
	}
	if !readFirst.Load() {
		t.Error("the listener read the session's entry for the enrolment only after the probe was answered")
	}
	if len(stored) != 1 || stored[0].Header.Get(bus.FirstHandlingHeader) != formEpoch || origins != 1 {
		t.Errorf("the send stored %d copies with %d origin records, want one copy enrolled under %q and one record", len(stored), origins, formEpoch)
	}
}

func firstSubject(stored []*natsgo.RawStreamMsg) string {
	if len(stored) == 0 {
		return "no subject"
	}
	return stored[0].Subject
}

func seedConflict(t *testing.T, owner *bus.Client, pull mergestate.PullRequest, conflict mergestate.Event, follower string) {
	t.Helper()
	registry, err := store.Open(t.Context(), owner.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Upsert(store.Interest{SessionID: follower, MachineID: "machine-1"}, []string{mergestate.Topic(pull)}); err != nil {
		t.Fatalf("follow the pull request: %v", err)
	}
	if err := mergestate.Open(t.Context(), owner, 1); err != nil {
		t.Fatalf("open the merge-state store: %v", err)
	}
	record, err := json.Marshal(mergestate.Record{PullRequest: pull, Pending: &conflict})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&mergestate.Bound{Client: owner}).Create(mergestate.Key(pull), record); err != nil {
		t.Fatalf("record the pull request's conflict: %v", err)
	}
}

// TestARepeatedSendIsStoredOnceWhicheverSubjectHoldsIt proves that a send and its repeat are one stored
// message where a deploy, or the issue's move to another project, gives the two a different subject. The
// listener reads the first copy where it lies and answers the repeat as its duplicate.
func TestARepeatedSendIsStoredOnceWhicheverSubjectHoldsIt(t *testing.T) {
	t.Parallel()
	for kind, grant := range grantsBesideDispatch("form-repeats") {
		t.Run("as "+kind, func(t *testing.T) {
			t.Parallel()
			rig := newDispatchSendRig(t, grant)
			for _, row := range []struct {
				name, target, first, repeat string
				enrolled                    bool
			}{
				{name: "first before the deploy", target: "ses_form_before", repeat: formProject},
				{name: "first after the deploy", target: "ses_form_after", first: formProject},
				{name: "an enrolled one, first before the deploy", target: "ses_form_enrolled_before", repeat: formProject, enrolled: true},
				{name: "an enrolled one, first after the deploy", target: "ses_form_enrolled_after", first: formProject, enrolled: true},
				{name: "after a move to another project", target: "ses_form_moved", first: formProject, repeat: "PRIV"},
			} {
				t.Run(row.name, func(t *testing.T) {
					fields := map[string]any{"idempotency_key": uuid.NewString()}
					if row.enrolled {
						fields["direct_send"] = rig.enroll(t, row.target)
					} else {
						rig.live(t, row.target, nil)
					}
					subject := contracts.LegacyAgentSubject(row.target)
					if row.first != "" {
						subject = formSubject(t, row.first, row.target)
					}

					stored, _ := rig.storedBy(t, func() {
						fields["project"] = row.first
						first := rig.sendAs(t, testDispatchPrincipal, row.target, fields)
						held(t, first).requireHeld(t, "the first send", heldCopy(t, rig.harness.client, subject), false)
						fields["project"] = row.repeat
						repeat := rig.sendAs(t, testDispatchPrincipal, row.target, fields)
						repeat.requireStatus(t, "the repeat", http.StatusOK)
						if !repeat.Duplicate || repeat.line["event_id"] != first.EventID {
							t.Errorf("the repeat answered %s and its line names event %v, want a duplicate of event %s", repeat.raw, repeat.line["event_id"], first.EventID)
						}
					})

					if len(stored) != 1 || stored[0].Subject != subject {
						t.Fatalf("the two sends stored %d messages, the first on %s; want one, on %s", len(stored), firstSubject(stored), subject)
					}
				})
			}
		})
	}
}

func TestOnlyDispatchNamesTheProjectOfASend(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	const target = "ses_form_refused"
	rig.live(t, target, nil)
	for _, row := range []struct {
		name, principal string
		fields          map[string]any
	}{
		{"a caller that proves no principal", "", map[string]any{"project": formProject}},
		{"a caller that proves another principal", "system:serviceaccount:example-ns:another", map[string]any{"project": formProject}},
		{"Dispatch, for a message from an agent", testDispatchPrincipal, map[string]any{"project": formProject, "source": "agent", "source_session": "ses_form_sender"}},
		{"Dispatch, with a value that is no project key", testDispatchPrincipal, map[string]any{"project": "infra"}},
		{"Dispatch, with a value of two subject tokens", testDispatchPrincipal, map[string]any{"project": "INFRA.ses_other"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored, _ := rig.storedBy(t, func() {
				refused := rig.sendAs(t, row.principal, target, row.fields)
				refused.requireStatus(t, row.name, http.StatusBadRequest)
				refused.requireOutcome(t, row.name, outcomeInvalidRequest)
				if !strings.HasPrefix(refused.Error, "project ") {
					t.Errorf("the refusal is %q, want it to name the field project", refused.Error)
				}
			})
			if len(stored) != 0 {
				t.Errorf("the refused send stored a message on %s", firstSubject(stored))
			}
		})
	}
}

// TestAListenerWithoutDispatchsLaneRefusesASendThatNamesAProject proves that the listener stores such a
// send nowhere, and still stores a send that names no project.
func TestAListenerWithoutDispatchsLaneRefusesASendThatNamesAProject(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, natsgrant.Listener("form-listener", storeWords))
	for _, row := range []struct {
		name, target string
		enrolled     bool
	}{
		{name: "a direct message", target: "ses_form_denied"},
		{name: "an enrolled direct send", target: "ses_form_denied_enrolled", enrolled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fields := map[string]any{"project": formProject}
			if row.enrolled {
				fields["direct_send"] = rig.enroll(t, row.target)
			} else {
				rig.live(t, row.target, nil)
			}
			refusedCopies, _ := rig.storedBy(t, func() {
				refused := rig.sendAs(t, testDispatchPrincipal, row.target, fields)
				refused.requireStatus(t, row.name, http.StatusForbidden)
				refused.requireOutcome(t, row.name, outcomePublishDenied)
				if !strings.HasPrefix(refused.Error, listenerwire.PublishDeniedPrefix) || !strings.Contains(refused.Error, formSubject(t, formProject, row.target)) {
					t.Errorf("the refusal is %q, want it to say that NATS denied the publish on %s", refused.Error, formSubject(t, formProject, row.target))
				}
			})
			if len(refusedCopies) != 0 {
				t.Errorf("the refused send stored a message on %s, want nothing stored", firstSubject(refusedCopies))
			}
			fields["project"] = nil
			stored, _ := rig.storedBy(t, func() {
				rig.sendAs(t, testDispatchPrincipal, row.target, fields).requireStatus(t, "the same send with no project", http.StatusOK)
			})
			if agent := contracts.LegacyAgentSubject(row.target); len(stored) != 1 || stored[0].Subject != agent {
				t.Errorf("the send with no project stored %d messages, the first on %s; want one, on %s", len(stored), firstSubject(stored), agent)
			}
		})
	}
}

// TestASendToASessionThatDispatchsFormCannotNameStaysOnItsAgentSubject proves that the listener stores the
// send as it does without a project, and says so once.
func TestASendToASessionThatDispatchsFormCannotNameStaysOnItsAgentSubject(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	target := strings.Repeat("s", native.NativeSessionIDMaxBytes+1)
	rig.live(t, target, nil)
	agent := contracts.LegacyAgentSubject(target)

	var answer limitedAnswer
	stored, _ := rig.storedBy(t, func() {
		answer = rig.sendAs(t, testDispatchPrincipal, target, map[string]any{"project": formProject, "message": logTextWords, "payload": "a payload of " + logTextWords})
	})

	answer.requireStatus(t, "the send", http.StatusOK)
	if len(stored) != 1 || stored[0].Subject != agent {
		t.Fatalf("the send stored %d messages, want one, on the session's agent subject", len(stored))
	}
	item := decodeStored(t, stored[0])
	if item.PayloadSummary != logTextWords || item.Payload != "a payload of "+logTextWords {
		t.Fatalf("the copy's summary is %q and its payload %q, want the marked texts of the send", item.PayloadSummary, item.Payload)
	}
	if item.Topic != agent || stored[0].Header.Get(natsgo.MsgIdHdr) != bus.KeyedMsgID(item, agent) {
		t.Errorf("the copy has the topic %s and the message id %s, want the agent subject's", item.Topic, stored[0].Header.Get(natsgo.MsgIdHdr))
	}
	if lines := linesIn(rig.harness.logs.String(), "listener send stays on the session's agent subject: Dispatch's form cannot name the session", map[string]any{"level": "WARN", "session_id": target, "event_id": item.EventID}); len(lines) != 1 {
		t.Errorf("the listener logged %d WARN lines that name the session and event %s, want one", len(lines), item.EventID)
	}
}
