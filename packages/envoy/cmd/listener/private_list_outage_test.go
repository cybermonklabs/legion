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

	"github.com/sjawhar/envoy/clock/clocktest"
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
	return h.registerSession(t, privIntruder, instance, epochs, topics)
}

func (h outageHolder) registerSession(t *testing.T, sessionID, instance string, epochs map[string]uint64, topics []string) *httptest.ResponseRecorder {
	t.Helper()
	var body listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(consumerRegistration(sessionID, "epoch-1", append([]string{releaseKeptTopic}, topics...)...)), &body); err != nil {
		t.Fatal(err)
	}
	body.ClientInstanceID, body.HolderEpochs = instance, epochs
	return h.call(t, http.MethodPost, h.namedToken(sessionID, "INFRA"), "/v1/interests/subscribe", string(mustJSON(t, body)))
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

const missedRole = "legion-infra-infra-3-tester"

func newLoadingOutageHolder(t *testing.T, laned bool) (holder outageHolder, other *privateRig, blind, loaded func()) {
	t.Helper()
	holder, blind = newOutageHolder(t, true)
	other = newPrivateRigWith(t, privateRigOptions{url: holder.url, noBucket: true})
	other.read(t)
	registry := holder.deps.registry
	loaded = refuseRoleClaimView(t, registry)
	if laned {
		replaceUnfedWatcher(t, registry, "watcher", "interest registry", func(kv bus.KeyValue) bus.KeyValue { return kv })
		mustGrantEpochRole(t, other.deps.registry, privIntruder, holdingProcess, missedRole)
	} else {
		mustStoreUnlanedEpochClaim(t, other.deps.registry, "ses_outage_stand_in", privIntruder, holdingProcess, missedRole)
	}
	cached, _ := registry.Cached(privIntruder)
	if registry.RoleViewErr() == nil || laned == (registry.Servable() == nil) || slices.Contains(cached.Topics, epochLane(missedRole)) {
		t.Fatalf("UNKNOWN: the listener has the claims (%v), the registrations (%v) or %s in %v, so the row tests nothing", registry.RoleViewErr(), registry.Servable(), missedRole, cached.Topics)
	}
	return holder, other, blind, loaded
}

func (h outageHolder) lapse(t *testing.T, roles ...string) {
	t.Helper()
	for _, role := range roles {
		h.rewrite(t, role, func(claim *store.RoleClaim) {
			claim.ClaimedAt = time.Now().Add(-2 * roleClaimLiveWindow(h.deps)).UnixMilli()
			claim.RenewedAt = claim.ClaimedAt
		})
	}
}

func requireSecondProcessRefused(t *testing.T, rig *privateRig, role string) {
	t.Helper()
	answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), "/v1/roles/set", string(mustJSON(t, map[string]any{"session_id": privIntruder, "role": role, "client_instance_id": "another-process", "soft": true})))
	requireStatus(t, answer, http.StatusConflict, "the second process's claim of "+role)
}

// TestALongListOutageLeavesNoRoleToASecondProcess holds two listeners, one of which cannot read the list. The
// claims' last renewals are older than the live window when the holder's heartbeat reaches that listener, and a
// second process of the session then claims each role at the other, which recorded no failed renewal. The first
// listener may still be loading its own copies of the claims and the registrations, and then finds a role that
// they lack where the heartbeat states it or the session's stored registration names it.
func TestALongListOutageLeavesNoRoleToASecondProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		loads, laned bool
	}{
		{name: "at a listener whose copies are complete"},
		{name: "of a role that only the heartbeat names, at a listener that loads the claims", loads: true},
		{name: "of a role that only the stored registration names, at a listener that loads both", loads: true, laned: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var holder outageHolder
			var other *privateRig
			var blind func()
			var epochs map[string]uint64
			var missed []string
			if row.loads {
				holder, other, blind, _ = newLoadingOutageHolder(t, row.laned)
				missed = []string{missedRole}
				if !row.laned {
					epochs = map[string]uint64{missedRole: epochLeaderClaim(t, holder.deps.registry, missedRole).HolderEpoch()}
				}
			} else {
				holder, blind = newOutageHolder(t, true)
				other = newPrivateRigWith(t, privateRigOptions{url: holder.url, noBucket: true})
				other.read(t)
			}
			roles := append([]string{holder.own, holder.unnamed}, missed...)
			holder.lapse(t, roles...)
			blind()

			requirePrivateListOutage(t, holder.register(t, holdingProcess, epochs, nil), "the holder's heartbeat")

			for _, role := range roles {
				requireSecondProcessRefused(t, other, role)
				if claim := epochLeaderClaim(t, holder.deps.registry, role); !claim.HeldByClaimant(privIntruder, holdingProcess) {
					t.Errorf("%s's claim is %+v after the second process asked for it, want the holder's", role, claim)
				}
			}
		})
	}
}

