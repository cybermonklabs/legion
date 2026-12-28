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

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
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
		name         string
		setup        func(*listenerwire.SubscribeRequest) []string
		outage       func(*privateRig, func())
		afterRenewal bool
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
			outage:       beforeRenewal,
			afterRenewal: true,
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
			outage:       beforeRenewal,
			afterRenewal: true,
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
			lines := linesIn(rig.harness.logs.String(), "listener could not read which projects are private, which the registration needs; the registration is refused 503", map[string]any{"level": "WARN"})
			if len(lines) != 1 || len(fmt.Sprint(lines[0]["error"])) > 1024 {
				t.Errorf("the refusal logged %v, want one line whose error has at most 1024 bytes", lines)
			}
			for _, topic := range topics {
				role := strings.TrimPrefix(topic, "notifications.role.")
				failure, ok := rig.deps.registry.RenewalFailedWithin(role, privIntruder, time.Hour)
				want := errPrivateProjectsUnknown
				if row.afterRenewal {
					want = bus.ErrTooLarge
					if len(role) < inputBytes {
						want = nil
					}
				}
				if ok != (want != nil) || !errors.Is(failure.Err, want) {
					t.Fatalf("%s renewal failure = %+v, recorded %t; want %v", store.DiagnosticName(role), failure, ok, want)
				}
				if !ok {
					continue
				}
				length := len(failure.Err.Error())
				bound := len(role) + len(privIntruder) + 1024
				if length > bound {
					t.Errorf("role of %d bytes retained diagnostic has %d bytes; want at most %d", len(role), length, bound)
				}
			}
			if after := epochLeaderClaim(t, rig.deps.registry, renewedRole); (after.Revision != renewedBefore.Revision) != row.afterRenewal {
				t.Errorf("the refused registration left %s's claim at revision %d from %d, want it renewed %t", renewedRole, after.Revision, renewedBefore.Revision, row.afterRenewal)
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

type outageHolder struct {
	*privateRig
	own, unnamed string
}

func newOutageHolder(t *testing.T, laned bool) (holder outageHolder, blind func()) {
	t.Helper()
	rig, blind, _ := newPrivateOutageRig(t)
	holder = outageHolder{privateRig: rig, own: "legion-infra-infra-3-architect", unnamed: epochRouteRole}
	requireStatus(t, holder.register(t, holdingProcess, nil, nil), http.StatusOK, "the registration before the outage")
	mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, holder.own)
	if laned {
		mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, holder.unnamed)
	} else {
		mustStoreUnlanedEpochClaim(t, rig.deps.registry, "ses_outage_stand_in", privIntruder, holdingProcess, holder.unnamed)
	}
	requireStatus(t, holder.register(t, holdingProcess, nil, nil), http.StatusOK, "the heartbeat before the outage")
	return holder, blind
}

func (h outageHolder) register(t *testing.T, instance string, epochs map[string]uint64, topics []string) *httptest.ResponseRecorder {
	t.Helper()
	var body listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1", append([]string{releaseKeptTopic}, topics...)...)), &body); err != nil {
		t.Fatal(err)
	}
	body.ClientInstanceID, body.HolderEpochs = instance, epochs
	return h.call(t, http.MethodPost, h.namedToken(privIntruder, "INFRA"), "/v1/interests/subscribe", string(mustJSON(t, body)))
}

func (h outageHolder) rewrite(t *testing.T, role string, change func(*store.RoleClaim)) store.RoleClaim {
	t.Helper()
	claim := epochLeaderClaim(t, h.deps.registry, role)
	change(&claim)
	if _, err := registryRoleKV(t, h.deps.registry).Put(role, mustJSON(t, claim)); err != nil {
		t.Fatalf("store %s's claim: %v", role, err)
	}
	return epochLeaderClaim(t, h.deps.registry, role)
}

