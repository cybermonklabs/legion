package main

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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestPrivateListOutageDiagnosticsStayBoundedForEveryCachedRoleLane(t *testing.T) {
	t.Parallel()
	const inputBytes, unjudgedRoleCount = 4096, 256
	beforeRequest := func(_ *privateRig, blind func()) { blind() }
	beforeRenewal := func(rig *privateRig, blind func()) {
		rig.deps.afterRegistrationUnlock = func(string) { blind() }
	}
	for _, row := range []struct {
		name    string
		setup   func(*listenerwire.SubscribeRequest) []string
		outage  func(*privateRig, func())
		renewed bool
	}{
		{
			name: "stated role",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				body.HolderEpochs[" \tPUB."+strings.Repeat("x", inputBytes)+"\n "] = 1
				return nil
			},
			outage: beforeRequest,
		},
		{
			name: "topic",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				body.Topics = []string{"notifications.dispatch.issue.PUB." + strings.Repeat("x", inputBytes)}
				return nil
			},
			outage: beforeRequest,
		},
		{
			name: "six long unjudged roles",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				var topics []string
				for i := range 6 {
					role := fmt.Sprintf("PUB.%s-%d", strings.Repeat("x", inputBytes), i)
					body.HolderEpochs[role] = 1
					topics = append(topics, epochLane(role))
				}
				return topics
			},
			outage:  beforeRenewal,
			renewed: true,
		},
		{
			name: "256 unjudged roles",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				var topics []string
				for i := range unjudgedRoleCount {
					role := fmt.Sprintf("PUB.unjudged-%03d", i)
					body.HolderEpochs[role] = 1
					topics = append(topics, epochLane(role))
				}
				return topics
			},
			outage:  beforeRenewal,
			renewed: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			var body listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1")), &body); err != nil {
				t.Fatal(err)
			}
			body.ClientInstanceID = holdingProcess
			const renewedRole, refusedRole = "INFRA.outage-one", "INFRA.outage-two"
			body.HolderEpochs = map[string]uint64{refusedRole: 1}
			judged := []string{renewedRole, refusedRole, "INFRA.outage-three"}
			topics := append(lanes(false, judged...), row.setup(&body)...)
			slices.Sort(topics)
			if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: privIntruder, MachineID: "test-machine"}, topics); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the session's cached role lanes", func() bool {
				cached, ok := rig.deps.registry.Cached(privIntruder)
				return ok && slices.Equal(cached.Topics, topics)
			})
			renewedBefore := mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, renewedRole)
			mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, refusedRole)
			row.outage(rig, blind)
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}

			answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), "/v1/interests/subscribe", string(encoded))

			requirePrivateListOutage(t, answer, row.name)
			for _, topic := range topics {
				role := strings.TrimPrefix(topic, "notifications.role.")
				failure, ok := rig.deps.registry.RenewalFailedWithin(role, privIntruder, time.Hour)
				if row.renewed && slices.Contains(judged, role) {
					if ok {
						t.Errorf("%s has the renewal failure %v, want none: the request's renewal judged it before the 503", role, failure.Err)
					}
					continue
				}
				if !ok || !errors.Is(failure.Err, errPrivateProjectsUnknown) {
					t.Fatalf("%s renewal failure = %+v, recorded %t; want the private-list outage", role, failure, ok)
				}
				length := len(failure.Err.Error())
				bound := len(role) + len(privIntruder) + 1024
				if length > bound {
					t.Errorf("role of %d bytes retained diagnostic has %d bytes; want at most %d", len(role), length, bound)
				}
			}
			if after := epochLeaderClaim(t, rig.deps.registry, renewedRole); (after.Revision != renewedBefore.Revision) != row.renewed {
				t.Errorf("the refused registration left %s's claim at revision %d from %d, want it renewed %t", renewedRole, after.Revision, renewedBefore.Revision, row.renewed)
			}
		})
	}
}

type privateOutageOnRoleScan struct {
	jetstream.KeyValue
	blind func()
}

