package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestPrivateRecordFollowsCanonicalSessionInterest(t *testing.T) {
	t.Parallel()
	const broad = "notifications.dispatch.record.>"
	var offset atomic.Int64
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond,
		now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
	owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
	other := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, broad), http.StatusOK, "B's canonical record interest while public")
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, broad), http.StatusOK, "A's broad canonical record interest while B is public")

	publicPlan := storePrivateRecord(t, rig, "notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "public-plan")
	publicStep := storePrivateRecord(t, rig, "notifications.dispatch.record.PRIV.PRIV-1.step.recorded", "PRIV", "PRIV-1", "step.recorded", "public-step")
	requireFrames(t, owner.receive(t, 2), publicPlan, publicStep)
	requireFrames(t, other.receive(t, 2), publicPlan, publicStep)

	for _, sessionID := range []string{privOwner, privIntruder} {
		standIn := owner
		if sessionID == privIntruder {
			standIn = other
		}
		marker, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		standIn.noneBefore(t, marker)
		awaitAcked(t, rig.consumers, sessionID, seq)
		before := consumerInfo(t, rig, sessionID)
		old := before.Config
		old.FilterSubjects = slices.DeleteFunc(slices.Clone(old.FilterSubjects), func(subject string) bool {
			return strings.HasPrefix(subject, "private.")
		})
		if _, err := rig.harness.client.JS().UpdateConsumer(bus.Stream, &old); err != nil {
			t.Fatalf("restore the pre-private session filter: %v", err)
		}
		if err := rig.deps.consumers.refollowStrict(t.Context(), rig.deps, sessionID); err != nil {
			t.Fatalf("upgrade the existing durable from stored canonical interests: %v", err)
		}
		after := consumerInfo(t, rig, sessionID)
		if !after.Created.Equal(before.Created) || after.AckFloor.Stream < before.AckFloor.Stream {
			t.Fatalf("upgrade replaced or rewound %s: before %+v, after %+v", sessionID, before, after)
		}
		if !slices.Contains(after.Config.FilterSubjects, "private.*.notifications.dispatch.record.>") {
			t.Fatalf("stored canonical interest did not add static private coverage: %v", after.Config.FilterSubjects)
		}
		stored, err := rig.deps.registry.Get(t.Context(), sessionID)
		if err != nil || !slices.Contains(stored.Topics, broad) || slices.ContainsFunc(stored.Topics, func(topic string) bool { return strings.HasPrefix(topic, "private.") }) {
			t.Fatalf("upgrade changed stored interests: %+v, %v", stored, err)
		}
	}

	rig.makePrivate(t, "PRIV")
	plan := storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "record-plan")
	step := storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded", "PRIV", "PRIV-1", "step.recorded", "record-step")
	requireFrames(t, owner.receive(t, 2), plan, step)
	rig.noneThroughMarker(t, other, privIntruder)
	rig.noneThroughMarker(t, owner, privOwner)

	beforeRestart := consumerInfo(t, rig, privOwner)
	requireStatus(t, rig.call(t, http.MethodPost, rig.namedToken(privOwner, "PRIV"), "/v1/interests/subscribe",
		consumerRegistration(privOwner, "epoch-2", "notifications.dispatch.record.PRIV.>")), http.StatusOK, "B's restart with a literal canonical project interest")
	afterRestart := storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.OTHER-7.step.recorded", "PRIV", "OTHER-7", "step.recorded", "after-restart")
	requireFrames(t, owner.receive(t, 1), afterRestart)
	marker := rig.noneThroughMarker(t, owner, privOwner)
	awaitAcked(t, rig.consumers, privOwner, marker.seq)
	if floor := consumerInfo(t, rig, privOwner).AckFloor.Stream; floor < beforeRestart.AckFloor.Stream {
		t.Fatalf("the relay restart moved the cursor backwards: %d < %d", floor, beforeRestart.AckFloor.Stream)
	}
	rig.noneThroughMarker(t, other, privIntruder)

	storePrivateRecord(t, rig, "private.INFRA.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "forged-wrapper")
	storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "INFRA", "PRIV-1", "plan.recorded", "forged-owner")
	storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded", "PRIV", "PRIV-2", "step.recorded", "forged-issue")
	rig.noneThroughMarker(t, owner, privOwner)
	rig.noneThroughMarker(t, other, privIntruder)

	offset.Store(int64(privateProjectsStale + time.Minute))
	storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded", "PRIV", "PRIV-1", "step.recorded", "unknown-visibility")
	rig.noneThroughMarker(t, other, privIntruder)
	offset.Store(0)
	rig.noneThroughMarker(t, other, privIntruder)
}

