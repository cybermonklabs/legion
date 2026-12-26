package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

func storePrivateRecord(t *testing.T, rig *privateRig, subject, project, issue, typ, identity string) contracts.Envelope {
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
	if _, err := rig.harness.client.JS().Publish(subject, data); err != nil {
		t.Fatalf("store %s: %v", subject, err)
	}
	return item
}

func TestPrivateRecordUnknownVisibilityGivesBackWithoutLeaking(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, "notifications.dispatch.record.>"), http.StatusOK, "the broad interest")
	rig.private.view.Store(nil)
	data := routed(t, issueEvent("PRIV", "plan.recorded", map[string]string{"body": "private"}), "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "")
	verdict := rig.relays.privateWithholds(privIntruder, bus.SessionMessage{Subject: "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", Data: data})
	if verdict.action != frameGiveBack {
		t.Fatalf("unknown visibility: %+v, want an unacknowledged frame", verdict)
	}
	if verdict := (&sessionRelays{}).privateWithholds(privIntruder, bus.SessionMessage{Subject: "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", Data: data}); verdict.action != frameGiveBack {
		t.Fatalf("no visibility source: %+v, want an unacknowledged frame", verdict)
	}
}

func TestSessionRecordFilterKeepsItsPrivateFormsOnEveryRebuild(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{
		"notifications.dispatch.record.>",
		"notifications.dispatch.record.PRIV.>",
		"notifications.dispatch.record.*.*.step.recorded",
	} {
		filter := sessionConsumerFilter("ses_record_filter", []string{topic})
		private, ok := contracts.PrivateRecordFilter(topic)
		if !ok || !slices.Contains(filter, private) || !slices.Contains(filter, topic) {
			t.Fatalf("rebuild of %s carries %v, want canonical and private routes", topic, filter)
		}
		if !slices.Contains(bus.SessionConsumerFilters(filter), private) {
			t.Fatalf("bus reduction lost private route %s from %v", private, filter)
		}
	}
}

func TestAggregatePrivateRecordsAreAcknowledgedWithoutFanout(t *testing.T) {
	t.Parallel()
	if verdict, _ := durableNeedsDelivery(listenerDeliveryHandlerConfig{}, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded", 1, false); verdict != durableAcknowledge {
		t.Fatalf("aggregate record disposition = %v, want no-work acknowledgement", verdict)
	}
}

func TestPrivateRecordFrameValidatesPhysicalAndCarriedOwnership(t *testing.T) {
	t.Parallel()
	const subject = "private.PRIV.notifications.dispatch.record.PRIV.OTHER-7.plan.recorded"
	for _, topic := range []string{subject, "notifications.dispatch.record.PRIV.OTHER-7.plan.recorded"} {
		event := issueEvent("PRIV", "plan.recorded", map[string]string{"body": "private"})
		key := "OTHER-7"
		event.IssueKey = &key
		data := routed(t, event, topic, "")
		project, verdict, record := privateRecordFrame(subject, data)
		if project != "PRIV" || !record || verdict.action != framePass {
			t.Fatalf("valid stored owner with topic %s: %s, %+v, %v", topic, project, verdict, record)
		}
		event.Project = "INFRA"
		if _, verdict, _ := privateRecordFrame(subject, routed(t, event, topic, "")); verdict.action != frameDrop {
			t.Fatalf("forged carried project with topic %s passed: %+v", topic, verdict)
		}
	}
}
