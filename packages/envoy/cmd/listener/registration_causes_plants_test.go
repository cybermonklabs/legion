//go:build testhooks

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

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type causeRow struct {
	name  string
	plant func(t *testing.T)
}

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
	causeInterestRowHeld:           {"InterestRowHeld", plantInterestRowHeld},
	causeTrustEnded:                {"TrustEnded", plantTrustEnded},
	causeRemovalUnanswered:         {"RemovalUnanswered", plantRemovalUnanswered},
}

const (
	causeFilterUnjudged   = "session consumer filter written and left unjudged"
	causeFormerUnnarrowed = "listener role takeover left the former holder's consumer filter unnarrowed"
	causeRecordStands     = "listener known-session record not written; the record that stands names this registration's principal"
	causeRepairReadFailed = "listener could not read the record of a session whose consumer it is repairing"
)

const causeControllerRole = "legion-causes-controller"

var causeControllerLane = func() string {
	lane, ok := bus.ControllerNoticeLane(causeControllerRole)
	if !ok {
		panic(causeControllerRole + " names no controller notice lane")
	}
	return lane
}()

func plantFieldChanged(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "fields", "notifications.team.causes")
	s.body = s.body.with("plugin", consumerPluginPackage).with("plugin_version", consumerPluginMinimumVersion)
	c.keep(t, s)

	changes := map[string]any{
		"capabilities":       []string{"causes-capability"},
		"client_instance_id": "causes-instance-2",
		"delivery.consumer":  false,
		"delivery.epoch":     "epoch-2",
		"dir":                "/work/causes-elsewhere",
		"title":              "a session whose title changed",
		"topics":             []string{"notifications.team.causes", "notifications.team.causes-more"},
	}
	var fields, whileConsumer []string
	for field, class := range subscribeFieldClasses {
		switch class {
		case fieldFullPathCause:
			fields = append(fields, field)
		case fieldRidesEntryWriteWhileConsumer:
			whileConsumer = append(whileConsumer, field)
		}
	}
	slices.Sort(fields)
	slices.Sort(whileConsumer)
	if slices.Contains(fields, "delivery.consumer") {
		fields = append(slices.DeleteFunc(fields, func(field string) bool { return field == "delivery.consumer" }), "delivery.consumer")
	}
	for _, field := range fields {
		value, ok := changes[field]
		if !ok {
			t.Errorf("subscribe field %s is a full-path cause, and the planting row changes it nowhere", field)
			continue
		}
		if field == "delivery.consumer" {
			s.body = s.body.with("delivery", map[string]any{"consumer": value})
		} else {
			s.body = s.body.with(field, value)
		}
		c.register(t, s, "a registration whose "+field+" changed", wantFullPath)
		if field == "delivery.epoch" || field == "delivery.consumer" {
			c.wire.awaitPull(t, s.consumer, c.lastFrom)
		}
		c.register(t, s, "the heartbeat after "+field+" changed", wantUnchangedPath)
	}

	pluginChanges := map[string]struct {
		value   string
		refused bool
	}{
		"plugin":         {value: "@example/causes-plugin", refused: true},
		"plugin_version": {value: "99.0.0"},
	}
	for _, field := range whileConsumer {
		change, ok := pluginChanges[field]
		if !ok {
			t.Errorf("subscribe field %s is a full-path cause while delivery.consumer is false, and the planting row changes it nowhere", field)
			continue
		}
		changed := s.body.with(field, change.value)
		if !change.refused {
			s.body = changed
			c.register(t, s, "a registration whose "+field+" changed while delivery.consumer is false", wantFullPath)
			c.register(t, s, "the heartbeat after "+field+" changed", wantUnchangedPath)
			continue
		}
		c.registerBody(t, s, changed, "a registration whose "+field+" changed while delivery.consumer is false, to a plugin that reads no relay frame it did not ask for",
			causeWant{path: causeFull, status: http.StatusConflict, reason: refusal.NotRequested.String()})
		c.fullThenUnchanged(t, s, "the refusal of a changed "+field+", which kept nothing")
	}

	c.registerBody(t, s, s.body.with("plugin_version", "13.0.0"),
		"a registration whose plugin_version changed while delivery.consumer is false, to a build that reads no unasked relay frame",
		causeWant{path: causeFull, status: http.StatusConflict, reason: refusal.NotRequested.String()})
	c.fullThenUnchanged(t, s, "the refusal of a plugin_version below the unasked-relay minimum")
}

