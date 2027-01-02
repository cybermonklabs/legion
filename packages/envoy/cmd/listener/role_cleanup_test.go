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
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/store"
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

type cleanupStep struct {
	call  int32
	then  func()
	over  func() *natsgo.Conn
	after func()
}

func (r *sidesRig) passWith(t *testing.T, register func(), steps ...cleanupStep) (calls int32) {
	t.Helper()
	service := r.deps.sides.service
	inner := service.conn
	reached, resume := make(chan int32), make(chan struct{})
	var made atomic.Int32
	var held atomic.Bool
	service.conn = func() *natsgo.Conn {
		if held.Load() {
			return inner()
		}
		call := made.Add(1)
		for _, step := range steps {
			if step.call != call {
				continue
			}
			held.Store(true)
			select {
			case reached <- call:
				<-resume
			case <-t.Context().Done():
			}
			held.Store(false)
			if step.over != nil {
				return step.over()
			}
		}
		return inner()
	}
	goOn := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(goOn)
	r.passAfter(t, func() {
		register()
		for _, step := range steps {
			testwait.Receive(t, fmt.Sprintf("call %d of the clean-up", step.call), reached)
			if step.then != nil {
				step.then()
			}
			resume <- struct{}{}
			if step.after != nil {
				step.after()
			}
		}
	})
	service.conn = inner
	return made.Load()
}

func (r *sidesRig) requireHolder(t *testing.T, when, role, session, process string) uint64 {
	t.Helper()
	lease := r.lease(t, role)
	if lease.Holder == nil || lease.Holder.Session != session || lease.Holder.ClientInstanceID != process {
		t.Fatalf("%s the lease of %s is %+v (holder %+v), want %s by %s", when, role, lease, lease.Holder, session, process)
	}
	return lease.HolderEpoch
}

func (r *sidesRig) requireFree(t *testing.T, when, role string) {
	t.Helper()
	if lease := r.lease(t, role); lease.Holder != nil {
		t.Fatalf("%s %s by %s holds %s with epoch %d, want nobody", when, lease.Holder.Session, lease.Holder.ClientInstanceID, role, lease.HolderEpoch)
	}
}

func (r *sidesRig) connectOver(t *testing.T, dialer natsgo.CustomDialer) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(r.url, natsgo.SetCustomDialer(dialer), natsgo.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (r *sidesRig) endCallOver(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	testwait.Eventually(t, "the call to go out", func() bool { return conn.Stats().OutMsgs > 0 })
	r.harness.sessionClock.Advance(roleCleanupWait)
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
			return r.claimRole(t, signSidesSession(t, r.broker, r.caller.JKT(), sidesHolder, sidesPerson, "", "INFRA"), path, fields)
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

func (r *sidesRig) readsInterestsOn(t *testing.T, url string, options ...store.OpenOption) {
	t.Helper()
	registry, err := store.Open(t.Context(), bustest.Fixture(testnats.Connect(t, url)),
		append([]store.OpenOption{store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t))}, options...)...)
	if err != nil {
		t.Fatalf("UNKNOWN: open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	registry.GuardRoles(r.deps.sides.serves, r.deps.sides.namesHolder, storeMoves{r.deps.sides})
	r.deps.registry, r.deps.lists.registry, r.deps.delivery.registry, r.relays.registry = registry, registry, registry, registry
	r.rebuildRoutes()
}

func (r *sidesRig) startsBesideADamagedRow(t *testing.T, server *testnats.Server, session string) {
	t.Helper()
	js, err := testnats.Connect(t, server.URL()).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	row, err := rows.Get(session)
	if err != nil {
		t.Fatalf("UNKNOWN: read the interest row of %s: %v", session, err)
	}
	server.FlipStored(t, "KV_"+bus.InterestBucket, row.Value())
	r.readsInterestsOn(t, server.URL(), store.WithInterestScanIdleTimeout(time.Second))
}

func (r *sidesRig) renewsThoughRefused(t *testing.T, token string, topics ...string) {
	t.Helper()
	renewedAt := func() int64 {
		t.Helper()
		entry, _, err := r.deps.sessions.ReadEntry(testwait.Context(t), sidesHolder)
		if err != nil {
			t.Fatal(err)
		}
		return entry.UpdatedAt
	}
	before := renewedAt()
	r.harness.sessionClock.Advance(time.Second)
	requireStatus(t, r.claimRole(t, token, cleanupRegister, registrationOf(sidesHolder, topics...)), http.StatusServiceUnavailable, "the registration")
	if renewedAt() <= before {
		t.Fatal("UNKNOWN: the refused registration did not renew the session, so nothing kept the role with it")
	}
}

func TestASessionThatADamagedRowRefusesAndRenewsGivesItsPrivateRoleBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		before, after []string
		stays         bool
	}{
		{"its project becomes private", []string{"INFRA"}, []string{"INFRA"}, false},
		{"its token loses the private project", []string{"INFRA", "PRIV"}, []string{"INFRA"}, false},
		{"its token keeps the private project", []string{"INFRA", "PRIV"}, []string{"INFRA", "PRIV"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			server, url := testnats.Start(t)
			rig.readsInterestsOn(t, url)
			rig.cleansUp(t)
			first := rig.register(t, sidesHolder, "epoch-1", row.before...)
			private, public := rig.takes(t, first, sidesHolder, sidesPrivate), rig.takes(t, first, sidesHolder, sidesRole)
			rig.makePrivate(t, "PRIV")
			owner := rig.register(t, sidesOther, "epoch-1", "PRIV")
			token := signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, "", row.after...)
			rig.startsBesideADamagedRow(t, server, sidesHolder)

			registers := func() { rig.renewsThoughRefused(t, token) }
			if row.stays {
				registers()
				if noted := rig.noted(); len(noted) != 0 {
					t.Errorf("a registration whose token names every private project asks for a clean-up of %v", noted)
				}
				rig.requireLease(t, "after the refused registration", sidesPrivate, sidesHolder, private)
			} else {
				rig.passAfter(t, registers)
				rig.requireGivenBack(t, "after the refused registration", sidesPrivate, owner)
			}
			rig.requireLease(t, "after the refused registration", sidesRole, sidesHolder, public)
		})
	}
}