// TestARoleThatAListOutageLeavesUnrenewedGoesToNoSecondProcess holds a listener that finds a role only in the
// heartbeat or in the session's stored registration, and does not renew its claim. The 503 does not tell the
// process so, and the listener keeps the outage on record for the role: once it has loaded the claims, it
// refuses the role to a second process of the session.
func TestARoleThatAListOutageLeavesUnrenewedGoesToNoSecondProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		laned  bool
		older  uint64
		madeUp int
		claim  func(*store.RoleClaim)
		entry  func(*session.SessionEntry)
	}{
		{name: "refused for an older epoch", older: 1},
		{name: "whose claim names no process", laned: true, claim: func(claim *store.RoleClaim) { claim.ClientInstanceID = "" }},
		{name: "of a session whose entry names another machine", entry: movedToAnotherMachine},
		{name: "stated as the last of 64 by a session whose entry names another machine", madeUp: 63, entry: movedToAnotherMachine},
		{name: "in the stored registration of a session that states 100 others and whose entry names another machine", laned: true, madeUp: 100, entry: movedToAnotherMachine},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, _, blind, loaded := newLoadingOutageHolder(t, row.laned)
			registry := holder.deps.registry
			holder.lapse(t, missedRole)
			if row.claim != nil {
				holder.rewrite(t, missedRole, row.claim)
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
			before := epochLeaderClaim(t, registry, missedRole)
			epochs := madeUpRoles(0, row.madeUp)
			if !row.laned {
				epochs[missedRole] = before.HolderEpoch() - row.older
			}
			blind()

			requirePrivateListOutage(t, holder.register(t, holdingProcess, epochs, []string{"notifications.dispatch.issue.PUB.PUB-1"}), "the heartbeat")

			if after := epochLeaderClaim(t, registry, missedRole); after.Revision != before.Revision {
				t.Errorf("%s's claim went from revision %d to %d, want it left as it stands", missedRole, before.Revision, after.Revision)
			}
			if failure, failed := registry.RenewalFailedWithin(missedRole, privIntruder, time.Hour); !failed || !errors.Is(failure.Err, errPrivateProjectsUnknown) {
				t.Errorf("%s has the renewal failure %v (recorded %t), want the outage", missedRole, failure.Err, failed)
			}
			loaded()
			requireSecondProcessRefused(t, holder.privateRig, missedRole)
		})
	}
}