func plantPrincipalChanged(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "principal", "notifications.team.causes")
	caller := ciphertoken.Caller{Session: s.id, Person: "causes@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"CAUSES"}}
	s.caller = &caller
	c.keep(t, s)

	other := caller
	other.Person = "causes-other@example.com"
	s.caller = &other
	c.fullThenUnchanged(t, s, "a change of the principal")

	wider := other
	wider.Projects = []string{"CAUSES", "CAUSESB"}
	if wider.Principal() != other.Principal() {
		t.Fatalf("the projects' change changed the principal from %q to %q; the row needs it kept", other.Principal(), wider.Principal())
	}
	s.caller = &wider
	c.fullThenUnchanged(t, s, "a change of the token's projects")
}

func requireCausePrincipalCleared(t *testing.T, known *session.KnownSessions, s *causeSession) {
	t.Helper()
	record, found, err := known.Read(testwait.Context(t), s.id)
	if err != nil || !found || record.PrincipalRecorded {
		t.Fatalf("the plant did not take: the known-session record of %s is %+v (found %t, %v); want one naming no principal recorded", s.id, record, found, err)
	}
}

func plantAdmissionMoved(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "admission", "notifications.team.causes")
	c.keep(t, s)
	ctx := testwait.Context(t)

	if _, err := c.a.known.AdmitRegistration(ctx, s.id, "service:causes-other", nil, nil); err != nil {
		t.Fatalf("admit another principal's registration of %s: %v", s.id, err)
	}
	requireCausePrincipalCleared(t, c.a.known, s)
	c.fullThenUnchanged(t, s, "another principal's admission on this listener")

	b := c.second(t, causeRigConfig{})
	refused := s.body.with("delivery", map[string]any{"consumer": false})
	other := ciphertoken.Caller{Session: s.id, Service: "causes-other"}
	if recorder := b.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, refused), &other); recorder.Code != http.StatusConflict {
		t.Fatalf("the second listener answered another principal's registration %d %s; want it admitted and then refused 409", recorder.Code, recorder.Body.String())
	}
	requireCausePrincipalCleared(t, c.a.known, s)
	c.fullThenUnchanged(t, s, "another principal's admission on a second listener")

	subject := "$KV." + bus.KnownSessionBucket + "." + s.id
	if err := c.js(t).PurgeStream("KV_"+bus.KnownSessionBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
		t.Fatalf("remove the stream messages of %s's known-session record: %v", s.id, err)
	}
	if _, ok := c.a.known.Get(s.id); !ok {
		t.Fatalf("rig A's copy of the known-session bucket holds no record for %s; the row needs a copy that still holds the record the bucket lost", s.id)
	}
	if _, found, err := c.a.known.Read(ctx, s.id); err != nil || found {
		t.Fatalf("the plant did not take: the bucket's leader answers the known-session record of %s found %t, %v after its removal", s.id, found, err)
	}
	c.fullThenUnchanged(t, s, "a removal of the session's known-session record")
	if record, found, err := c.a.known.Read(ctx, s.id); err != nil || !found || !record.PrincipalRecorded {
		t.Fatalf("after the full registration that followed the record's removal, the known-session record of %s is %+v (found %t, %v); want it written again, naming its principal", s.id, record, found, err)
	}
}

func plantNothingKept(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "nothing", "notifications.team.causes")
	c.keep(t, s)

	refused := s.body.with("delivery", map[string]any{"consumer": false})
	c.registerBody(t, s, refused, "a registration the listener refuses, from a client that asks for no consumer and reads no relay frame it did not ask for",
		causeWant{path: causeFull, status: http.StatusConflict, reason: refusal.NotRequested.String()})
	c.fullThenUnchanged(t, s, "a refused registration, which kept nothing")

	c.handOver(t, s, newCauseRig(t, c.url, false, causeRigConfig{}))
	c.register(t, s, "the first registration after a restart of the listener, which finds the consumer there", wantFullPath)
	c.fullThenUnchanged(t, s, "the first registration after a restart of the listener")
	c.register(t, s, "the second heartbeat on the unchanged path after a restart of the listener", wantUnchangedPath)
}

