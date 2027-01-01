//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	cleanupTopic    = "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	cleanupRegister = "/v1/interests/subscribe"
	cleanupReleased = "released a role claim of a private project the session's token does not name"
)

func (r *sidesRig) cleansUp(t *testing.T) {
	t.Helper()
	r.deps.roleCleanup = newRoleCleanup(r.deps, r.harness.config.logger)
	ctx, stop := context.WithCancel(context.Background())
	done := r.deps.roleCleanup.start(ctx)
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the clean-up to end", done)
	})
}

func (r *sidesRig) passAfter(t *testing.T, register func()) {
	t.Helper()
	passes := &r.deps.roleCleanup.passes
	before := passes.Load()
	register()
	testwait.Eventually(t, "the clean-up that the registration asks for", func() bool { return passes.Load() > before })
}

func (r *sidesRig) endPause(t *testing.T, by time.Duration) {
	t.Helper()
	still := r.harness.sessionClock
	still.AwaitArmedAt(t, "the pause after a clean-up", still.Now().Add(roleCleanupPause))
	still.Advance(by)
}

func (r *sidesRig) noted() []string {
	r.deps.roleCleanup.mu.Lock()
	defer r.deps.roleCleanup.mu.Unlock()
	return slices.Sorted(maps.Keys(r.deps.roleCleanup.noted))
}

func (r *sidesRig) requireLease(t *testing.T, when, role, session string, epoch uint64) {
	t.Helper()
	if lease := r.lease(t, role); lease.Holder == nil || lease.Holder.Session != session || lease.HolderEpoch != epoch {
		t.Errorf("%s the lease of %s is %+v (holder %+v), want %s with epoch %d", when, role, lease, lease.Holder, session, epoch)
	}
}

func (r *sidesRig) requireGivenBack(t *testing.T, when, role, owner string) {
	t.Helper()
	if lease := r.lease(t, role); lease.Holder != nil {
		t.Errorf("%s %s still holds %s with epoch %d", when, lease.Holder.Session, role, lease.HolderEpoch)
	}
	requireStatus(t, r.claimRole(t, owner, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": role, "soft": true}),
		http.StatusOK, when+" the next claim, a soft one of the project's own session")
}

func registrationOf(session string, topics ...string) map[string]any {
	return map[string]any{
		"session_id": session, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": append([]string{}, topics...),
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}
}

func TestARegistrationGivesARoleOfTheServiceBackWhosePrivateProjectItsTokenDoesNotName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		call func(r *sidesRig, t *testing.T, path string, fields map[string]any) *httptest.ResponseRecorder
	}{
		{"a token of another project", func(r *sidesRig, t *testing.T, path string, fields map[string]any) *httptest.ResponseRecorder {
			return r.claimRole(t, r.signedIn(t, sidesHolder, "INFRA"), path, fields)
		}},
		{"the shared token", func(r *sidesRig, t *testing.T, path string, fields map[string]any) *httptest.ResponseRecorder {
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			return r.callShared(t, http.MethodPost, path, string(body))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			rig.cleansUp(t)
			requireStatus(t, row.call(rig, t, cleanupRegister, registrationOf(sidesHolder)), http.StatusOK, "the first registration")
			requireStatus(t, row.call(rig, t, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesPrivate, "client_instance_id": "epoch-1"}), http.StatusOK, "the claim while the project is public")
			rig.makePrivate(t, "PRIV")
			owner := rig.register(t, sidesOther, "epoch-1", "PRIV")

			rig.passAfter(t, func() {
				requireStatus(t, row.call(rig, t, cleanupRegister, registrationOf(sidesHolder)), http.StatusOK, "the registration once the project is private")
			})
			rig.requireGivenBack(t, "after that registration", sidesPrivate, owner)
			if lines := strings.Count(rig.harness.logs.String(), cleanupReleased); lines != 1 {
				t.Errorf("the log tells of %d released roles, want one", lines)
			}
		})
	}
}

func TestARegistrationThatIsRefusedForItsTopicsGivesSuchARoleOfTheServiceBackToo(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	rig.cleansUp(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesPrivate)
	rig.makePrivate(t, "PRIV")
	owner := rig.register(t, sidesOther, "epoch-1", "PRIV")

	rig.passAfter(t, func() {
		refused := rig.claimRole(t, token, cleanupRegister, registrationOf(sidesHolder, cleanupTopic))
		requireStatus(t, refused, http.StatusForbidden, "a registration with a topic of the private project")
	})
	rig.requireGivenBack(t, "after the refused registration", sidesPrivate, owner)
}