func TestARegistrationWithUnknownRightsLeavesItsSessionThePrivateRoleUntilTheNextOne(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	rig.cleansUp(t)
	held := rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA", "PRIV"), sidesHolder, sidesPrivate)
	other := rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, other, sidesOther, sidesSecret)
	rig.makePrivate(t, "PRIV")
	entries, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := entries.Purge(sidesHolder); err != nil {
		t.Fatal(err)
	}
	open := rig.deps.known
	mailAuthorizationKnownStore(t, rig.privateRig, knownStoreNotOpen)
	body, err := json.Marshal(registrationOf(sidesHolder))
	if err != nil {
		t.Fatal(err)
	}

	rig.passAfter(t, func() {
		requireStatus(t, rig.callShared(t, http.MethodPost, cleanupRegister, string(body)), http.StatusOK, "the registration without a token while its known record cannot be read")
		rig.heartbeat(t, other, sidesOther, "epoch-1")
	})
	if entry := leaderEntry(t, rig.privateRig, sidesHolder); entry.ScopeRecorded() {
		t.Fatalf("UNKNOWN: the registration recorded what its session may hold: %v", entry.Projects)
	}
	rig.requireLease(t, "after the registration with unknown rights", sidesPrivate, sidesHolder, held)
	rig.requireFree(t, "after the registration beside it, whose token names other projects,", sidesSecret)

	rig.deps.known = open
	rig.rebuildRoutes()
	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, func() {
		rig.heartbeat(t, signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, "", "INFRA"), sidesHolder, "epoch-1")
	})
	rig.requireFree(t, "after the session's next registration, whose token names other projects,", sidesPrivate)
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

func newPrivatelyHeldRig(t *testing.T) (rig *sidesRig, older, newer string, held uint64) {
	t.Helper()
	rig = onlyService(t)
	rig.cleansUp(t)
	older = rig.register(t, sidesHolder, "epoch-1", "INFRA")
	held = rig.takes(t, older, sidesHolder, sidesPrivate)
	rig.makePrivate(t, "PRIV")
	return rig, older, signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, "", "INFRA", "PRIV"), held
}