func plantEntryWrittenByAnother(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "entry", "notifications.team.causes")
	c.keep(t, s)
	ctx := testwait.Context(t)

	if _, err := c.a.harness.sessions.RenewWithin(ctx, s.id, func(session.SessionEntry) bool { return true }, nil); err != nil {
		t.Fatalf("renew the entry of %s: %v", s.id, err)
	}
	c.fullThenUnchanged(t, s, "an edge renewal of the entry on this listener")

	b := c.second(t, causeRigConfig{})
	if err := b.harness.sessions.SetRepositoryGap(ctx, s.id, id.New(), nil); err != nil {
		t.Fatalf("mark the repository gap of %s: %v", s.id, err)
	}
	c.fullThenUnchanged(t, s, "a repository gap mark a second listener set on the entry")
}

func plantInterestRowMoved(t *testing.T) {
	const second = "notifications.team.causes-second"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "row", "notifications.team.causes", second)
	c.keep(t, s)
	unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, second)
	without := func(topics []string) bool { return !slices.Contains(topics, second) }

	c.a.postOK(t, "/v1/interests/unsubscribe", unsubscribe)
	c.awaitCachedRow(t, s, "the unsubscribe", without)
	c.fullThenUnchanged(t, s, "an unsubscribe on this listener")

	b := c.second(t, causeRigConfig{})
	b.postOK(t, "/v1/interests/unsubscribe", unsubscribe)
	c.awaitCachedRow(t, s, "the unsubscribe", without)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	c.fullThenUnchanged(t, s, "an unsubscribe on a second listener")
}

func plantRemovalUnanswered(t *testing.T) {
	const left, kept = "notifications.team.removal-left", "notifications.team.removal-kept"
	s := newCauseSession(t, "removal_unanswered", left, kept)
	url := testnats.URL(t)
	rows := testnats.StartUnansweredRelayOn(t, url, testnats.KVSubject(bus.InterestBucket, s.id))
	c := newCauseCaseOn(t, url, causeRigConfig{interestURL: rows.URL()})
	c.keep(t, s)
	land := c.holdRemoval(t, rows, s, left)

	c.register(t, s, "the heartbeat that follows the topic again", wantFullPath)
	land()
	followed := c.requireRowHolds(t, s, left, "after the late removal")
	c.register(t, s, "the heartbeat after that registration", wantUnchangedPath)
	if revision := c.requireRowHolds(t, s, left, "after the second heartbeat"); revision != followed {
		t.Errorf("the second heartbeat moved the row of %s from revision %d to %d, want no write", s.id, followed, revision)
	}
}

func plantInterestRowHeld(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "held", "notifications.team.causes")
	c.keep(t, s)
	loseRow := func() {
		t.Helper()
		subject := "$KV." + bus.InterestBucket + "." + s.id
		if err := c.js(t).PurgeStream("KV_"+bus.InterestBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
			t.Fatalf("remove the stream messages of %s's interest row: %v", s.id, err)
		}
		if _, ok := c.a.harness.registry.Cached(s.id); !ok {
			t.Fatalf("rig A's copy of the bucket holds no row for %s; the row needs a copy that still holds the row the bucket lost", s.id)
		}
	}
	hold := func(rig *causeRig, where string) {
		t.Helper()
		before := rig.logCount(interestRowHeldLine, s.id)
		if err := rig.deps.consumers.refollow(testwait.Context(t), rig.deps, s.id); err != nil {
			t.Fatalf("refollow %s's missing row on %s: %v", s.id, where, err)
		}
		requireCauseLogged(t, rig, s, interestRowHeldLine, before)
		rig.deps.consumers.rewrites.await(testwait.Context(t))
	}
	requireRowStored := func(where string) {
		t.Helper()
		row, _, err := c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
		if err != nil || !slices.Contains(row.Topics, "notifications.team.causes") {
			t.Fatalf("after the full registration that followed a hold on %s, the bucket's leader holds %s's row as %+v, %v; want it stored with its topic", where, s.id, row, err)
		}
	}

	loseRow()
	hold(c.a, "this listener")
	c.fullThenUnchanged(t, s, "a rebuild held over a missing interest row on this listener")
	requireRowStored("this listener")

	b := c.second(t, causeRigConfig{})
	loseRow()
	hold(b, "a second listener")
	c.fullThenUnchanged(t, s, "a rebuild held over a missing interest row on a second listener")
	requireRowStored("a second listener")
}