func TestABroadRecordInterestIsKeptWhileAnotherProjectIsPrivate(t *testing.T) {
	t.Parallel()
	const broad = "notifications.dispatch.record.>"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "INFRA")
	rig.makePrivate(t, "PRIV")
	standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := rig.namedToken(privIntruder, "INFRA")
	keepsBroad := func(when string) {
		t.Helper()
		if stored, err := rig.deps.registry.Get(t.Context(), privIntruder); err != nil || !slices.Contains(stored.Topics, broad) {
			t.Fatalf("%s: the session's stored interests are %+v (%v), want %s among them", when, stored, err, broad)
		}
	}
	requireStatus(t, rig.subscribe(t, token, privIntruder, broad), http.StatusOK, "A's broad record interest while B is private")
	keepsBroad("the first registration")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-2", broad)),
		http.StatusOK, "A's next registration of the same interest")
	keepsBroad("the next registration")

	storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "withheld-plan")
	own := storePrivateRecord(t, rig, "private.INFRA.notifications.dispatch.record.INFRA.INFRA-1.plan.recorded", "INFRA", "INFRA-1", "plan.recorded", "own-plan")
	public := storePrivateRecord(t, rig, "notifications.dispatch.record.OSS.OSS-1.step.recorded", "OSS", "OSS-1", "step.recorded", "public-step")
	requireFrames(t, standIn.receive(t, 2), own, public)
	rig.noneThroughMarker(t, standIn, privIntruder)

	if answer := rig.subscribe(t, token, privIntruder, "notifications.dispatch.record.PRIV.>"); answer.Code != http.StatusForbidden {
		t.Fatalf("A's literal interest in B's records: status %d (%s), want 403", answer.Code, answer.Body.String())
	}
}

// TestASessionGetsPrivateRecordsOnceTheStreamTakesThem: a session registers for a project's records
// while the stream takes no private one. Once the stream does, the session gets the next private
// record with no new registration.
func TestASessionGetsPrivateRecordsOnceTheStreamTakesThem(t *testing.T) {
	t.Parallel()
	const private = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	url := testnats.URL(t)
	deployNewerBuildsStreamOf(t, url, slices.DeleteFunc(bus.StreamCarriedSubjects(), func(subject string) bool {
		return bus.SubjectsOverlap(subject, contracts.PrivatePrefix+">")
	}))
	rig := newPrivateRigWith(t, privateRigOptions{url: url})
	standIn := startSessionStandIn(t, rig.url, privOwner, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, "notifications.dispatch.record.PRIV.>"), http.StatusOK, "the registration before the stream takes a private record")
	public := storePrivateRecord(t, rig, "notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "public-plan")
	requireFrames(t, standIn.receive(t, 1), public)
	if name, err := rig.harness.client.JS().StreamNameBySubject(private); !errors.Is(err, natsgo.ErrNoMatchingStream) {
		t.Fatalf("stream %q (%v) takes %s before the lane is there", name, err, private)
	}

	later := storePrivateRecord(t, rig, private, "PRIV", "PRIV-1", "plan.recorded", "private-plan")

	requireFrames(t, standIn.receive(t, 1), later)
}

func storePrivateRecord(t *testing.T, rig *privateRig, subject, project, issue, typ, identity string) contracts.Envelope {
	t.Helper()
	return storeRecordOn(t, rig.relayRig, subject, project, issue, typ, identity)
}

func storeRecordOn(t *testing.T, rig *relayRig, subject, project, issue, typ, identity string) contracts.Envelope {
	t.Helper()
	item := listenerTestEnvelope(subject, identity)
	item.EventID, item.Source, item.SourceEventID = identity, "dispatch", identity
	item.Payload = payloadJSON(t, map[string]any{
		"id": 41, "project": project, "issue_key": issue, "seq": 7, "type": typ,
		"actor":  map[string]string{"kind": "session", "id": "ses_record_writer"},
		"notify": false, "quiet": true, "created_at": "2026-12-26T00:00:00Z",
		"payload": map[string]any{"record": map[string]string{"body": fmt.Sprintf("%s private content", typ)}},
	})
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	js := rig.harness.client.JS()
	if strings.HasPrefix(subject, contracts.PrivatePrefix) {
		bustest.CarryPrivateRecords(t, js)
	}
	if _, err := js.Publish(subject, data); err != nil {
		t.Fatalf("store %s: %v", subject, err)
	}
	return item
}