func TestANewerRegistrationThatNamesTheProjectBeforeTheReleaseKeepsTheRole(t *testing.T) {
	t.Parallel()
	rig, older, newer, held := newPrivatelyHeldRig(t)
	rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, cleanupStep{call: 2, then: func() {
		rig.heartbeat(t, newer, sidesHolder, "epoch-1")
	}})
	rig.requireLease(t, "after the clean-up", sidesPrivate, sidesHolder, held)
}

func TestASessionWhoseNewerRegistrationCrossedTheReleaseClaimsItsRoleAgainAtItsHeartbeat(t *testing.T) {
	t.Parallel()
	rig, older, newer, held := newPrivatelyHeldRig(t)
	rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, cleanupStep{call: 3, then: func() {
		rig.heartbeat(t, newer, sidesHolder, "epoch-1")
	}})
	rig.requireFree(t, "after the release", sidesPrivate)

	requireStatus(t, rig.call(t, http.MethodGet, newer, "/v1/roles/"+sidesPrivate, ""), http.StatusNotFound, "the session's lookup of the role that it lost")
	answer := rig.claimRole(t, newer, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesPrivate, "client_instance_id": "epoch-1", "soft": true})
	requireStatus(t, answer, http.StatusOK, "the soft claim after that lookup")
	var again roleSetResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.HolderEpoch <= held {
		t.Errorf("the claim is answered with epoch %d, want a later one than %d", again.HolderEpoch, held)
	}
	rig.requireLease(t, "after the claim", sidesPrivate, sidesHolder, again.HolderEpoch)
}

func TestANewerProcessThatClaimsTheRoleJustBeforeItsReleaseKeepsIt(t *testing.T) {
	t.Parallel()
	rig, older, newer, _ := newPrivatelyHeldRig(t)
	taken := uint64(0)
	rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, cleanupStep{call: 3, then: func() {
		rig.heartbeat(t, newer, sidesHolder, "epoch-2")
		answer := rig.claimRole(t, newer, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesPrivate, "client_instance_id": "epoch-2"})
		requireStatus(t, answer, http.StatusOK, "the claim of the newer process")
		taken = rig.requireHolder(t, "UNKNOWN: after that claim", sidesPrivate, sidesHolder, "epoch-2")
	}})
	if epoch := rig.requireHolder(t, "after the clean-up", sidesPrivate, sidesHolder, "epoch-2"); epoch != taken {
		t.Errorf("the newer process holds epoch %d, want the %d that its claim got", epoch, taken)
	}
	if strings.Contains(rig.harness.logs.String(), cleanupReleased) {
		t.Error("the log tells of a released role, and the newer process holds it")
	}
}