func plantTrustEnded(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	moment := c.trustClock()
	s := newCauseSession(t, "trust", "notifications.team.causes")
	c.keep(t, s)
	trusted := registrationTrustedFor(s.id)
	if trusted <= 10*time.Minute || trusted > 15*time.Minute {
		t.Errorf("a kept registration of %s is trusted for %s, want more than 10 minutes and at most 15", s.id, trusted)
	}
	for _, registration := range []string{"the first kept registration", "the full registration after it"} {
		moment.Advance(trusted - time.Nanosecond)
		c.register(t, s, "the last heartbeat that trusts "+registration, wantUnchangedPath)
		moment.Advance(time.Nanosecond)
		c.fullThenUnchanged(t, s, "the end of the trust in "+registration)
	}
}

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

func causeClaim(t *testing.T, rig *causeRig, s *causeSession, role string) {
	t.Helper()
	rig.postOK(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, s.id, role))
}

func requireCauseLaneDropped(t *testing.T, answer subscribeAnswer, s *causeSession) {
	t.Helper()
	if !slices.ContainsFunc(answer.Warnings, func(warning string) bool {
		return strings.HasPrefix(warning, causeControllerLane+" was not registered")
	}) {
		t.Fatalf("the plant did not take: the full registration of %s kept its controller lane %s (warnings %v)", s.id, causeControllerLane, answer.Warnings)
	}
}

func plantPlanDiffers(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "plan", "notifications.team.causes", causeControllerLane)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	freeClaim := func(rig *causeRig) {
		t.Helper()
		kv, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role claim bucket: %v", err)
		}
		if err := kv.Delete(store.RoleClaimKeyOf(causeControllerRole)); err != nil {
			t.Fatalf("delete the claim of %s: %v", causeControllerRole, err)
		}
	}

	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of its project's controller role")
	freeClaim(c.a)
	requireCauseLaneDropped(t, c.register(t, s, "the registration after the controller claim was freed on this listener's connection", wantFullPath), s)
	c.register(t, s, "the heartbeat after the full registration that followed the freed claim", wantUnchangedPath)

	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of the controller role again")
	b := c.second(t, causeRigConfig{})
	freeClaim(b)
	requireCauseLaneDropped(t, c.register(t, s, "the registration after the controller claim was freed on a second listener's connection", wantFullPath), s)
	c.register(t, s, "the heartbeat after the full registration that followed the freed claim", wantUnchangedPath)
}

func plantReturnFromUnresponsive(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "unresponsive", "notifications.team.causes")
	c.keep(t, s)
	live, _ := c.a.harness.sessions.Windows()
	c.a.harness.sessionClock.Advance(live + time.Millisecond)
	if _, state := c.a.harness.sessions.Lookup(s.id); state != session.Unresponsive {
		t.Fatalf("the plant did not take: %s reads %s past the live window, want %s", s.id, state, session.Unresponsive)
	}
	c.fullThenUnchanged(t, s, "the session's return from unresponsive")
}

func plantGrantRefused(t *testing.T) {
	grant := clocktest.New(time.Now())
	c := newCauseCase(t, causeRigConfig{grantNow: grant.Now})
	s := newCauseSession(t, "grant", "notifications.team.causes")
	c.keep(t, s)

	other := newCauseSession(t, "grant-other", "notifications.team.causes")
	refused := fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, bus.ErrPublishDenied)
	consumers := c.a.deps.consumers.consumers
	consumers.SetInfoFault(func(consumer string) error {
		if consumer == other.consumer {
			return refused
		}
		return nil
	})
	recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", other.encoded(t, other.body), nil)
	consumers.SetInfoFault(nil)
	var answer subscribeRefusal
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusServiceUnavailable || answer.Reason != refusal.NoGrant.String() {
		t.Fatalf("the plant did not take: another session's registration whose consumer call the server refused for want of a grant was answered %d %s (%v); want 503 %s",
			recorder.Code, recorder.Body.String(), err, refusal.NoGrant)
	}

	c.register(t, s, "the heartbeat while the listener's delivery grant is refused",
		causeWant{path: causeFull, status: http.StatusServiceUnavailable, reason: refusal.NoGrant.String()})
	grant.Advance(noGrantBackoff + time.Millisecond)
	c.fullThenUnchanged(t, s, "the grant restored once its refusal's backoff passed")
}

func requireCauseUncapturedWarning(t *testing.T, answer subscribeAnswer, s *causeSession, topic string, warned bool) {
	t.Helper()
	if got := slices.Contains(answer.Warnings, listenerwire.UncapturedTopicWarning(topic, s.id)); got != warned {
		t.Fatalf("the answer to %s warns that no subject captures %s: %t, want %t (warnings %v)", s.id, topic, got, warned, answer.Warnings)
	}
}