func (kv privateOutageOnRoleScan) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	kv.blind()
	return kv.KeyValue.Watch(ctx, keys, opts...)
}

func TestFallbackDeregistrationKeepsTheSamePrivateOutageForHeldAndAbsentStatedRoles(t *testing.T) {
	t.Parallel()
	const privateRole, laterRole = "PRIV.lead", "PUB.zeta"
	var firstBody string
	for _, row := range []struct {
		name, holder string
	}{
		{"held by another session", privOwner},
		{"unclaimed", ""},
		{"held by the caller without a lane", privIntruder},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, blind, _ := newPrivateOutageRig(t)
			rig.makePrivate(t, "PRIV")
			if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: privIntruder, MachineID: "test-machine"}, []string{releaseKeptTopic}); err != nil {
				t.Fatal(err)
			}
			roleKV := registryRoleKV(t, rig.deps.registry)
			if row.holder != "" {
				if err := putSweepRouteRoleClaim(roleKV, privateRole, row.holder, holdingProcess); err != nil {
					t.Fatal(err)
				}
			}
			if err := putSweepRouteRoleClaim(roleKV, laterRole, privIntruder, holdingProcess); err != nil {
				t.Fatal(err)
			}
			privateBefore := epochLeaderClaim(t, rig.deps.registry, privateRole)
			laterBefore := epochLeaderClaim(t, rig.deps.registry, laterRole)
			if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); !slices.Equal(topics, []string{releaseKeptTopic}) {
				t.Fatalf("caller topics = %v; want the same ordinary row with no role lanes", topics)
			}
			refuseRoleClaimView(t, rig.deps.registry)
			if err := rig.deps.registry.RoleViewErr(); !errors.Is(err, store.ErrRoleViewNotReady) {
				t.Fatalf("role view = %v; want ErrRoleViewNotReady so the request scans", err)
			}
			swapRegistryRoleHandle(t, rig.deps.registry, func(base bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(base.Legacy(), privateOutageOnRoleScan{KeyValue: base.WatchHandle(), blind: blind}, base.Streams())
			})
			if _, readable := rig.private.current(); !readable {
				t.Fatal("private list is unreadable before the request's preflight")
			}
			encoded, err := json.Marshal(listenerwire.UnsubscribeRequest{
				SessionID: privIntruder, ClientInstanceID: holdingProcess, HolderEpochs: map[string]uint64{privateRole: 1},
			})
			if err != nil {
				t.Fatal(err)
			}

			answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), "/v1/interests/unsubscribe", string(encoded))

			if _, readable := rig.private.current(); readable {
				t.Error("the fallback scan did not make the private list unreadable")
			}
			if after := epochLeaderClaim(t, rig.deps.registry, privateRole); !reflect.DeepEqual(after, privateBefore) {
				t.Errorf("private claim changed from %+v to %+v during the outage", privateBefore, after)
			}
			if after := epochLeaderClaim(t, rig.deps.registry, laterRole); !reflect.DeepEqual(after, laterBefore) {
				t.Errorf("later PUB.zeta claim changed from %+v to %+v; want the scan to stop at PRIV.lead even when it is absent", laterBefore, after)
			}
			if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); !slices.Equal(topics, []string{releaseKeptTopic}) {
				t.Errorf("caller topics changed to %v during the outage; want the fixed ordinary row unchanged", topics)
			}
			requirePrivateListOutage(t, answer, row.name)
			if firstBody == "" {
				firstBody = answer.Body.String()
			} else if answer.Body.String() != firstBody {
				t.Errorf("outage body = %q; want %q regardless of the private role's occupancy", answer.Body.String(), firstBody)
			}
		})
	}
}

func newPrivateOutageRig(t *testing.T) (rig *privateRig, blind, see func()) {
	t.Helper()
	var offset atomic.Int64
	rig = newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
	blind = func() { offset.Store(int64(privateProjectsStale + time.Minute)) }
	see = func() {
		offset.Store(0)
		rig.read(t)
	}
	return rig, blind, see
}