func TestAPrivateLaneRecordIsWithheldBeforeTheListingNamesItsProject(t *testing.T) {
	t.Parallel()
	const broad = "notifications.dispatch.record.>"
	const serviceID = "ses_record_service"
	rig := newPrivateRig(t)
	owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
	other := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	service := startSessionStandIn(t, rig.url, serviceID, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, broad), http.StatusOK, "the authorized record interest")
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, broad), http.StatusOK, "the other project's broad record interest")
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe",
		consumerRegistration(serviceID, "epoch-1", broad)), http.StatusOK, "the service's broad record interest")

	plan := storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "before-the-listing-plan")
	step := storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded", "PRIV", "PRIV-1", "step.recorded", "before-the-listing-step")
	requireFrames(t, owner.receive(t, 2), plan, step)
	dropped := rig.noneThroughMarker(t, service, serviceID)
	awaitAcked(t, rig.consumers, serviceID, dropped.seq)
	marker := rig.noneThroughMarker(t, other, privIntruder)
	awaitAcked(t, rig.consumers, privIntruder, marker.seq)

	storePrivateRecord(t, rig, "private.INFRA.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "forged-wrapper")
	storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "INFRA", "PRIV-1", "plan.recorded", "forged-project")
	storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded", "PRIV", "PRIV-2", "step.recorded", "forged-issue")
	storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "step.recorded", "forged-type")
	rig.noneThroughMarker(t, owner, privOwner)
	rig.noneThroughMarker(t, service, serviceID)
	rig.noneThroughMarker(t, other, privIntruder)
}

func TestThePrivateRecordVerdictByListingState(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	checked := time.Now().UnixMilli()
	for id, entry := range map[string]session.SessionEntry{
		"ses_record_owner":        {MachineID: "test-machine", Projects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: checked},
		"ses_record_other":        {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: checked},
		"ses_record_empty_broker": {MachineID: "test-machine", BrokerToken: true, ProjectsCheckedAt: checked},
		"ses_record_service":      {MachineID: "test-machine"},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	stamp := rig.harness.sessionClock.Now().UnixMilli()
	rawPut(t, rig, bus.SessionBucket, "ses_record_unrecorded", map[string]any{
		"session_id": "ses_record_unrecorded", "machine_id": "test-machine", "projects": []string{}, "updated_at": stamp,
	})
	rawPut(t, rig, bus.SessionBucket, "ses_record_stale", map[string]any{
		"session_id": "ses_record_stale", "machine_id": "test-machine", "projects": []string{}, "updated_at": stamp, "credential_at": stamp - 1,
	})
	testwait.Eventually(t, "the unrecorded session scopes in the registry copy", func() bool {
		for _, id := range []string{"ses_record_unrecorded", "ses_record_stale"} {
			if entry, err := rig.deps.sessions.Get(id); err != nil || entry.UpdatedAt != stamp {
				return false
			}
		}
		return true
	})
	absent := listedCopy()
	absent.view.Store(&privateProjectsView{known: true, absent: true, readAt: absent.now()})
	static := listedCopy()
	static.static = true
	static.refresh(t.Context())
	stale := listedCopy("PRIV")
	stale.view.Store(&privateProjectsView{projects: []string{"PRIV"}, known: true, readAt: stale.now().Add(-privateProjectsStale - time.Second)})
	const subject = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	data := dispatchEventFrame(t, "PRIV", "plan.recorded", map[string]string{"body": "private"}, subject, "")
	for _, listing := range []struct {
		name   string
		copied *privateProjects
	}{
		{"listed_private", listedCopy("PRIV")},
		{"lagging_other_project", listedCopy("ELSE")},
		{"readable_empty", listedCopy()},
		{"initially_absent", absent},
		{"static_empty", static},
		{"unknown", newPrivateProjects(nil, nil)},
		{"stale", stale},
		{"no_listing_object", nil},
	} {
		t.Run(listing.name, func(t *testing.T) {
			relays := &sessionRelays{sessions: rig.deps.sessions, private: listing.copied}
			for _, scope := range []struct {
				session string
				want    frameAction
			}{
				{"ses_record_owner", framePass},
				{"ses_record_other", frameDrop},
				{"ses_record_empty_broker", frameDrop},
				{"ses_record_service", frameDrop},
				{"ses_record_unrecorded", frameGiveBack},
				{"ses_record_stale", frameGiveBack},
				{"ses_record_missing", frameGiveBack},
			} {
				for _, message := range []bus.SessionMessage{{Subject: subject, Data: data}, forwardedFrom(subject, scope.session, data)} {
					got := relays.privateWithholds(scope.session, message)
					if got.action != scope.want {
						t.Errorf("%s, on %s: action %d (%q), want %d", scope.session, message.Subject, got.action, got.reason, scope.want)
					}
					requireRecordedVerdict(t, "the private record rule", relays, scope.session, message, got)
				}
			}
		})
	}
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatal(err)
	}
	item.Role = "legion-infra-controller"
	marked := []byte(payloadJSON(t, item))
	for _, id := range []string{"ses_record_owner", "ses_record_other", "ses_record_missing"} {
		for _, message := range []bus.SessionMessage{{Subject: subject, Data: marked}, forwardedFrom(subject, id, marked)} {
			relays := &sessionRelays{sessions: rig.deps.sessions}
			got := relays.privateWithholds(id, message)
			if got.action != frameDrop {
				t.Errorf("%s, on %s: a record that carries a role mark: action %d (%q), want a drop", id, message.Subject, got.action, got.reason)
			}
			requireRecordedVerdict(t, "the private record rule", relays, id, message, got)
		}
	}
}