func TestARoleThatCannotBeGivenBackNowWaitsForItsSessionsNextRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		before, during, after roles.Group
		silent                bool
		topics                []string
		status                int
	}{
		{"its group leaves the service and comes back", onService(), movingFrom(roles.GroupService), onService(), false, nil, http.StatusOK},
		{"its group leaves the listener and comes back", onListener(), movingFrom(roles.GroupListener), onListener(), false, nil, http.StatusOK},
		{"the service gives no answer", onService(), onService(), onService(), true, nil, http.StatusOK},
		{"its group moves, and the registration is refused for its topics", onService(), movingFrom(roles.GroupService), onService(), false, []string{cleanupTopic}, http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			small := onListener(sidesSmall)
			rig := newSidesRig(t, small, row.before)
			rig.cleansUp(t)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			held := rig.takes(t, token, sidesHolder, sidesPrivate)
			rig.makePrivate(t, "PRIV")
			owner := rig.register(t, sidesOther, "epoch-1", "PRIV")
			if row.during.Side != row.before.Side {
				rig.serveAtOnce(t, small, row.during)
			}
			var silent atomic.Bool
			var calls atomic.Int32
			service := rig.deps.sides.service
			inner := service.conn
			service.conn = func() *natsgo.Conn {
				if calls.Add(1) > 1 && silent.Load() {
					return nil
				}
				return inner()
			}
			silent.Store(row.silent)

			registers := func() {
				requireStatus(t, rig.claimRole(t, token, cleanupRegister, registrationOf(sidesHolder, row.topics...)), row.status, "the registration")
			}
			at := rig.streams(t)
			rig.passAfter(t, registers)
			if now := rig.streams(t); now.claims != at.claims || now.leases != at.leases {
				t.Errorf("the registration moved the claims and the leases from %+v to %+v, want neither written", at, now)
			}
			if row.silent && calls.Load() < 2 {
				t.Fatal("UNKNOWN: the clean-up asked the service for nothing but its list, so no answer was missing")
			}
			silent.Store(false)

			if row.after.Side != row.during.Side {
				rig.serveAtOnce(t, small, row.after)
			}
			if row.after.Side == roles.GroupListener {
				if claim := rig.claimAtListener(t, sidesPrivate); claim.HolderSessionID != sidesHolder {
					t.Fatalf("UNKNOWN: before the next registration the claim is %+v, want one of %s", claim, sidesHolder)
				}
				registers()
				if claim := rig.claimAtListener(t, sidesPrivate); claim.HolderSessionID != "" {
					t.Errorf("after the next registration the claim is %+v, want none", claim)
				}
				return
			}
			rig.requireLease(t, "UNKNOWN: before the next registration", sidesPrivate, sidesHolder, held)
			rig.endPause(t, roleCleanupPause)
			rig.passAfter(t, registers)
			rig.requireGivenBack(t, "after the next registration", sidesPrivate, owner)
		})
	}
}

