//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// causeRows is the planting row of each member of registrationCauses.
var causeRows = map[registrationCause]causeRow{
	causeFieldChanged:              {"FieldChanged", plantFieldChanged},
	causePrincipalChanged:          {"PrincipalChanged", plantPrincipalChanged},
	causeAdmissionMoved:            {"AdmissionMoved", plantAdmissionMoved},
	causeNothingKept:               {"NothingKept", plantNothingKept},
	causeEntryWrittenByAnother:     {"EntryWrittenByAnother", plantEntryWrittenByAnother},
	causeInterestRowMoved:          {"InterestRowMoved", plantInterestRowMoved},
	causeKnownRecordNotStored:      {"KnownRecordNotStored", plantKnownRecordNotStored},
	causePlanDiffers:               {"PlanDiffers", plantPlanDiffers},
	causeReturnFromUnresponsive:    {"ReturnFromUnresponsive", plantReturnFromUnresponsive},
	causeGrantRefused:              {"GrantRefused", plantGrantRefused},
	causeWarningsDiffer:            {"WarningsDiffer", plantWarningsDiffer},
	causeFilterUnconfirmed:         {"FilterUnconfirmed", plantFilterUnconfirmed},
	causeConsumerMissing:           {"ConsumerMissing", plantConsumerMissing},
	causeConsumerMissingOffRelay:   {"ConsumerMissingOffRelay", plantConsumerMissingOffRelay},
	causeConsumerRecreated:         {"ConsumerRecreated", plantConsumerRecreated},
	causeConsumerDeletedAndCreated: {"ConsumerDeletedAndCreated", plantConsumerDeletedAndCreated},
	causeConsumerUnconfirmed:       {"ConsumerUnconfirmed", plantConsumerUnconfirmed},
	causeDeleteRepairUnanswered:    {"DeleteRepairUnanswered", plantDeleteRepairUnanswered},
	causeDeleteRepairReadFailed:    {"DeleteRepairReadFailed", plantDeleteRepairReadFailed},
	causeFormerHolderUnnarrowed:    {"FormerHolderUnnarrowed", plantFormerHolderUnnarrowed},
	causeLeftOutTopic:              {"LeftOutTopic", plantLeftOutTopic},
}

// The known record not stored: a full registration whose record write the bucket refused while the
// record that stands names the registration's principal (200, nothing kept), and a record an
// earlier build wrote on a second listener's connection with no principal recorded.
func plantKnownRecordNotStored(t *testing.T) {
	refusal := &causeWriteFault{}
	c := newCauseCase(t, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(refusal.wrap)}})
	s := newCauseSession(t, "known", "notifications.team.causes")
	c.keep(t, s)

	refusal.arm(s.id, fmt.Errorf("the known-session bucket took no write: %w", bus.ErrRefused))
	stands := c.a.logCount(causeRecordStands, s.id)
	s.body = s.body.with("title", "a session whose known-session record the bucket refused")
	c.register(t, s, "a registration whose known-session record write the bucket refused", wantFullPath)
	if refusal.takenCount() == 0 {
		t.Fatalf("the plant did not take: the registration wrote no known-session record of %s", s.id)
	}
	requireCauseLogged(t, c.a, s, causeRecordStands, stands)
	c.fullThenUnchanged(t, s, "a registration whose known-session record was not stored")

	b := c.second(t, causeRigConfig{})
	earlier, err := json.Marshal(map[string]any{
		"session_id": s.id,
		"title":      "a session an earlier build recorded",
		"topics":     []string{"notifications.team.causes"},
		"last_seen":  time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	kv, err := b.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if _, err := kv.Put(s.id, earlier); err != nil {
		t.Fatalf("write an earlier build's known-session record of %s: %v", s.id, err)
	}
	requireCausePrincipalCleared(t, c.a.known, s)
	c.fullThenUnchanged(t, s, "a known-session record an earlier build left with no principal recorded")
}

// A former holder's consumer filter left unnarrowed by a takeover: another session claims the
// controller role the session holds, on a second listener and then on the answering one, and the
// claimant listener's narrowing of the session's consumer ends with its fence read failing.
func plantFormerHolderUnnarrowed(t *testing.T) {
	interests := &causeReadFault{}
	c := newCauseCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(interests.wrap)}})
	s := newCauseSession(t, "former", "notifications.team.causes", causeControllerLane)
	claimant := newCauseSession(t, "former-claimant", "notifications.team.causes-claimant")
	roleTopic := contracts.RoleTopicPrefix + causeControllerRole
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of its project's controller role")

	secondInterests := &causeReadFault{}
	b := c.second(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(secondInterests.wrap)}})
	b.postOK(t, "/v1/interests/subscribe", claimant.encoded(t, claimant.body))
	takeOver := func(rig *causeRig, fault *causeReadFault, where string) {
		t.Helper()
		var armed atomic.Bool
		rig.hooks.afterFilterUpdate.set(func(string) {
			if armed.CompareAndSwap(false, true) {
				fault.arm(s.id, errCausePlantedRead)
			}
		})
		unnarrowed := rig.logCount(causeFormerUnnarrowed, s.id)
		causeClaim(t, rig, claimant, causeControllerRole)
		rig.hooks.afterFilterUpdate.set(nil)
		requireCauseLogged(t, rig, s, causeFormerUnnarrowed, unnarrowed)
		// A narrowing left undone on a second listener reaches A through B's rewrite of the
		// entry too, made off this goroutine; the answering listener holds no rewrites.
		rig.deps.consumers.rewrites.await(testwait.Context(t))
		c.wire.syncConsumer(t, rig.deps.consumers.consumers)
		c.awaitCachedRow(t, s, "the takeover", func(topics []string) bool { return !slices.Contains(topics, roleTopic) })
		c.fullThenUnchanged(t, s, "a takeover of the session's controller role whose narrowing was left undone "+where)
	}
	takeOver(b, secondInterests, "on a second listener")

	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of the controller role back")
	takeOver(c.a, interests, "on this listener")
}