func plantWarningsDiffer(t *testing.T) {
	url := testnats.URL(t)
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic only a newer build's subject captures", rollTopic)
	}
	deployNewerBuildsStream(t, url)
	c := newCauseCaseOn(t, url, causeRigConfig{clientOptions: []bus.ConnectOption{bus.WithStreamSubjectsRefresh(100 * time.Millisecond)}})
	js := c.js(t)
	client := c.a.harness.client
	roleLane := contracts.RoleTopicPrefix + "causes-role"
	control := newCauseSession(t, "warnings-control", roleLane, bus.ExceptionTopicPrefix+roleLane, "causes.outside")
	warned := newCauseSession(t, "warnings-warned", rollTopic)
	unwarned := newCauseSession(t, "warnings-unwarned", rollTopic)
	c.keep(t, control)

	awaitDeployedCapture(t, client, rollTopic, false)
	requireCauseUncapturedWarning(t, c.register(t, warned, "the first registration", wantFullPath), warned, rollTopic, true)
	awaitPulled(t, c.a.consumers, []string{warned.id})
	c.register(t, warned, "the heartbeat before the cause", wantUnchangedPath)
	addStreamSubject(t, js, rollNewerSubject)
	awaitDeployedCapture(t, client, rollTopic, true)
	requireCauseUncapturedWarning(t, c.register(t, warned, "the registration after a subject came to capture the topic its kept answer warned", wantFullPath), warned, rollTopic, false)
	c.register(t, warned, "the heartbeat after that full registration", wantUnchangedPath)
	c.register(t, control, "the heartbeat after the subject was added", wantUnchangedPath)

	requireCauseUncapturedWarning(t, c.register(t, unwarned, "the first registration", wantFullPath), unwarned, rollTopic, false)
	awaitPulled(t, c.a.consumers, []string{unwarned.id})
	c.register(t, unwarned, "the heartbeat before the cause", wantUnchangedPath)
	retireStreamSubject(t, js, rollNewerSubject)
	awaitDeployedCapture(t, client, rollTopic, false)
	requireCauseUncapturedWarning(t, c.register(t, unwarned, "the registration after the subject that captured its topic was retired", wantFullPath), unwarned, rollTopic, true)
	c.register(t, unwarned, "the heartbeat after that full registration", wantUnchangedPath)
	c.register(t, control, "the heartbeat after the subject was retired", wantUnchangedPath)
}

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
		rig.deps.consumers.rewrites.await(testwait.Context(t))
		awaitKeptHandoversIdle(t, rig.deps.delivery, causeControllerRole)
		c.wire.syncConsumer(t, rig.deps.consumers.consumers)
		c.awaitCachedRow(t, s, "the takeover", func(topics []string) bool { return !slices.Contains(topics, roleTopic) })
		c.fullThenUnchanged(t, s, "a takeover of the session's controller role whose narrowing was left undone "+where)
	}
	takeOver(b, secondInterests, "on a second listener")

	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of the controller role back")
	takeOver(c.a, interests, "on this listener")
}

func plantLeftOutTopic(t *testing.T) {
	const leftOut = "causes.left-out"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "left-out", "notifications.team.causes")
	c.keep(t, s)
	plantRow := func(rig *causeRig, where string) {
		t.Helper()
		row, ok := c.a.harness.registry.Cached(s.id)
		if !ok {
			t.Fatalf("the answering listener's copy holds no interest row of %s", s.id)
		}
		row.Topics = append(slices.Clone(row.Topics), leftOut)
		value, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatalf("open the interest bucket: %v", err)
		}
		if _, err := kv.Put(s.id, value); err != nil {
			t.Fatalf("write an earlier build's interest row of %s: %v", s.id, err)
		}
		c.awaitCachedRow(t, s, "the earlier build's row", func(topics []string) bool { return slices.Contains(topics, leftOut) })
		answer := c.register(t, s, "the registration after an earlier build stored a left-out topic in the row "+where, wantFullPath)
		if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.Contains(warning, leftOut) }) {
			t.Errorf("the full registration after the earlier build's row names no warning of %s (warnings %v)", leftOut, answer.Warnings)
		}
		c.register(t, s, "the heartbeat after the full registration that followed the left-out topic", wantUnchangedPath)
	}
	plantRow(c.a, "on this listener's connection")
	plantRow(c.second(t, causeRigConfig{}), "on a second listener's connection")
}