func requirePrivateListOutage(t *testing.T, answer *httptest.ResponseRecorder, what string) {
	t.Helper()
	var refusal edgeAnswer
	_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
	if answer.Code != http.StatusServiceUnavailable || refusal.Reason != privateProjectsUnknown || answer.Header().Get("Retry-After") != "1" {
		t.Fatalf("%s answered %d %s with Retry-After %q, want 503 %s with Retry-After: 1",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), answer.Header().Get("Retry-After"), privateProjectsUnknown)
	}
}

func runPrivateStatedEpochWhileTheListIsUnreadable(t *testing.T) {
	const role, infraRole, noProjectRole, standIn = epochRouteRole, "legion-infra-infra-3-architect", "lead-reviewer", "ses_epoch_route_stand_in"
	seed := func(t *testing.T, rig *privateRig, role string) store.RoleClaim {
		t.Helper()
		if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: privIntruder, MachineID: "test-machine"}, []string{releaseKeptTopic}); err != nil {
			t.Fatalf("register %s's interests: %v", privIntruder, err)
		}
		claim := mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, role)
		if claim.HolderSessionID != privIntruder || claim.HolderEpoch() <= 1 {
			t.Fatalf("UNKNOWN: the grant of %s left %+v, not a claim of %s carrying an epoch above 1, so the row tests nothing", role, claim, privIntruder)
		}
		return claim
	}
	stood := func(t *testing.T, rig *privateRig, role string, before store.RoleClaim, laned bool) {
		t.Helper()
		if after := epochLeaderClaim(t, rig.deps.registry, role); !reflect.DeepEqual(after, before) {
			t.Fatalf("after the request the leader holds %+v for %s, want %+v at its revision: a request answered 503 writes no role claim", after, role, before)
		}
		if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); laned && !slices.Contains(topics, epochLane(role)) {
			t.Fatalf("after the request %s's record holds %v, want %s still there", privIntruder, topics, epochLane(role))
		}
	}
	unsubscribe := func(t *testing.T, rig *privateRig, token, instance string, topics []string, epochs map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: privIntruder, Topics: topics, ClientInstanceID: instance})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(encoded, &body); err != nil {
			t.Fatal(err)
		}
		body["holder_epochs"] = epochs
		if encoded, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
		return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", string(encoded))
	}
	refusals := func(t *testing.T, answer *httptest.ResponseRecorder, what string) []listenerwire.RoleEffectRefusal {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, what)
		var decoded listenerwire.UnsubscribeResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode %s's answer %s: %v", what, answer.Body.String(), err)
		}
		return decoded.RoleRefusals
	}

	t.Run("E1", func(t *testing.T) {
		t.Parallel()
		rig, blind, _ := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		rig.deps.checkCounters = newProductionCheckCounters(rig.met)
		rig.deps.consumers.checkCounters = rig.deps.checkCounters
		requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe",
			consumerRegistration(privIntruder, "epoch-1", releaseKeptTopic)), http.StatusOK, "the registration before the outage")
		awaitPulled(t, rig.consumers, []string{privIntruder})
		before := mustStoreUnlanedEpochClaim(t, rig.deps.registry, standIn, privIntruder, holdingProcess, role)
		interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		recorded, found := rig.deps.known.Get(privIntruder)
		if !found {
			t.Fatal("the known-session copy has no record of the registration before the outage")
		}
		recorded.Principal = "earlier@example.com"
		recorded.Scope = session.NewKnownScope(recorded.Principal, []string{"INFRA"})
		admission, err := rig.deps.known.AdmitRegistration(testwait.Context(t), privIntruder, recorded.Principal, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.deps.known.RecordRegistrationWithin(testwait.Context(t), admission, recorded, nil); err != nil {
			t.Fatal(err)
		}
		interestBefore, err := interests.Get(privIntruder)
		if err != nil {
			t.Fatal(err)
		}
		knownBefore, err := known.Get(privIntruder)
		if err != nil {
			t.Fatal(err)
		}
		var knownRecordBefore session.KnownSession
		if err := json.Unmarshal(knownBefore.Value(), &knownRecordBefore); err != nil {
			t.Fatal(err)
		}
		if !knownRecordBefore.PrincipalRecorded || knownRecordBefore.Principal != recorded.Principal {
			t.Fatalf("the known-session record names principal %q, recorded %t; want %q recorded before the outage",
				knownRecordBefore.Principal, knownRecordBefore.PrincipalRecorded, recorded.Principal)
		}
		consumerBefore, err := rig.consumers.Info(testwait.Context(t), privIntruder)
		if err != nil {
			t.Fatal(err)
		}
		fullBefore, unchangedBefore := registrationsOn(t, rig.met)
		wire := watchCauseWire(t, rig.url, "$JS.API.>", "$KV.>")
		from := wire.syncRig(t, rig.sessionConsumerRig)
		blind()
		var body map[string]any
		if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1", epochRouteJoined)), &body); err != nil {
			t.Fatal(err)
		}
		body["client_instance_id"] = holdingProcess
		body["holder_epochs"] = map[string]uint64{role: before.HolderEpoch() - 1}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}

		answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))

		requirePrivateListOutage(t, answer, "the registration stating an older epoch for "+role)
		stood(t, rig, role, before, false)
		to := wire.syncRig(t, rig.sessionConsumerRig)
		for _, record := range []struct {
			name   string
			bucket natsgo.KeyValue
			before natsgo.KeyValueEntry
		}{
			{"interest", interests, interestBefore},
			{"known-session", known, knownBefore},
		} {
			after, err := record.bucket.Get(privIntruder)
			if err != nil {
				t.Fatal(err)
			}
			if record.name == "known-session" {
				var knownRecordAfter session.KnownSession
				if err := json.Unmarshal(after.Value(), &knownRecordAfter); err != nil {
					t.Fatal(err)
				}
				if !knownRecordAfter.PrincipalRecorded || knownRecordAfter.Principal != knownRecordBefore.Principal {
					t.Errorf("the start-outage 503 changed the recorded principal from %q to %q, recorded %t; want the prior principal preserved",
						knownRecordBefore.Principal, knownRecordAfter.Principal, knownRecordAfter.PrincipalRecorded)
				}
			}
			if after.Revision() != record.before.Revision() || string(after.Value()) != string(record.before.Value()) {
				t.Errorf("the start-outage 503 changed the %s record from revision %d to %d; want no normal registration or admission write",
					record.name, record.before.Revision(), after.Revision())
			}
			if writes := wire.count(testnats.KVSubject(record.bucket.Bucket(), privIntruder), from, to); writes != 0 {
				t.Errorf("the start-outage 503 sent %d %s writes; want none before the refusal", writes, record.name)
			}
		}
		for _, subject := range wire.log[from:to] {
			if strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.") {
				t.Errorf("the start-outage 503 sent consumer create or update %s; want no consumer write", subject)
			}
		}
		consumerAfter, err := rig.consumers.Info(testwait.Context(t), privIntruder)
		if errors.Is(err, natsgo.ErrConsumerNotFound) || err == nil && !reflect.DeepEqual(consumerAfter.Config, consumerBefore.Config) {
			t.Errorf("the start-outage 503 changed the session consumer; want its original configuration: %v", err)
		} else if err != nil {
			t.Fatal(err)
		}
		if full, unchanged := registrationsOn(t, rig.met); full != fullBefore || unchanged != unchangedBefore {
			t.Errorf("the start-outage 503 counted registrations full +%d, unchanged +%d; want neither normal path nor admission", full-fullBefore, unchanged-unchangedBefore)
		}
	})
	t.Run("E1 whose list turns unreadable between the statement and the renewal", func(t *testing.T) {
		t.Parallel()
		rig, blind, _ := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		before := seed(t, rig, role)
		rig.deps.afterRegistrationUnlock = func(string) { blind() }
		var body map[string]any
		if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1")), &body); err != nil {
			t.Fatal(err)
		}
		body["client_instance_id"] = holdingProcess
		body["holder_epochs"] = map[string]uint64{role: before.HolderEpoch()}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}

		answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))

		requirePrivateListOutage(t, answer, "the registration stating "+role+"'s epoch, whose list turned unreadable before its renewal")
		stood(t, rig, role, before, true)
	})
	t.Run("E1 whose list turns unreadable after its row write takes off the record what the row lost", func(t *testing.T) {
		t.Parallel()
		const lost, added = "notifications.team.outage-lost", "notifications.team.outage-added"
		rig, blind, see := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		register := func(stated map[string]uint64, topics ...string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(mustJSON(t, listenerwire.SubscribeRequest{
				SessionID: privIntruder, Topics: topics, SelfSubscribed: true,
				Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
				ClientInstanceID: holdingProcess, HolderEpochs: stated,
			})))
		}
		requireStatus(t, register(nil, releaseKeptTopic, lost), http.StatusOK, "setup: the first registration")
		before := mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, role)
		if _, err := rig.deps.registry.Remove(testwait.Context(t), privIntruder, []string{lost}, store.RoleReleaseAuthority{}, nil); err != nil {
			t.Fatalf("setup: remove %s from the row alone: %v", lost, err)
		}
		if topics := knownRecordAtTheLeader(t, rig.deps.known, privIntruder).Topics; !slices.Contains(topics, lost) {
			t.Fatalf("UNKNOWN: before the registration the record holds %v without %s, so the row tests nothing", topics, lost)
		}
		stated := map[string]uint64{role: before.HolderEpoch()}
		rig.deps.afterRegistrationUnlock = func(string) { blind() }

		requirePrivateListOutage(t, register(stated, releaseKeptTopic, added), "the registration whose list turned unreadable after its row write")

		if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); !slices.Contains(topics, added) {
			t.Fatalf("UNKNOWN: the registration answered 503 left the row %v without %s, so it changed no row", topics, added)
		}
		topics := knownRecordAtTheLeader(t, rig.deps.known, privIntruder).Topics
		if slices.Contains(topics, lost) || slices.Contains(topics, added) || !slices.Contains(topics, releaseKeptTopic) {
			t.Errorf("after the 503 the record holds %v, want %s with neither %s, which the row lost, nor %s, which only a registration that lands adds", topics, releaseKeptTopic, lost, added)
		}
		stood(t, rig, role, before, true)
		rig.deps.afterRegistrationUnlock = nil
		see()

		requireStatus(t, register(stated, releaseKeptTopic, added), http.StatusOK, "the registration sent again once the list reads")
		if topics := knownRecordAtTheLeader(t, rig.deps.known, privIntruder).Topics; !slices.Contains(topics, added) || slices.Contains(topics, lost) {
			t.Errorf("after the registration sent again the record holds %v, want %s and no %s", topics, added, lost)
		}
	})
	t.Run("E1 on the unchanged path whose list turns unreadable between the statement and the renewal", func(t *testing.T) {
		t.Parallel()
		c := newQuietCauseCase(t, causeRigConfig{})
		var offset atomic.Int64
		private := listedCopy()
		private.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		var unlocked causeHook
		c.a.deps.privateProjects = private
		c.a.deps.afterRegistrationUnlock = unlocked.call
		registry := c.a.harness.registry
		s := newCauseSession(t, "unjudged_unchanged", "notifications.team.unjudged")
		s.body = s.body.with("client_instance_id", holdingProcess)
		s.caller = &ciphertoken.Caller{Session: s.id, Person: "unjudged@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"INFRA"}}
		c.register(t, s, "the first registration", wantFullPath)
		awaitPulled(t, c.a.consumers, []string{s.id})
		granted := mustGrantEpochRole(t, registry, s.id, holdingProcess, role)
		mustGrantEpochRole(t, registry, s.id, holdingProcess, infraRole)
		c.fullThenUnchanged(t, s, "the grant of "+role)
		before := epochLeaderClaim(t, registry, role)
		judged := epochLeaderClaim(t, registry, infraRole)
		if before.HolderSessionID != s.id || before.ClientInstanceID != holdingProcess || before.HolderEpoch() != granted.HolderEpoch() || before.HolderEpoch() <= 1 {
			t.Fatalf("UNKNOWN: the leader holds %+v for %s, not %s's claim at the granted epoch %d, so the row tests nothing", before, role, s.id, granted.HolderEpoch())
		}
		for _, held := range []string{role, infraRole} {
			if failure, failed := registry.RenewalFailedWithin(held, s.id, time.Hour); failed {
				t.Fatalf("UNKNOWN: %s has the renewal failure %v before the outage, so the row tests nothing", held, failure.Err)
			}
		}
		unlocked.set(func(string) { offset.Store(int64(privateProjectsStale + time.Minute)) })
		accepted := strings.Count(c.a.harness.logs.String(), "listener registration accepted")
		what := "the unchanged heartbeat stating " + role + "'s epoch, whose list turned unreadable before its renewal"
		var answer *httptest.ResponseRecorder

		registerOnWire(t, c.wire, c.a.sessionConsumerRig, c.a.met, s, what, causeWant{path: causeUnchanged, status: http.StatusServiceUnavailable}, func() *httptest.ResponseRecorder {
			answer = c.a.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body.with("holder_epochs", map[string]uint64{role: before.HolderEpoch(), infraRole: judged.HolderEpoch()})), s.caller)
			return answer
		})

		requirePrivateListOutage(t, answer, what)
		if after := epochLeaderClaim(t, registry, role); !reflect.DeepEqual(after, before) {
			t.Errorf("after %s the leader holds %+v for %s, want %+v at its revision: the unjudged renewal writes no claim", what, after, role, before)
		}
		if failure, failed := registry.RenewalFailedWithin(role, s.id, time.Hour); !failed || !errors.Is(failure.Err, errPrivateProjectsUnknown) {
			t.Errorf("after %s the renewal failure of %s is %v (recorded %t), want the private-list outage", what, role, failure.Err, failed)
		}
		if after := epochLeaderClaim(t, registry, infraRole); after.Revision <= judged.Revision {
			t.Fatalf("UNKNOWN: after %s %s stands at revision %d, %d before, so the heartbeat did not renew it", what, infraRole, after.Revision, judged.Revision)
		}
		if failure, failed := registry.RenewalFailedWithin(infraRole, s.id, time.Hour); failed {
			t.Errorf("after %s %s has the renewal failure %v, want none: the renewal judged it, since the token names its project", what, infraRole, failure.Err)
		}
		if lines := strings.Count(c.a.harness.logs.String(), "listener registration accepted") - accepted; lines != 0 {
			t.Errorf("%s wrote %d lines that the registration was accepted, want none: the 503 answers in place of the unchanged path's 200", what, lines)
		}
	})
	t.Run("E1 stating an older epoch for a role of private PRIV, whose list turns unreadable in the admission", func(t *testing.T) {
		t.Parallel()
		rig, blind, _ := newPrivateOutageRig(t)
		reads := &knownLeaderReads{}
		rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
		rig.rebuildRoutes()
		reads.open(t, rig.url)
		token := rig.namedToken(privIntruder, "INFRA")
		before := mustStoreUnlanedEpochClaim(t, rig.deps.registry, standIn, privIntruder, holdingProcess, privRole)
		rig.makePrivate(t, "PRIV")
		var blinded atomic.Bool
		reads.arm(privIntruder, func(_ context.Context, n int) error {
			if n == 1 {
				blind()
				blinded.Store(true)
			}
			return nil
		}, nil)
		var body map[string]any
		if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1")), &body); err != nil {
			t.Fatal(err)
		}
		body["client_instance_id"] = holdingProcess
		body["holder_epochs"] = map[string]uint64{privRole: before.HolderEpoch() - 1}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		what := fmt.Sprintf("the registration stating epoch %d for %s, whose list turned unreadable in its admission", before.HolderEpoch()-1, privRole)

		answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))

		reads.disarm()
		if !blinded.Load() {
			t.Fatalf("UNKNOWN: %s made no admission read that turned the list stale, so the row tests nothing", what)
		}
		if after := epochLeaderClaim(t, rig.deps.registry, privRole); !reflect.DeepEqual(after, before) {
			t.Errorf("after %s the leader holds %+v for %s, want %+v at its revision: no stated role is written without its judgement", what, after, privRole, before)
		}
		requirePrivateListOutage(t, answer, what)
	})
	for _, kind := range []struct {
		id, instance string
		named        bool
	}{
		{id: "E2", instance: holdingProcess, named: true},
		{id: "E3", instance: "", named: true},
		{id: "E4", instance: holdingProcess},
	} {
		t.Run(kind.id, func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			token := rig.namedToken(privIntruder, "INFRA")
			before := seed(t, rig, role)
			var topics []string
			if kind.named {
				topics = lanes(false, role)
			}
			blind()

			answer := unsubscribe(t, rig, token, kind.instance, topics, map[string]any{role: before.HolderEpoch() - 1})

			requirePrivateListOutage(t, answer, kind.id+" stating an older epoch for "+role)
			stood(t, rig, role, before, true)
		})
	}
	for _, order := range []struct {
		name  string
		roles []string
	}{
		{"unnamed project first", []string{role, infraRole}},
		{"own project first", []string{infraRole, role}},
	} {
		t.Run("mixed: E2 stating an older epoch for the unnamed project's role and the claim's epoch for INFRA's/"+order.name, func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			token := rig.namedToken(privIntruder, "INFRA")
			pub, infra := seed(t, rig, role), seed(t, rig, infraRole)
			blind()

			answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, order.roles...), map[string]any{role: pub.HolderEpoch() - 1, infraRole: infra.HolderEpoch()})

			requirePrivateListOutage(t, answer, "E2 stating an older epoch for "+role+" and the claim's for "+infraRole)
			stood(t, rig, role, pub, true)
			stood(t, rig, infraRole, infra, true)
		})
	}
	t.Run("positive: during the outage a role of no project or of the token's own project stated older is refused superseded", func(t *testing.T) {
		t.Parallel()
		rig, blind, _ := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		claims := map[string]store.RoleClaim{noProjectRole: seed(t, rig, noProjectRole), infraRole: seed(t, rig, infraRole)}
		blind()
		for _, stated := range []string{noProjectRole, infraRole} {
			what := "E2 stating an older epoch for " + stated + " during the outage"
			answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, stated), map[string]any{stated: claims[stated].HolderEpoch() - 1})
			if got, want := refusals(t, answer, what), []listenerwire.RoleEffectRefusal{{Role: stated, Reason: supersededReason}}; !slices.Equal(got, want) {
				t.Fatalf("%s answered role_refusals %+v, want %+v", what, got, want)
			}
			stood(t, rig, stated, claims[stated], true)
		}
	})
	for _, epoch := range []struct {
		name  string
		value any
	}{{"0", uint64(0)}, {"null", nil}} {
		t.Run("positive: during the outage the unnamed project's role stated as "+epoch.name+" states no epoch", func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			token := rig.namedToken(privIntruder, "INFRA")
			seed(t, rig, role)
			blind()
			what := "E2 stating " + epoch.name + " for " + role + " during the outage"

			answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, role), map[string]any{role: epoch.value})

			if got := refusals(t, answer, what); got != nil {
				t.Fatalf("%s answered role_refusals %+v, want none", what, got)
			}
			if after := epochLeaderClaim(t, rig.deps.registry, role); !reflect.DeepEqual(after, store.RoleClaim{}) {
				t.Fatalf("after %s the leader holds %+v, want no claim: the release frees it", what, after)
			}
			if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); slices.Contains(topics, epochLane(role)) {
				t.Fatalf("after %s %s's record holds %v, want %s gone", what, privIntruder, topics, epochLane(role))
			}
		})
	}
	t.Run("positive: once the list reads again the unnamed project's role stated older is refused superseded", func(t *testing.T) {
		t.Parallel()
		rig, blind, see := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		before := seed(t, rig, role)
		blind()
		if _, readable := rig.private.current(); readable {
			t.Fatal("UNKNOWN: the copy of the private projects still holds a list the listener may act on, so the row reads the list again after no outage")
		}
		see()
		what := "E2 stating an older epoch for " + role + " once the list reads again"

		answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, role), map[string]any{role: before.HolderEpoch() - 1})

		if got, want := refusals(t, answer, what), []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}; !slices.Equal(got, want) {
			t.Fatalf("%s answered role_refusals %+v, want %+v", what, got, want)
		}
		stood(t, rig, role, before, true)
	})
}