// TestARegistrationRefusedInAListOutageRenewsTheRolesItsProcessHolds holds a session's heartbeat that is
// answered 503 because the list of private projects cannot be read. It renews the session's entry, and with
// it each role claim its process already renews, also one of a project the listener cannot judge.
func TestARegistrationRefusedInAListOutageRenewsTheRolesItsProcessHolds(t *testing.T) {
	t.Parallel()
	const own, unnamed = "legion-infra-infra-3-architect", epochRouteRole
	for _, row := range []struct {
		name      string
		unlaned   bool
		noProcess bool
		stated    []string
		older     uint64
		topics    []string
		claim     func(*store.RoleClaim)
		entry     func(*session.SessionEntry)
		renews    []string
	}{
		{name: "stating no epoch", renews: []string{own, unnamed}},
		{name: "stating each epoch", stated: []string{own, unnamed}, renews: []string{own, unnamed}},
		{name: "stating the epoch of a role no topic names", unlaned: true, stated: []string{unnamed}, renews: []string{own, unnamed}},
		{name: "following a topic of a project the token does not name", topics: []string{"notifications.dispatch.issue.PUB.PUB-1"}, renews: []string{own, unnamed}},
		{name: "stating an older epoch", stated: []string{unnamed}, older: 1, renews: []string{own}},
		{name: "beside a claim of another process", claim: func(claim *store.RoleClaim) { claim.ClientInstanceID = "another-process" }, renews: []string{own}},
		{name: "beside a claim that names no process", claim: func(claim *store.RoleClaim) { claim.ClientInstanceID = "" }, renews: []string{own}},
		{name: "naming no process, over a claim such a registration renewed", noProcess: true, claim: func(claim *store.RoleClaim) {
			claim.ClientInstanceID, claim.RenewedWithoutProcess = "", true
		}, renews: []string{unnamed}},
		{name: "naming no process, over a claim no such registration renewed", noProcess: true, claim: func(claim *store.RoleClaim) { claim.ClientInstanceID = "" }},
		{name: "whose session's entry names another machine", entry: func(entry *session.SessionEntry) { entry.MachineID = "another-machine" }},
		{name: "whose session's entry names other projects", entry: func(entry *session.SessionEntry) { entry.Projects = []string{"INFRA", "OPS"} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, blind := newOutageHolder(t, !row.unlaned)
			registry := holder.deps.registry
			if row.claim != nil {
				holder.rewrite(t, unnamed, row.claim)
			}
			before := map[string]store.RoleClaim{own: epochLeaderClaim(t, registry, own), unnamed: epochLeaderClaim(t, registry, unnamed)}
			var epochs map[string]uint64
			for _, role := range row.stated {
				if epochs == nil {
					epochs = map[string]uint64{}
				}
				epochs[role] = before[role].HolderEpoch() - row.older
			}
			instance := holdingProcess
			if row.noProcess {
				instance = ""
			}
			if row.entry != nil {
				entry, err := holder.deps.sessions.Get(privIntruder)
				if err != nil {
					t.Fatal(err)
				}
				row.entry(&entry)
				if err := holder.deps.sessions.Put(privIntruder, entry); err != nil {
					t.Fatal(err)
				}
			}
			blind()

			answer := holder.register(t, instance, epochs, row.topics)

			requirePrivateListOutage(t, answer, "the heartbeat "+row.name)
			for role, claim := range before {
				after := epochLeaderClaim(t, registry, role)
				if renewed := after.Revision != claim.Revision; renewed != slices.Contains(row.renews, role) {
					t.Errorf("%s was renewed %t, want %v renewed", role, renewed, row.renews)
				}
				if after.HolderEpoch() != claim.HolderEpoch() || after.HolderSessionID != claim.HolderSessionID || after.ClientInstanceID != claim.ClientInstanceID {
					t.Errorf("%s's claim is %+v, want the holder, process and epoch of %+v", role, after, claim)
				}
				failure, failed := registry.RenewalFailedWithin(role, privIntruder, time.Hour)
				if failed == slices.Contains(row.renews, role) || failed && !errors.Is(failure.Err, errPrivateProjectsUnknown) {
					t.Errorf("%s has the renewal failure %v (recorded %t), want the outage for each role not renewed", role, failure.Err, failed)
				}
			}
		})
	}
}

func TestAListOutageAnswersTheSameWhateverTheStatedRolesClaimIs(t *testing.T) {
	t.Parallel()
	var first *httptest.ResponseRecorder
	for _, holds := range []string{privIntruder, privOwner, ""} {
		holder, blind := newOutageHolder(t, true)
		if holds == "" {
			if err := registryRoleKV(t, holder.deps.registry).Delete(holder.unnamed); err != nil {
				t.Fatal(err)
			}
		} else {
			holder.rewrite(t, holder.unnamed, func(claim *store.RoleClaim) { claim.HolderSessionID = holds })
		}
		blind()

		answer := holder.register(t, holdingProcess, map[string]uint64{holder.unnamed: 1}, nil)

		requirePrivateListOutage(t, answer, fmt.Sprintf("the heartbeat stating epoch 1 for a role held by %q", holds))
		if first == nil {
			first = answer
			if lines := linesIn(holder.harness.logs.String(), supersededRenewalLine, map[string]any{"role": holder.unnamed, "session_id": privIntruder}); len(lines) != 1 {
				t.Fatalf("the outage's renewal logged %v, want its refusal of the older epoch for %s once: the other answers are compared with this one", lines, holder.unnamed)
			}
		} else if answer.Body.String() != first.Body.String() || !reflect.DeepEqual(answer.Header(), first.Header()) {
			t.Errorf("a role held by %q answers %v %q, want the answer of a refused epoch, %v %q", holds, answer.Header(), answer.Body, first.Header(), first.Body)
		}
	}
}

// TestALongListOutageLeavesNoRoleToASecondProcess holds two listeners, one of which cannot read the list. The
// claims' last renewals are older than the live window when the holder's heartbeat reaches that listener, and a
// second process of the session then claims each role at the other, which recorded no failed renewal.
func TestALongListOutageLeavesNoRoleToASecondProcess(t *testing.T) {
	t.Parallel()
	holder, blind := newOutageHolder(t, true)
	other := newPrivateRigWith(t, privateRigOptions{url: holder.url, noBucket: true})
	other.read(t)
	for _, role := range []string{holder.own, holder.unnamed} {
		holder.rewrite(t, role, func(claim *store.RoleClaim) {
			claim.ClaimedAt = time.Now().Add(-2 * roleClaimLiveWindow(holder.deps)).UnixMilli()
			claim.RenewedAt = claim.ClaimedAt
		})
	}
	blind()

	requirePrivateListOutage(t, holder.register(t, holdingProcess, nil, nil), "the holder's heartbeat")

	for _, role := range []string{holder.own, holder.unnamed} {
		answer := other.callShared(t, http.MethodPost, "/v1/roles/set", string(mustJSON(t, map[string]any{"session_id": privIntruder, "role": role, "client_instance_id": "another-process", "soft": true})))
		requireStatus(t, answer, http.StatusConflict, "the second process's claim of "+role)
		if claim := epochLeaderClaim(t, holder.deps.registry, role); !claim.HeldByClaimant(privIntruder, holdingProcess) {
			t.Errorf("%s's claim is %+v after the second process asked for it, want the holder's", role, claim)
		}
	}
}