func TestPrivateRecordUnknownScopeGivesBackWithoutLeaking(t *testing.T) {
	t.Parallel()
	const broad = "notifications.dispatch.record.>"
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond})
	owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
	token := rig.namedToken(privOwner, "PRIV")
	requireStatus(t, rig.subscribe(t, token, privOwner, broad), http.StatusOK, "the authorized record interest")
	first := rig.noneThroughMarker(t, owner, privOwner)
	awaitAcked(t, rig.consumers, privOwner, first.seq)
	narrowStoredProjects(t, rig.deps.sessions, privOwner, "INFRA")
	testwait.Eventually(t, "the session scope to become unknown", func() bool {
		entry, err := rig.deps.sessions.Get(privOwner)
		return err == nil && !entryScope(entry).known
	})
	before := consumerInfo(t, rig, privOwner)
	waiting := storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", "unknown-scope")
	marker := rig.noneThroughMarker(t, owner, privOwner)
	testwait.Until(t, "the private record to be given back and remain unacknowledged through the relay marker", func() (uint64, bool) {
		info := consumerInfo(t, rig, privOwner)
		delivered := info.Delivered.Consumer - before.Delivered.Consumer
		return delivered, delivered >= 3 && info.NumAckPending == 1 && info.AckFloor.Stream < marker.seq
	})
	rig.harness.sessionClock.Advance(time.Millisecond)
	requireStatus(t, rig.subscribe(t, token, privOwner, broad), http.StatusOK, "the next registration recording authorized scope")
	requireFrames(t, owner.receive(t, 1), waiting)
	last := rig.noneThroughMarker(t, owner, privOwner)
	awaitAcked(t, rig.consumers, privOwner, last.seq)
}

func recordOnIssue(t *testing.T, project, issue, kind string, payload any, topic string) []byte {
	t.Helper()
	frame := dispatchEventFrame(t, project, kind, payload, topic, "")
	key := `"issue_key":"` + project + `-1"`
	event := payloadOf(t, frame)
	if strings.Count(event, key) != 1 {
		t.Fatalf("the event does not hold %s once: %s", key, event)
	}
	return withPayload(t, frame, strings.Replace(event, key, `"issue_key":`+payloadJSON(t, issue), 1))
}

func TestPrivateSubjectsAreAcknowledgedWithoutADeliveryOrAWake(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("source_check_%t", on), func(t *testing.T) {
			harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), on))
			bustest.CarryPrivateRecords(t, harness.client.JS())
			putWakeFollower(t, harness, "ses_every_private_subject", contracts.PrivatePrefix+">", false)
			requireAcknowledgedUndecoded(t, harness, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded", "private.PRIV.notifications.legion.wake")
			const stopped = "ses_stopped_on_private"
			putWakeFollower(t, harness, stopped, contracts.PrivatePrefix+">", true)
			item := listenerTestEnvelope("private.PRIV.notifications.legion.wake", "private-wake")
			run := startEnvelopeDeliveryThrough(t, harness, jetStreamDeliveryHandler(wireTestRoleForwarder(t, harness.config)), stopped, item)
			awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
			if got := storedWakeCount(t, harness.client); got != 0 {
				t.Errorf("the stream holds %d wake reports after a message on %s, want none", got, item.Topic)
			}
		})
	}
}