func runRekeyingRegistrationStatesAnOlderEpoch(t *testing.T) {
	const role, token = "legion-infra-infra-3-architect", "access-token-of-the-restored-machine"
	for _, row := range []struct {
		name   string
		outage bool
	}{
		{"the role is refused and the new key is recorded", false},
		{"a list that turns unreadable before the renewal leaves the held key", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, blind, see := newPrivateOutageRig(t)
			requireStatus(t, rig.call(t, http.MethodPost, rig.personToken(privIntruder), "/v1/interests/subscribe",
				consumerRegistration(privIntruder, "epoch-1", releaseKeptTopic)), http.StatusOK, "the registration of the first machine")
			before := mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, role)
			requireKey := func(when string, caller *ciphertokentest.Caller) session.KnownSession {
				t.Helper()
				record := knownRecordAtTheLeader(t, rig.deps.known, privIntruder)
				if record.KeyThumbprint != caller.JKT() {
					t.Fatalf("%s the known-session record holds key %q, want %q", when, record.KeyThumbprint, caller.JKT())
				}
				return record
			}
			held := requireKey("before the re-key", rig.caller)
			if held.ProofHash == "" || held.KeyPrincipal == "" {
				t.Fatalf("UNKNOWN: the first registration recorded proof hash %q and key principal %q, so the 503 could change neither", held.ProofHash, held.KeyPrincipal)
			}
			restored := ciphertokentest.NewCaller(t)
			rig.broker.Says(token, sessionAnswer(privIntruder, "outside@example.com", restored.JKT()))
			body := mustJSON(t, listenerwire.SubscribeRequest{
				SessionID: privIntruder, Topics: []string{releaseKeptTopic}, SelfSubscribed: true,
				Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-2"},
				ClientInstanceID: holdingProcess, HolderEpochs: map[string]uint64{role: before.HolderEpoch() - 1},
			})
			register := func() *httptest.ResponseRecorder {
				answer := httptest.NewRecorder()
				rig.handler.ServeHTTP(answer, brokerTokenRequest(t, restored, http.MethodPost, "/v1/interests/subscribe", token, string(body)))
				return answer
			}

			if row.outage {
				rig.deps.afterRegistrationUnlock = func(string) { blind() }
				requirePrivateListOutage(t, register(), "the re-keying registration")
				after := requireKey("after the 503", rig.caller)
				if after.ProofHash != held.ProofHash || after.KeyPrincipal != held.KeyPrincipal || after.KeyPrincipalThumbprint != held.KeyPrincipalThumbprint {
					t.Errorf("the 503 changed the held key's proof hash or principal: %q of %q, want %q of %q with the same proof hash",
						after.KeyPrincipalThumbprint, after.KeyPrincipal, held.KeyPrincipalThumbprint, held.KeyPrincipal)
				}
				rig.deps.afterRegistrationUnlock = nil
				see()
			}
			answer := register()

			requireStatus(t, answer, http.StatusOK, "the re-keying registration")
			requireKey("after the answer", restored)
			var registered listenerwire.SubscribeResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
				t.Fatal(err)
			}
			if want := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}; !slices.Equal(registered.RoleRefusals, want) {
				t.Errorf("the re-keying registration refused %+v, want %+v", registered.RoleRefusals, want)
			}
			if after := epochLeaderClaim(t, rig.deps.registry, role); !reflect.DeepEqual(after, before) {
				t.Errorf("the leader holds %+v for %s, want %+v at its revision", after, role, before)
			}
		})
	}
}