func TestASessionThatTakesARoleIsJudgedAgainAtItsNextRegistration(t *testing.T) {
	t.Parallel()
	const later = "PRIV.reviewer"
	for _, row := range []struct {
		name  string
		takes func(rig *sidesRig, t *testing.T, older, newer string)
	}{
		{"past this listener, once a registration named the project", func(rig *sidesRig, t *testing.T, older, newer string) {
			rig.passAfter(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") })
			rig.heartbeat(t, newer, sidesHolder, "epoch-1")
			rig.claimsDirectly(t, sidesHolder, later)
		}},
		{"with a token that names the project", func(rig *sidesRig, t *testing.T, older, newer string) {
			rig.passAfter(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") })
			rig.takes(t, newer, sidesHolder, later)
		}},
		{"while the clean-up judges it", func(rig *sidesRig, t *testing.T, older, newer string) {
			rig.takes(t, newer, sidesHolder, sidesPrivate)
			rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, cleanupStep{call: 2, then: func() {
				requireStatus(t, rig.release(t, newer, sidesHolder, "epoch-1", sidesPrivate), http.StatusOK, "the session's own release")
				rig.takes(t, newer, sidesHolder, later)
			}})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			rig.cleansUp(t)
			older, newer := rig.register(t, sidesHolder, "epoch-1", "INFRA"), signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, "", "PRIV")
			rig.makePrivate(t, "PRIV")
			row.takes(rig, t, older, newer)
			rig.requireHolder(t, "UNKNOWN: before the next registration", later, sidesHolder, "epoch-1")

			rig.endPause(t, roleCleanupPause)
			rig.passAfter(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") })
			rig.requireFree(t, "after the next registration", later)
		})
	}
}

func TestACleanUpThatGetsNoAnswerAsksNothingMoreAndTheNextRegistrationEndsIt(t *testing.T) {
	t.Parallel()
	const second = "PRIV.reviewer"
	rig := onlyService(t)
	rig.cleansUp(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesPrivate)
	rig.takes(t, token, sidesHolder, second)
	rig.makePrivate(t, "PRIV")
	isDeaf := &atomic.Bool{}
	deaf := rig.connectOver(t, deafDialer{isDeaf})
	isDeaf.Store(true)

	registers := func() { rig.heartbeat(t, token, sidesHolder, "epoch-1") }
	if calls := rig.passWith(t, registers, cleanupStep{call: 2, over: func() *natsgo.Conn { return deaf }, after: func() { rig.endCallOver(t, deaf) }}); calls != 2 {
		t.Errorf("the clean-up made %d calls, want the list and the one that got no answer", calls)
	}
	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, registers)
	rig.requireFree(t, "after the next registration", sidesPrivate)
	rig.requireFree(t, "after the next registration", second)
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
	owner := signSidesSession(t, rig.broker, rig.caller.JKT(), sidesOther, sidesPerson, "", "PRIV")

	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, func() { rig.register(t, sidesHolder, "epoch-1", "INFRA") })
	rig.requireLease(t, "after the registration with the shorter list", sidesRole, sidesHolder, kept)
	requireStatus(t, rig.claimRole(t, owner, cleanupRegister, registrationOf(sidesOther)), http.StatusOK, "the registration of the project's own session")
	rig.requireGivenBack(t, "after the registration with the shorter list", sidesPrivate, owner)
}

func TestAnEdgeSessionThatARepositoryOutageRefusesAndRenewsGivesItsRoleBack(t *testing.T) {
	t.Parallel()
	rig := newEdgeSidesRig(t, onListener(sidesSmall), onService(), "INFRA", "PRIV")
	rig.cleansUp(t)
	var wider, owner string
	rig.passAfter(t, func() { wider = rig.register(t, sidesHolder, "epoch-1", "INFRA", "PRIV") })
	rig.takes(t, wider, sidesHolder, sidesPrivate)
	kept := rig.takes(t, wider, sidesHolder, sidesRole)
	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, func() { owner = rig.register(t, sidesOther, "epoch-1", "PRIV") })
	rig.endPause(t, roleCleanupPause)
	rig.repositories.failWith(http.StatusServiceUnavailable)

	rig.passAfter(t, func() {
		rig.renewsThoughRefused(t, signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, "", "INFRA"), "notifications.github.acme.pub.>")
	})
	rig.requireGivenBack(t, "after the refused registration", sidesPrivate, owner)
	rig.requireLease(t, "after the refused registration", sidesRole, sidesHolder, kept)
}

func TestAnEdgeListenerLeavesARoleThatItsSessionTookThroughAnotherListener(t *testing.T) {
	t.Parallel()
	rig := newEdgeSidesRig(t, onListener(sidesSmall), onService(), "INFRA", "PRIV")
	rig.cleansUp(t)
	token := signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, "", "INFRA")
	registers := func() { rig.heartbeat(t, token, sidesHolder, "epoch-1") }
	held := uint64(0)
	rig.passWith(t, registers, cleanupStep{call: 1, then: func() {
		moved, _, err := rig.deps.sessions.ReadEntry(testwait.Context(t), sidesHolder)
		if err != nil {
			t.Fatal(err)
		}
		moved.MachineID = "other-machine"
		if err := rig.deps.sessions.Put(sidesHolder, moved); err != nil {
			t.Fatal(err)
		}
		held = rig.claimsDirectly(t, sidesHolder, sidesPrivate)
	}})
	if epoch := rig.requireHolder(t, "after the clean-up at the listener that the session left", sidesPrivate, sidesHolder, "epoch-1"); epoch != held {
		t.Fatalf("after the clean-up at the listener that the session left the session holds the role with epoch %d, want the %d of its claim", epoch, held)
	}

	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, registers)
	rig.requireFree(t, "once the session is back at the edge listener", sidesPrivate)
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