func TestPrivateRecordFrameValidatesPhysicalAndCarriedOwnership(t *testing.T) {
	t.Parallel()
	const subject = "private.PRIV.notifications.dispatch.record.PRIV.OTHER-7.plan.recorded"
	for _, topic := range []string{subject, "notifications.dispatch.record.PRIV.OTHER-7.plan.recorded"} {
		data := recordOnIssue(t, "PRIV", "OTHER-7", "plan.recorded", map[string]string{"body": "private"}, topic)
		if name, _ := storedScope("ses_test", subject, data).copied.PrivateName(); name == nil || name.Project != "PRIV" || name.Err != nil {
			t.Fatalf("valid stored owner with topic %s: %+v", topic, name)
		}
		forged := recordOnIssue(t, "INFRA", "OTHER-7", "plan.recorded", map[string]string{"body": "private"}, topic)
		if name, _ := storedScope("ses_test", subject, forged).copied.PrivateName(); name == nil || name.Err == nil {
			t.Fatalf("forged carried project with topic %s passed: %+v", topic, name)
		}
	}
}

func TestAListenerWithoutAListKeepsAPrivateNameToItsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const owner, other, missing = "ses_name_owner", "ses_name_other", "ses_name_missing"
	for id, projects := range map[string][]string{owner: {"PRIV"}, other: {"INFRA"}} {
		if err := rig.deps.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", Projects: projects, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	const subject = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	fits := dispatchEventFrame(t, "PRIV", "plan.recorded", map[string]string{"body": "private"}, contracts.PublicForm(subject), "")
	unfit := dispatchEventFrame(t, "PRIV", "step.recorded", map[string]string{"body": "private"}, contracts.PublicForm(subject), "")
	relays := &sessionRelays{sessions: rig.deps.sessions}
	for _, row := range []struct {
		name, session string
		data          []byte
		want          frameVerdict
	}{
		{"its_own_project", owner, fits, framePasses()},
		{"without_the_right", other, fits, frameDrops(withheldPrivateProject)},
		{"an_entry_that_cannot_be_read", missing, fits, frameGivesBack()},
		{"a_name_that_does_not_fit", owner, unfit, frameDrops(withheldDispatchProjectUnread)},
		{"a_name_that_does_not_fit_and_an_entry_that_cannot_be_read", missing, unfit, frameDrops(withheldDispatchProjectUnread)},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, message := range []bus.SessionMessage{{Subject: subject, Data: row.data}, forwardedFrom(subject, row.session, row.data)} {
				got := relays.privateWithholds(row.session, message)
				if got != row.want {
					t.Errorf("on %s: action %d (%q), want %d (%q)", message.Subject, got.action, got.reason, row.want.action, row.want.reason)
				}
				requireRecordedVerdict(t, "the rule for a private name", relays, row.session, message, got)
			}
		})
	}
}

func TestAPrivateRowIsJudgedByItsFirstProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const first, second, both, missing = "ses_row_first", "ses_row_second", "ses_row_both", "ses_row_missing"
	for id, projects := range map[string][]string{first: {"PRIV"}, second: {"ALPHA"}, both: {"ALPHA", "PRIV"}} {
		if err := rig.deps.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", Projects: projects, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	const subject = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	stored := bus.StoredMessage{
		Subject: contracts.DispatchIssueTopicPrefix + "ALPHA.ALPHA-1.issue.updated", Keep: bus.Keep{Origin: subject},
		Data: dispatchEventFrame(t, "PRIV", "plan.recorded", map[string]string{"body": "private"}, contracts.PublicForm(subject), ""),
	}
	facts := (&sessionRelays{}).expiryCheckedAccessFacts(first, stored.Keep.Origin, checkedStoredFrame(t, stored.Subject, stored.Data))
	if !facts.PrivateRecord || facts.Unread != "" || !slices.Equal(facts.Projects, []string{"PRIV", "ALPHA"}) {
		t.Fatalf("the row says %s, want PRIV first", mustJSON(t, facts))
	}
	hidden, nobodys := frameDrops(withheldPrivateProject), session.ExpiryAccessFacts{PrivateRecord: true}
	for _, row := range []struct {
		name, session string
		private       *privateProjects
		facts         session.ExpiryAccessFacts
		want          frameVerdict
	}{
		{"its_first_project", first, listedCopy(), facts, framePasses()},
		{"its_first_project_and_a_private_second", first, listedCopy("ALPHA"), facts, hidden},
		{"its_second_project_alone", second, listedCopy(), facts, hidden},
		{"its_second_project_alone_without_a_list", second, nil, facts, hidden},
		{"both", both, listedCopy("ALPHA", "PRIV"), facts, framePasses()},
		{"no_project", first, listedCopy(), nobodys, hidden},
		{"no_project_without_a_list", first, nil, nobodys, hidden},
		{"no_project_and_an_entry_that_cannot_be_read", missing, listedCopy(), nobodys, frameGivesBack()},
	} {
		t.Run(row.name, func(t *testing.T) {
			relays := &sessionRelays{sessions: rig.deps.sessions, private: row.private}
			if got := relays.expiryVerdict(row.session, row.facts); got != row.want {
				t.Errorf("action %d (%q), want %d (%q)", got.action, got.reason, row.want.action, row.want.reason)
			}
		})
	}
}