func TestANewerRegistrationThatNamesTheProjectKeepsTheRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// at is the call to the service before which the newer registration comes: 1 lists the held roles, 2 reads
		// the lease and 3 releases it.
		at       int32
		released bool
		underWay bool
		lost     bool
		projects []string
	}{
		{"it comes before the listener looks at the session again", 1, false, false, false, []string{"INFRA", "PRIV"}},
		{"it comes between that look and the release", 3, true, false, false, []string{"INFRA", "PRIV"}},
		{"it comes between the two with a token of that project alone", 3, true, false, false, []string{"PRIV"}},
		{"it comes between the two, and the answer of the release is lost", 3, true, false, true, []string{"INFRA", "PRIV"}},
		{"it is stored between the two and answered after the release", 3, true, true, false, []string{"INFRA", "PRIV"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			rig.cleansUp(t)
			older := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			held := rig.takes(t, older, sidesHolder, sidesPrivate)
			rig.makePrivate(t, "PRIV")
			newer := rig.signedIn(t, sidesHolder, row.projects...)

			reached, resume := make(chan struct{}), make(chan struct{})
			goOn := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(goOn)
			isDeaf := &atomic.Bool{}
			deaf, err := natsgo.Connect(rig.url, natsgo.SetCustomDialer(deafDialer{isDeaf}), natsgo.NoReconnect())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(deaf.Close)
			isDeaf.Store(true)
			var calls atomic.Int32
			service := rig.deps.sides.service
			inner := service.conn
			service.conn = func() *natsgo.Conn {
				if calls.Add(1) != row.at {
					return inner()
				}
				close(reached)
				<-resume
				if row.lost {
					return deaf
				}
				return inner()
			}
			answered, answer := make(chan *httptest.ResponseRecorder, 1), func() {}
			rig.passAfter(t, func() {
				rig.heartbeat(t, older, sidesHolder, "epoch-1")
				testwait.Receive(t, fmt.Sprintf("call %d of the clean-up", row.at), reached)
				if row.underWay {
					answer = rig.storesAndWaits(t, newer, answered)
				} else {
					rig.heartbeat(t, newer, sidesHolder, "epoch-1")
					if again := rig.takes(t, newer, sidesHolder, sidesPrivate); again != held {
						t.Errorf("UNKNOWN: the newer registration's claim got epoch %d, want the session's own %d", again, held)
					}
				}
				goOn()
				if row.lost {
					testwait.Eventually(t, "the service to release the role", func() bool { return rig.lease(t, sidesPrivate).Holder == nil })
					rig.harness.sessionClock.Advance(roleCleanupWait)
				}
			})

			lease := rig.lease(t, sidesPrivate)
			if lease.Holder == nil || lease.Holder.Session != sidesHolder || lease.Holder.ClientInstanceID != "epoch-1" {
				t.Fatalf("the lease is %+v (holder %+v), want %s, whose newer registration names the project", lease, lease.Holder, sidesHolder)
			}
			if released := lease.HolderEpoch != held; released != row.released {
				t.Errorf("the session holds epoch %d after %d: released in between %t, want %t", lease.HolderEpoch, held, released, row.released)
			}

			next := rig.register(t, sidesOther, "epoch-1", row.projects...)
			succeeds := func() *httptest.ResponseRecorder {
				return rig.claimRole(t, next, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesPrivate, "soft": true, "previous_session_id": sidesHolder})
			}
			if row.underWay {
				requireStatus(t, succeeds(), http.StatusConflict, "the same person's next session, while nobody can say who is behind the holder")
				answer()
				requireStatus(t, testwait.Receive(t, "the newer registration's answer", answered), http.StatusOK, "the newer registration")
				if again := rig.takes(t, newer, sidesHolder, sidesPrivate); again != lease.HolderEpoch {
					t.Errorf("the session's own claim got epoch %d, want the %d that it holds", again, lease.HolderEpoch)
				}
			}
			requireStatus(t, succeeds(), http.StatusOK, "the same person's next session")
		})
	}
}

func (r *sidesRig) storesAndWaits(t *testing.T, token string, answered chan<- *httptest.ResponseRecorder) (answer func()) {
	t.Helper()
	body, err := json.Marshal(registrationOf(sidesHolder))
	if err != nil {
		t.Fatal(err)
	}
	stored, resume := make(chan struct{}), make(chan struct{})
	r.deps.afterRegistrationUnlock = func(sessionID string) {
		if sessionID == sidesHolder {
			close(stored)
			<-resume
		}
	}
	answer = sync.OnceFunc(func() { close(resume) })
	t.Cleanup(answer)
	request := brokerTokenRequest(t, r.caller, http.MethodPost, cleanupRegister, token, string(body))
	go func() {
		recorder := httptest.NewRecorder()
		r.handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	testwait.Receive(t, "the newer registration to store its entry", stored)
	return answer
}

func TestARegistrationLeavesEachRoleThatItsSessionMayHold(t *testing.T) {
	t.Parallel()
	const own, open = "PRIV.reviewer", "OPEN.reviewer"
	rig := onlyService(t)
	rig.cleansUp(t)
	outsider, owner := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "PRIV")
	rig.takes(t, outsider, sidesHolder, sidesPrivate)
	named, public := rig.takes(t, outsider, sidesHolder, sidesRole), rig.takes(t, outsider, sidesHolder, open)
	private := rig.takes(t, owner, sidesOther, own)
	stays := func(when string) {
		t.Helper()
		rig.requireLease(t, when, sidesRole, sidesHolder, named)
		rig.requireLease(t, when, open, sidesHolder, public)
		rig.requireLease(t, when, own, sidesOther, private)
	}
	rig.makePrivate(t, "PRIV")
	rig.makePrivate(t, "SECRET")

	rig.passAfter(t, func() { rig.heartbeat(t, outsider, sidesHolder, "epoch-1") })
	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, func() { rig.heartbeat(t, owner, sidesOther, "epoch-1") })
	if lease := rig.lease(t, sidesPrivate); lease.Holder != nil {
		t.Errorf("UNKNOWN: %s still holds the role that it may not hold", lease.Holder.Session)
	}
	stays("after the clean-up")

	heartbeats := func() {
		rig.heartbeat(t, outsider, sidesHolder, "epoch-1")
		rig.heartbeat(t, owner, sidesOther, "epoch-1")
	}
	heartbeats()
	if noted := rig.noted(); len(noted) != 0 {
		t.Errorf("right after a clean-up that left nothing to give back, a heartbeat asks for another one of %v", noted)
	}
	rig.endPause(t, roleCleanServes)
	rig.passAfter(t, heartbeats)
	stays("after the next clean-up")
}