// TestAReadThatNobodyAnswersCostsAnOutageNoKnownRenewal holds a listener that is loading its copies while the
// stream's leader does not answer a read that only finds or renews a role those copies lack. The heartbeat still
// renews the session's entry and each role that the listener knew of before it, also where the other role sorts first.
func TestAReadThatNobodyAnswersCostsAnOutageNoKnownRenewal(t *testing.T) {
	t.Parallel()
	const sortsFirst = "legion-infra-infra-1-tester"
	for _, row := range []struct {
		name, key, states string
		laned             bool
		arrives           bool
		share             time.Duration
		swap              func(*testing.T, *store.Registry, func(bus.KeyValue) bus.KeyValue)
	}{
		{name: "of the session's stored registration", key: privIntruder, laned: true, share: outageReadShare, swap: swapRegistryInterestHandle},
		{name: "of the session's stored registration, which reaches the listener's copy meanwhile", key: privIntruder, states: missedRole, laned: true, arrives: true, share: outageReadShare, swap: swapRegistryInterestHandle},
		{name: "of the claim of a role that only the heartbeat names", key: missedRole, states: missedRole, share: 1, swap: swapRegistryRoleHandle},
		{name: "of the claim of a role that the read of the stored registration found", key: sortsFirst, states: sortsFirst, laned: true, share: 1, swap: swapRegistryRoleHandle},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, other, blind, _ := newLoadingOutageHolder(t, row.laned)
			registry := holder.deps.registry
			if row.states == sortsFirst {
				mustGrantEpochRole(t, other.deps.registry, privIntruder, holdingProcess, sortsFirst)
			}
			var epochs map[string]uint64
			if row.states != "" {
				epochs = map[string]uint64{row.states: epochLeaderClaim(t, registry, row.states).HolderEpoch()}
			}
			stored := func() map[string]uint64 {
				if _, err := holder.deps.sessions.RefreshFromLeader(testwait.Context(t), privIntruder); err != nil {
					t.Fatal(err)
				}
				_, entry, err := holder.deps.sessions.GetRevision(privIntruder)
				if err != nil {
					t.Fatal(err)
				}
				revisions := map[string]uint64{
					"the session's entry":       entry,
					holder.own + "'s claim":     epochLeaderClaim(t, registry, holder.own).Revision,
					holder.unnamed + "'s claim": epochLeaderClaim(t, registry, holder.unnamed).Revision,
				}
				if row.arrives {
					revisions[missedRole+"'s claim"] = epochLeaderClaim(t, registry, missedRole).Revision
				}
				return revisions
			}
			before := stored()
			reads := make(chan context.Context, 8)
			row.swap(t, registry, func(old bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(stalledGapLeaderReadKV{KeyValue: old.Legacy(), leader: old, key: row.key, started: reads}, old.WatchHandle(), old.Streams())
			})
			fake := clocktest.New(time.Unix(0, 0))
			holder.deps.clock = fake
			budget := holder.deps.registrationBudgetOr()
			blind()

			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- holder.register(t, holdingProcess, epochs, nil) }()
			read := testwait.Receive(t, "the read of "+row.key+" at the leader to start", reads)
			if row.arrives {
				if copied, _, err := registry.RefreshAt(testwait.Context(t), privIntruder); err != nil || !slices.Contains(copied.Topics, epochLane(missedRole)) || registry.RoleViewErr() == nil {
					t.Fatalf("UNKNOWN: the copy has %v (%v) and the claims (%v), so the row tests nothing", copied.Topics, err, registry.RoleViewErr())
				}
			}
			fake.Advance(budget / row.share)
			if read.Err() == nil {
				t.Errorf("the read of %s still runs after %s, want it ended by then", row.key, budget/row.share)
				fake.Advance(budget)
			}
			requirePrivateListOutage(t, testwait.Receive(t, "the answer to the heartbeat", answered), "the heartbeat")

			for what, revision := range stored() {
				if revision == before[what] {
					t.Errorf("%s still stands at revision %d, want the heartbeat to renew it", what, revision)
				}
			}
		})
	}
}

func stopKnownRecord(t *testing.T, rig *privateRig, sessionID string, read func(ctx context.Context, n int) error) {
	t.Helper()
	reads := &knownLeaderReads{}
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
	reads.open(t, rig.url)
	reads.arm(sessionID, read, nil)
	rig.rebuildRoutes()
}

func failedKnownRead(context.Context, int) error { return errors.New("known leader read failed") }