func TestAnEdgeKeepsARecordToTheProjectOfItsName(t *testing.T) {
	t.Parallel()
	const subject = "private.PRIV.notifications.dispatch.record.PRIV.MOVED-7.plan.recorded"
	data := recordOnIssue(t, "PRIV", "MOVED-7", "plan.recorded", map[string]string{"body": "private"}, contracts.PublicForm(subject))
	for project, want := range map[string]frameVerdict{"PRIV": framePasses(), "MOVED": frameDrops(withheldProjectNotHeld)} {
		for _, message := range []bus.SessionMessage{{Subject: subject, Data: data}, forwardedFrom(subject, payloadSession, data)} {
			if got := edgeFrameVerdict(nil, []string{project}, messageScope(payloadSession, message)); got != want {
				t.Errorf("a session of %s, on %s: action %d (%q), want %d (%q)", project, message.Subject, got.action, got.reason, want.action, want.reason)
			}
		}
	}
}

func TestPrivateRecordValidationPrecedesScopeExemptions(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"ses_record_owner":   {MachineID: "test-machine", Projects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()},
		"ses_record_service": {MachineID: "test-machine"},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	const subject = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	valid := listenerTestEnvelope(subject, "validation")
	valid.Source = "dispatch"
	valid.Payload = payloadOf(t, dispatchEventFrame(t, "PRIV", "plan.recorded", map[string]string{"body": "private"}, subject, ""))
	validData, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	for sessionID, want := range map[string]frameVerdict{"ses_record_owner": framePasses(), "ses_record_service": frameDrops(withheldPrivateProject)} {
		if verdict := (&sessionRelays{sessions: rig.deps.sessions}).privateWithholds(sessionID, bus.SessionMessage{Subject: subject, Data: validData}); verdict.action != want.action || verdict.reason != want.reason {
			t.Fatalf("valid-frame control for %s: action %d (%q), want %d (%q)", sessionID, verdict.action, verdict.reason, want.action, want.reason)
		}
	}
	for _, row := range []struct {
		name    string
		subject string
		fields  string
		reason  string
		change  func(*contracts.Envelope)
	}{
		{name: "topic_twice", fields: `"topic":"notifications.dispatch.record.PRIV.PRIV-1.plan.recorded",`, reason: withheldAmbiguousKey},
		{name: "source_twice", fields: `"source":"agent",`, reason: withheldAmbiguousKey},
		{name: "role_twice", fields: `"role":"PRIV.planner","role":"PRIV.reviewer",`, reason: withheldAmbiguousKey},
		{name: "event_project_twice", reason: withheldAmbiguousKey, change: func(item *contracts.Envelope) {
			item.Payload = `{"project":"PRIV",` + item.Payload[1:]
		}},
		{name: "wrapper_project", subject: "private.INFRA.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", reason: withheldProjectNotHeld},
		{name: "wrapper_type", subject: "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.comment.created", reason: withheldProjectNotHeld},
		{name: "carried_topic", reason: withheldDispatchProjectUnread, change: func(item *contracts.Envelope) {
			item.Topic = "notifications.dispatch.record.INFRA.INFRA-1.plan.recorded"
		}},
		{name: "source", reason: withheldDispatchProjectUnread, change: func(item *contracts.Envelope) {
			item.Source = "agent"
		}},
		{name: "carried_project", reason: withheldDispatchProjectUnread, change: func(item *contracts.Envelope) {
			item.Payload = payloadOf(t, recordOnIssue(t, "INFRA", "PRIV-1", "plan.recorded", map[string]string{"body": "private"}, item.Topic))
		}},
		{name: "carried_issue", reason: withheldDispatchProjectUnread, change: func(item *contracts.Envelope) {
			item.Payload = payloadOf(t, recordOnIssue(t, "PRIV", "PRIV-2", "plan.recorded", map[string]string{"body": "private"}, item.Topic))
		}},
		{name: "carried_type", reason: withheldDispatchProjectUnread, change: func(item *contracts.Envelope) {
			item.Payload = payloadOf(t, dispatchEventFrame(t, "PRIV", "step.recorded", map[string]string{"body": "private"}, item.Topic, ""))
		}},
		{name: "targeted_payload", reason: withheldDispatchProjectUnread, change: func(item *contracts.Envelope) {
			item.Payload = payloadJSON(t, map[string]any{
				"event":    json.RawMessage(item.Payload),
				"delivery": map[string]any{"attempt": 1, "mode": "steer"},
			})
		}},
		{name: "malformed_payload", reason: withheldDispatchProjectUnread, change: func(item *contracts.Envelope) {
			item.Payload = "{"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := valid
			if row.change != nil {
				row.change(&item)
			}
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			data = append([]byte("{"+row.fields), data[1:]...)
			physical := subject
			if row.subject != "" {
				physical = row.subject
			}
			for _, copied := range []*privateProjects{listedCopy(), nil} {
				relays := &sessionRelays{sessions: rig.deps.sessions, private: copied}
				for _, sessionID := range []string{"ses_record_owner", "ses_record_service", "ses_record_missing"} {
					if verdict := relays.privateWithholds(sessionID, bus.SessionMessage{Subject: physical, Data: data}); verdict.action != frameDrop || verdict.reason != row.reason {
						t.Errorf("%s with listing object %t: action %d (%q), want a drop (%q)", sessionID, copied != nil, verdict.action, verdict.reason, row.reason)
					}
				}
			}
		})
	}

	reader := payloadSession
	if err := rig.deps.sessions.Put(reader, session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	relays := &sessionRelays{sessions: rig.deps.sessions, private: listedCopy("PRIV", "ELSE")}
	for _, direct := range []struct {
		name string
		data []byte
	}{
		{"direct_message", personsSend(t, reader, reader, "", "Look at the build.", "", "m-1:steer")},
		{"direct_post", dispatchFrame(t, "a direct post: the post that starts the session's conversation")},
	} {
		for _, stored := range []struct {
			name    string
			message bus.SessionMessage
			want    frameVerdict
		}{
			{"on_the_sessions_own_subject", bus.SessionMessage{Subject: contracts.LegacyAgentSubject(reader), Data: direct.data}, framePasses()},
			{"on_the_private_subject", bus.SessionMessage{Subject: subject, Data: direct.data}, frameDrops(withheldDispatchProjectUnread)},
			{"copied_from_the_private_subject", forwardedFrom(subject, reader, direct.data), frameDrops(withheldDispatchProjectUnread)},
		} {
			t.Run(direct.name+"/"+stored.name, func(t *testing.T) {
				if verdict := relays.privateWithholds(reader, stored.message); verdict != stored.want {
					t.Errorf("an ordinary listener: action %d (%q), want %d (%q)", verdict.action, verdict.reason, stored.want.action, stored.want.reason)
				}
				if verdict := edgeFrameVerdict(nil, []string{"PRIV"}, messageScope(reader, stored.message)); verdict != stored.want {
					t.Errorf("an edge listener: action %d (%q), want %d (%q)", verdict.action, verdict.reason, stored.want.action, stored.want.reason)
				}
			})
		}
	}
}

// TestAPrivateRecordHidesWhatItsPublicFormHides judges each record of the project PRIV for a session
// that may see PRIV alone, on the record's private subject and in the session's own copy of it, as
// the frame arrives and as the walk records it once it expires (rulesBothWays.message).
func TestAPrivateRecordHidesWhatItsPublicFormHides(t *testing.T) {
	t.Parallel()
	const (
		others = `{"role":"tester","session":"` + foreignSession + `"}`
		own    = `{"role":"tester","session":"` + payloadSession + `"}`
		noOne  = `{"role":"tester","session":""}`
	)
	person := dispatchActor{Kind: "user", ID: "alice", written: personJSON}
	foreignWriter := actorNamed(t, "session-source-writer of PUB")
	rules := newRulesBothWays(t, payloadSession)
	for _, row := range []struct {
		name, issue, kind, stored, shown string
		whileUnread                      frameAction
		writer                           dispatchActor
		shownWriter                      string
	}{
		{"the step of another session", "PRIV-1", "step.recorded", others, noOne, frameGiveBack, person, person.ID},
		{"the step of another session, on an issue with a key of another project", "MOVED-7", "step.recorded", others, noOne, frameGiveBack, person, person.ID},
		{"the reader's own step", "PRIV-1", "step.recorded", own, own, framePass, person, person.ID},
		{"the writer, a session of another project", "PRIV-1", "step.recorded", own, own, frameGiveBack, foreignWriter, contracts.DispatchHiddenWorkflowActorID},
		{"a plan that names an issue of another project", "PRIV-1", "plan.recorded",
			`{"tasks":[{"id":"a","child_issue":"PUB-2"},{"id":"b","child_issue":"PRIV-2"}]}`,
			`{"tasks":[{"id":"a"},{"id":"b","child_issue":"PRIV-2"}]}`, frameGiveBack, person, person.ID},
	} {
		t.Run(row.name, func(t *testing.T) {
			canonical := contracts.DispatchRecordSubject("PRIV", row.issue, row.kind)
			subject := contracts.PrivateSubject("PRIV", canonical)
			data := withActor(t, recordOnIssue(t, "PRIV", row.issue, row.kind, json.RawMessage(row.stored), canonical), row.writer)
			for _, message := range []bus.SessionMessage{{Subject: subject, Data: data}, forwardedFrom(subject, payloadSession, data)} {
				rules.message(t, nil, []string{"PRIV"}, message)
				edge := &sessionRelays{delivery: &sessionDelivery{}, repositories: &edgeRepositories{}}
				edge.delivery.admissions.admitUnstored(payloadSession, []string{"PRIV"})()
				relayed := func(private *privateProjects) frameVerdict {
					return (&sessionRelays{sessions: rules.sessions, private: private}).edgeWithholds(payloadSession, message)
				}
				for _, reader := range []struct {
					name    string
					verdict frameVerdict
					want    frameAction
					cut     bool
				}{
					{"an edge listener", edge.edgeWithholds(payloadSession, message), framePass, true},
					{"another project private", relayed(listedCopy("PRIV", "PUB")), framePass, true},
					{"nothing private", relayed(listedCopy()), framePass, false},
					{"no list read", relayed(newPrivateProjects(nil, logging.New("test"))), row.whileUnread, false},
				} {
					if reader.verdict.action != reader.want {
						t.Errorf("%s, on %s: action %d (%q), want %d", reader.name, message.Subject, reader.verdict.action, reader.verdict.reason, reader.want)
						continue
					}
					if reader.want != framePass {
						continue
					}
					want, writer := row.stored, row.writer.ID
					if reader.cut {
						want, writer = row.shown, row.shownWriter
					}
					_, got, shown := readFrame(t, reader.verdict.data(data))
					actor, _ := got["actor"].(map[string]any)
					if !reflect.DeepEqual(shown, decodedJSON(t, want)) || actor["id"] != writer {
						t.Errorf("%s, on %s: the session gets %v by %v, want %s by %s", reader.name, message.Subject, shown, actor["id"], want, writer)
					}
				}
			}
		})
	}
}

// TestARelaySocketCutsAPrivateRecordForItsOwnToken: the relay's registration may see both projects
// that a plan of PRIV names, and the socket's token PRIV alone.
func TestARelaySocketCutsAPrivateRecordForItsOwnToken(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.New("test")}, session: payloadSession,
		admitted: ciphertoken.Caller{Projects: []string{"PRIV"}}, repositories: &edgeRepositories{}}
	canonical := contracts.DispatchRecordSubject("PRIV", "PRIV-1", "plan.recorded")
	subject := contracts.PrivateSubject("PRIV", canonical)
	hidden := "PUB-" + strings.Repeat("9", limit)
	data := dispatchEventFrame(t, "PRIV", "plan.recorded", json.RawMessage(`{"tasks":[{"id":"a","child_issue":"`+hidden+`"}]}`), canonical, "")
	bustest.CarryPrivateRecords(t, client.JS())
	ack, err := client.JS().Publish(subject, data)
	if err != nil {
		t.Fatal(err)
	}
	header := bus.RelayFrameHeader(subject, ack.Sequence, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	header.Set(bus.RelayHeaderProjects, "PRIV PUB")
	headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
	notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: subject, Data: data},
		streamID, int64(len(data))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := socket.noticeVerdict(&natsgo.Msg{Header: header, Data: notice}, subject)
	if err != nil || verdict.action != framePass {
		t.Fatalf("the notice of a private record: action %d (%q), %v, want a pass", verdict.action, verdict.reason, err)
	}
	frame := verdict.data(notice)
	if relayNoticeClaimed(frame) {
		t.Fatalf("the session gets the notice %s, want the record, which fits once it is cut", frame)
	}
	if _, _, shown := readFrame(t, frame); !reflect.DeepEqual(shown, decodedJSON(t, `{"tasks":[{"id":"a"}]}`)) {
		t.Errorf("the session gets %v, want the plan without the issue of PUB", shown)
	}
}