func newEdgeSidesRig(t *testing.T, small, rest roles.Group, projects ...string) *sidesRig {
	t.Helper()
	hub, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	edge := newEdgeRigServingOn(t, projects, newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax, nil))
	onStillClock(edge.deps, edge.harness.sessionClock)
	edge.deps.known = openKnownSessionsOn(t, edge.harness.client.Conn, time.Now)
	rig := &sidesRig{serviceLogs: &logtest.Buffer{}, privateRig: &privateRig{
		edgeRig: edge, met: edge.met, issuer: newClusterIssuer(t), brokers: listenerBrokerTokens(t, edge.broker),
	}}
	rig.admin = testnats.Connect(t, url)
	rolestoretest.ProvisionMissing(t, &testnats.Cluster{Servers: []*testnats.Server{hub}}, rig.admin)
	rolestoretest.Private(t, rig.admin)
	rolestoretest.Serve(t, rig.admin, small, rest)
	rig.startService(t)
	rig.followSides(t)
	rig.handler = apiAuth(listenerAPIAuth{brokers: rig.brokers, edgeProjects: projects, logger: rig.harness.config.logger}, rig.mux)
	return rig
}

func TestAnEdgeListenerGivesARoleOfTheServiceBackWhoseProjectTheTokenDoesNotList(t *testing.T) {
	t.Parallel()
	rig := newEdgeSidesRig(t, onListener(sidesSmall), onService(), "INFRA", "PRIV")
	rig.cleansUp(t)
	var wider string
	rig.passAfter(t, func() { wider = rig.register(t, sidesHolder, "epoch-1", "INFRA", "PRIV") })
	rig.takes(t, wider, sidesHolder, sidesPrivate)
	kept := rig.takes(t, wider, sidesHolder, sidesRole)
	owner := rig.signedIn(t, sidesOther, "PRIV")

	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, func() { rig.register(t, sidesHolder, "epoch-1", "INFRA") })
	rig.requireLease(t, "after the registration with the shorter list", sidesRole, sidesHolder, kept)
	requireStatus(t, rig.claimRole(t, owner, cleanupRegister, registrationOf(sidesOther)), http.StatusOK, "the registration of the project's own session")
	rig.requireGivenBack(t, "after the registration with the shorter list", sidesPrivate, owner)
}

func (h *sidesHub) holder(t *testing.T, role string) string {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	key, err := rolelease.NewRole(name.Project, name.Role)
	if err != nil {
		t.Fatal(err)
	}
	js, err := h.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := js.GetLastMsg("KV_"+bus.RoleLeasesBucket, "$KV."+bus.RoleLeasesBucket+"."+key.Key())
	if err != nil {
		t.Fatalf("read the lease of %s: %v\n%s", role, err, h.logs)
	}
	lease, err := rolelease.DecodeLease(key, stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Holder == nil {
		return ""
	}
	return lease.Holder.Session
}

func TestAListenerProcessGivesARoleOfTheServiceBackOnceItsProjectTurnsPrivate(t *testing.T) {
	t.Parallel()
	const entry, machine = "listener/sides-cleanup/*", "sides-cleanup"
	hub := startSidesHub(t, onListener(sidesSmall), onService(), entry)
	hub.serveRoles(t)
	listener := hub.listener(t, entry, machine)
	listener.waitHealthy(t)
	outsider, public := claimRoleThrough(t, listener, sidesPrivate), claimRoleThrough(t, listener, sidesRole)
	if held := hub.holder(t, sidesPrivate); held != outsider {
		t.Fatalf("UNKNOWN: %q holds %s before its project turns private, want %s", held, sidesPrivate, outsider)
	}
	rolestoretest.Private(t, hub.admin, "PRIV")
	testwait.Eventually(t, "the listener to give the role back after a registration of its holder", func() bool {
		registerAsTheClientDoes(t, listener.port, holderRegistration(outsider))
		registerAsTheClientDoes(t, listener.port, holderRegistration(public))
		return hub.holder(t, sidesPrivate) == ""
	})
	if held := hub.holder(t, sidesRole); held != public {
		t.Errorf("%q holds %s, a role of a public project, want %s", held, sidesRole, public)
	}
}