func TestAnAgentKeepsItsEntryAndRoleWhileNeitherTheListNorItsRecordCanBeRead(t *testing.T) {
	t.Parallel()
	const another = "ses_outage_another_agent"
	for _, row := range []struct {
		name string
		lose func(*testing.T, outageHolder) (reads <-chan context.Context, fake *clocktest.Fake)
	}{
		{"its record's read fails", func(t *testing.T, holder outageHolder) (<-chan context.Context, *clocktest.Fake) {
			stopKnownRecord(t, holder.privateRig, privIntruder, failedKnownRead)
			return nil, nil
		}},
		{"nobody answers its record's read", func(t *testing.T, holder outageHolder) (<-chan context.Context, *clocktest.Fake) {
			reads, fake := make(chan context.Context, 8), clocktest.New(time.Unix(0, 0))
			stopKnownRecord(t, holder.privateRig, privIntruder, func(ctx context.Context, _ int) error {
				reads <- ctx
				<-ctx.Done()
				return ctx.Err()
			})
			holder.deps.clock = fake
			return reads, fake
		}},
		{"the bucket of the records is gone", func(t *testing.T, holder outageHolder) (<-chan context.Context, *clocktest.Fake) {
			mailAuthorizationKnownStore(t, holder.privateRig, knownStoreGone)
			return nil, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, blind := newOutageHolder(t, true)
			other := newPrivateRigWith(t, privateRigOptions{url: holder.url, noBucket: true})
			other.read(t)
			requireStatus(t, other.call(t, http.MethodPost, other.namedToken(another, "INFRA"), subscribeRoute, consumerRegistration(another, "epoch-1", releaseKeptTopic)), http.StatusOK, "the other agent's registration")
			holder.lapse(t, holder.own)
			entry, err := holder.deps.sessions.Get(privIntruder)
			if err != nil {
				t.Fatal(err)
			}
			entry.UpdatedAt = time.Now().Add(-2 * session.LiveWindow).UnixMilli()
			putRecord(t, holder.harness.client, privIntruder, entry)
			reads, fake := row.lose(t, holder)
			blind()

			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- holder.register(t, holdingProcess, nil, []string{"notifications.dispatch.issue.PUB.PUB-1"})
			}()
			if fake != nil {
				read := testwait.Receive(t, "the read of the agent's record to start", reads)
				share := holder.deps.registrationBudgetOr() / outageReadShare
				fake.Advance(share)
				if read.Err() == nil {
					t.Errorf("the read of the agent's record still runs after %s, want it ended by then", share)
					fake.Advance(holder.deps.registrationBudgetOr())
				}
			}
			requirePrivateListOutage(t, testwait.Receive(t, "the answer to the heartbeat", answered), "the heartbeat")

			renewed, found, err := holder.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			if err != nil || !found || renewed.UpdatedAt <= entry.UpdatedAt {
				t.Errorf("the agent's entry is %+v (found %t, %v), want it renewed after %d", renewed, found, err, entry.UpdatedAt)
			}
			renewed.UpdatedAt = entry.UpdatedAt
			if !reflect.DeepEqual(renewed, entry) {
				t.Errorf("the heartbeat changed the agent's entry from %+v to %+v, want the renewal alone", entry, renewed)
			}
			answer := other.call(t, http.MethodPost, other.namedToken(another, "INFRA"), "/v1/roles/set", string(mustJSON(t, map[string]any{"session_id": another, "role": holder.own, "client_instance_id": "another-process", "soft": true})))
			requireStatus(t, answer, http.StatusConflict, "another agent's claim of "+holder.own)
			if claim := epochLeaderClaim(t, holder.deps.registry, holder.own); !claim.HeldByClaimant(privIntruder, holdingProcess) {
				t.Errorf("%s's claim is %+v after another agent asked for it, want the first agent's", holder.own, claim)
			}
		})
	}
}

func TestARefusedClaimAfterAnOutageNamesNothingOfAPrivateProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		epochs map[string]uint64
		topics []string
		named  string
	}{
		{name: "a role", epochs: map[string]uint64{privRole: 7}, named: privRole},
		{name: "a topic", topics: []string{privTopic}, named: privTopic},
	} {
		for _, unread := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/unread record %t", row.name, unread), func(t *testing.T) {
				t.Parallel()
				rig, blind, see := newPrivateOutageRig(t)
				holder := outageHolder{privateRig: rig, own: "legion-infra-infra-3-architect"}
				rig.makePrivate(t, "PRIV")
				requireStatus(t, holder.register(t, holdingProcess, nil, nil), http.StatusOK, "the registration before the outage")
				mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, holder.own)
				holder.lapse(t, holder.own)
				holder.rewrite(t, holder.own, func(claim *store.RoleClaim) { claim.ClientInstanceID = "another-process" })
				if unread {
					stopKnownRecord(t, rig, privIntruder, failedKnownRead)
				}
				blind()
				requirePrivateListOutage(t, holder.register(t, holdingProcess, row.epochs, row.topics), "the heartbeat")
				see()

				answer := rig.callShared(t, http.MethodPost, "/v1/roles/set", string(mustJSON(t, map[string]any{"session_id": privIntruder, "role": holder.own, "client_instance_id": "a-third-process", "soft": true})))

				requireStatus(t, answer, http.StatusConflict, "a third process's claim of "+holder.own)
				if body := answer.Body.String(); !strings.Contains(body, grantGuardPrefix) || !strings.Contains(body, errPrivateProjectsUnknown.Error()) || strings.Contains(body, privRole) || strings.Contains(body, "issue.PRIV") {
					t.Errorf("the refusal reads %s, want the guard's with the outage's general cause, and no name of PRIV's", body)
				}
				lines := linesIn(rig.harness.logs.String(), "listener could not read which projects are private, which the registration needs; the registration is refused 503", map[string]any{"level": "WARN"})
				if len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), row.named) {
					t.Errorf("the outage logged %v, want one line that names %s", lines, row.named)
				}
			})
		}
	}
}

func movedToAnotherMachine(entry *session.SessionEntry) { entry.MachineID = "another-machine" }

func madeUpRoles(request, count int) map[string]uint64 {
	epochs := make(map[string]uint64, count)
	for i := range count {
		epochs[fmt.Sprintf("a-made-up-role-%03d-%03d", request, i)] = 1
	}
	return epochs
}

// TestAListOutageKeepsFewRecordsOfRolesThatOnlyRequestsName holds the memory that refused registrations can take.
// Each states 100 roles that no claim, no stored registration and no copy of the listener names, and leaves a
// record of 64 of them at most, and of none where the listener can read nothing under the session's id. The
// listener keeps 4,096 of these records, the newest, and they push out no record of a role that a session holds.
func TestAListOutageKeepsFewRecordsOfRolesThatOnlyRequestsName(t *testing.T) {
	t.Parallel()
	const stated, requests = 100, 4096/64 + 2
	for _, row := range []struct {
		name, session      string
		ofOneRequest, kept int
	}{
		{"of a session with nothing stored", "ses_outage_nothing_stored", 64, 4096},
		{"of a session whose entry is renewed, where no claim that a request states can be read", privIntruder, 64, 4096},
		{"of a session whose id is too long to store anything under", "ses_outage_" + strings.Repeat("x", 4096), 0, 0},
		{"of a session whose id is a key of the stored chunks", "=chunk.example", 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, blind := newOutageHolder(t, true)
			registry := holder.deps.registry
			held := map[string]uint64{holder.own: epochLeaderClaim(t, registry, holder.own).HolderEpoch()}
			swapRegistryRoleHandle(t, registry, withNoLeader)
			blind()
			requirePrivateListOutage(t, holder.register(t, holdingProcess, held, nil), "the holder's heartbeat")

			recorded := func(request int) int {
				count := 0
				for role := range madeUpRoles(request, stated) {
					if _, failed := registry.RenewalFailedWithin(role, row.session, time.Hour); failed {
						count++
					}
				}
				return count
			}
			noKeys := []string{"a claim's key holds no space", "a" + strings.Repeat("-", 4096)}
			needsTheList := []string{"notifications.dispatch.issue.PUB.PUB-1"}
			for request := range requests {
				epochs := madeUpRoles(request, stated)
				for _, role := range noKeys {
					epochs[role] = 1
				}
				if row.session == privIntruder {
					epochs[holder.own] = held[holder.own]
				}
				requirePrivateListOutage(t, holder.registerSession(t, row.session, holdingProcess, epochs, needsTheList), "a registration that states made-up roles")
				if got := recorded(request); got != row.ofOneRequest && (request == 0 || request == requests-1) {
					t.Errorf("request %d left a record of %d of the %d roles it made up, want %d", request, got, stated, row.ofOneRequest)
				}
			}

			total := 0
			for request := range requests {
				total += recorded(request)
			}
			if total != row.kept || recorded(0) != 0 {
				t.Errorf("%d requests left %d records, %d of them of the first, want the newest %d", requests, total, recorded(0), row.kept)
			}
			for _, role := range noKeys {
				if _, failed := registry.RenewalFailedWithin(role, row.session, time.Hour); failed {
					t.Errorf("the listener keeps a record of %.40q, which no claim can be stored under", role)
				}
			}
			if _, failed := registry.RenewalFailedWithin(holder.own, privIntruder, time.Hour); !failed {
				t.Errorf("the made-up roles pushed out the record of %s, which its session holds and could not renew", holder.own)
			}
		})
	}
}
