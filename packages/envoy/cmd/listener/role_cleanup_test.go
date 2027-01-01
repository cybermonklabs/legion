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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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

func (r *sidesRig) watched() int { return len(r.deps.roleCleanup.watched()) }

func (r *sidesRig) storedAuthority(entry session.SessionEntry) native.RoleRequestAuthority {
	caller := r.deps.storedCaller(context.Background(), entry)
	return r.deps.sides.service.authority(&caller)
}

// nextPass waits for the pass that the watch over released roles asks for. Without such a role there is none.
func (r *sidesRig) nextPass(t *testing.T) {
	t.Helper()
	if r.watched() > 0 {
		r.passAfter(t, func() { r.endPause(t, roleCleanupPause) })
	}
}

func (r *sidesRig) watchEnds(t *testing.T) {
	t.Helper()
	for range 5 {
		if r.watched() == 0 {
			return
		}
		r.nextPass(t)
	}
	t.Errorf("the clean-up still looks at %d roles after five passes", r.watched())
}

// cleanupStep is what happens at one call of a clean-up to the service. For one role, call 1 lists the held roles,
// 2 reads the lease and 3 releases it; for the claim back 4 and 5 read the lease, and 6 claims it.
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

// endCallOver lets the time of a clean-up's call run out once the call is on conn.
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
			deaf := rig.connectOver(t, deafDialer{isDeaf})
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

func newPrivatelyHeldRig(t *testing.T) (rig *sidesRig, older, newer string, held uint64) {
	t.Helper()
	rig = onlyService(t)
	rig.cleansUp(t)
	older = rig.register(t, sidesHolder, "epoch-1", "INFRA")
	held = rig.takes(t, older, sidesHolder, sidesPrivate)
	rig.makePrivate(t, "PRIV")
	return rig, older, rig.signedIn(t, sidesHolder, "INFRA", "PRIV"), held
}

func serviceAway() *natsgo.Conn { return nil }

func TestARoleReleasedUnderANewerRegistrationIsClaimedBackOnceTheServiceAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		call int32
	}{{"the look at the lease fails", 4}, {"the claim's own look fails", 5}, {"the claim fails", 6}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, older, newer, held := newPrivatelyHeldRig(t)
			rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") },
				cleanupStep{call: 3, then: func() {
					rig.heartbeat(t, newer, sidesHolder, "epoch-1")
					rig.takes(t, newer, sidesHolder, sidesPrivate)
				}},
				cleanupStep{call: row.call, over: serviceAway})
			rig.requireFree(t, "UNKNOWN: after the claim back that failed", sidesPrivate)
			for _, named := range [][]string{{sidesPrivate}, nil} {
				requireStatus(t, rig.release(t, newer, sidesHolder, "epoch-0", named...), http.StatusOK, "a release by an older process of the session, which never held the role")
			}

			rig.nextPass(t)
			again := rig.requireHolder(t, "once the service answers again", sidesPrivate, sidesHolder, "epoch-1")
			if again == held {
				t.Errorf("UNKNOWN: the session still holds epoch %d, so nothing released the role", held)
			}
			rig.watchEnds(t)
			rig.requireLease(t, "after the last look", sidesPrivate, sidesHolder, again)
		})
	}
}

func TestAReleaseThatLandsLateLeavesTheRoleWithTheNewerRegistration(t *testing.T) {
	t.Parallel()
	rig, older, newer, held := newPrivatelyHeldRig(t)
	late := &lateWrites{}
	conn := rig.connectOver(t, late)
	late.mu.Lock()
	late.holds = true
	late.mu.Unlock()
	rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, cleanupStep{
		call: 3,
		then: func() {
			rig.heartbeat(t, newer, sidesHolder, "epoch-1")
			rig.takes(t, newer, sidesHolder, sidesPrivate)
		},
		over:  func() *natsgo.Conn { return conn },
		after: func() { rig.endCallOver(t, conn) },
	})
	rig.nextPass(t)
	rig.nextPass(t)
	rig.requireLease(t, "UNKNOWN: before the release lands", sidesPrivate, sidesHolder, held)

	late.letGo()
	testwait.Eventually(t, "the late release to land", func() bool { return rig.lease(t, sidesPrivate).Holder == nil })
	rig.nextPass(t)
	again := rig.requireHolder(t, "after the late release", sidesPrivate, sidesHolder, "epoch-1")
	rig.watchEnds(t)
	rig.requireLease(t, "after the last look", sidesPrivate, sidesHolder, again)
}

func TestANewerProcessThatTakesTheRoleInBetweenKeepsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		call int32
	}{{"before the look at the lease", 4}, {"before the claim's own look", 5}, {"before the claim", 6}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, older, newer, _ := newPrivatelyHeldRig(t)
			var taken roleSetResponse
			rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") },
				cleanupStep{call: 3, then: func() { rig.heartbeat(t, newer, sidesHolder, "epoch-1") }},
				cleanupStep{call: row.call, then: func() {
					rig.heartbeat(t, newer, sidesHolder, "epoch-2")
					answer := rig.claimRole(t, newer, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesPrivate, "client_instance_id": "epoch-2"})
					requireStatus(t, answer, http.StatusOK, "the claim of the newer process")
					if err := json.Unmarshal(answer.Body.Bytes(), &taken); err != nil {
						t.Fatal(err)
					}
				}})
			keeps := func(when string) {
				t.Helper()
				if epoch := rig.requireHolder(t, when, sidesPrivate, sidesHolder, "epoch-2"); epoch != taken.HolderEpoch {
					t.Errorf("%s the newer process holds epoch %d, want the %d that its claim got", when, epoch, taken.HolderEpoch)
				}
			}
			keeps("after the clean-up")
			rig.watchEnds(t)
			keeps("after the last look")
		})
	}
}

func TestANewerProcessThatClaimsTheRoleJustBeforeItsReleaseKeepsIt(t *testing.T) {
	t.Parallel()
	rig, older, newer, _ := newPrivatelyHeldRig(t)
	taken := uint64(0)
	rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, cleanupStep{call: 2, then: func() {
		rig.heartbeat(t, newer, sidesHolder, "epoch-2")
		answer := rig.claimRole(t, newer, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesPrivate, "client_instance_id": "epoch-2"})
		requireStatus(t, answer, http.StatusOK, "the claim of the newer process")
		taken = rig.requireHolder(t, "UNKNOWN: after that claim", sidesPrivate, sidesHolder, "epoch-2")
	}})
	if epoch := rig.requireHolder(t, "after the clean-up", sidesPrivate, sidesHolder, "epoch-2"); epoch != taken {
		t.Errorf("the newer process holds epoch %d, want the %d that its claim got", epoch, taken)
	}
}

func TestARoleThatItsSessionGivesUpDuringTheListenersOwnReleaseStaysFree(t *testing.T) {
	t.Parallel()
	rig, older, newer, _ := newPrivatelyHeldRig(t)
	isDeaf := &atomic.Bool{}
	deaf := rig.connectOver(t, deafDialer{isDeaf})
	isDeaf.Store(true)
	rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, cleanupStep{
		call: 3,
		over: func() *natsgo.Conn { return deaf },
		after: func() {
			testwait.Eventually(t, "the service to release the role", func() bool { return rig.lease(t, sidesPrivate).Holder == nil })
			rig.heartbeat(t, newer, sidesHolder, "epoch-1")
			requireStatus(t, rig.release(t, newer, sidesHolder, "epoch-1", sidesPrivate), http.StatusOK, "the session's own release")
			rig.harness.sessionClock.Advance(roleCleanupWait)
		},
	})
	rig.requireFree(t, "after the session's own release", sidesPrivate)
}

func TestASessionThatIsDeletedDuringTheClaimBackGetsNoRole(t *testing.T) {
	t.Parallel()
	for name, deletes := range map[string]func(rig *sidesRig, t *testing.T, token string){
		"through this listener": func(rig *sidesRig, t *testing.T, token string) {
			requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+sidesHolder+"?client_instance_id=epoch-1", ""), http.StatusOK, "the deletion of the session")
		},
		"through another listener": func(rig *sidesRig, t *testing.T, _ string) {
			rolestoretest.Drop(t, rig.admin, bus.SessionBucket, sidesHolder)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, older, newer, _ := newPrivatelyHeldRig(t)
			rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") },
				cleanupStep{call: 3, then: func() { rig.heartbeat(t, newer, sidesHolder, "epoch-1") }},
				cleanupStep{call: 4, then: func() { deletes(rig, t, newer) }})
			rig.requireGivenBack(t, "after the deletion", sidesPrivate, rig.register(t, sidesOther, "epoch-1", "INFRA", "PRIV"))
		})
	}
}

func TestARoleThatItsSessionReleasesItselfIsNotClaimedBack(t *testing.T) {
	t.Parallel()
	for _, way := range []struct {
		name     string
		releases func(rig *sidesRig, t *testing.T, token string)
	}{
		{"by name", func(rig *sidesRig, t *testing.T, token string) {
			requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1", sidesPrivate), http.StatusOK, "the release by name")
		}},
		{"with all that it follows", func(rig *sidesRig, t *testing.T, token string) {
			requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1"), http.StatusOK, "the release of all")
		}},
		{"with its interest record", func(rig *sidesRig, t *testing.T, token string) {
			requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/interests/"+sidesHolder, ""), http.StatusNoContent, "the deletion of the interest record")
		}},
	} {
		for _, underWay := range []bool{false, true} {
			t.Run(way.name+map[bool]string{false: ", before the next look", true: ", while the claim back is on its way"}[underWay], func(t *testing.T) {
				t.Parallel()
				rig, older, newer, _ := newPrivatelyHeldRig(t)
				claims := cleanupStep{call: 6, over: serviceAway}
				if underWay {
					claims = cleanupStep{call: 6, then: func() { way.releases(rig, t, newer) }}
				}
				rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") },
					cleanupStep{call: 3, then: func() { rig.heartbeat(t, newer, sidesHolder, "epoch-1") }}, claims)
				if !underWay {
					rig.requireFree(t, "UNKNOWN: after the claim back that failed", sidesPrivate)
					way.releases(rig, t, newer)
					rig.nextPass(t)
				}
				rig.requireFree(t, "after the session's own release", sidesPrivate)
			})
		}
	}
}

func (r *sidesRig) releasesPastTheListener(t *testing.T, session, role string, epoch uint64) {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	direct := *r.deps.sides.service
	direct.conn = func() *natsgo.Conn { return r.admin }
	answer, err := direct.release(testwait.Context(t), roleCaller{
		Kind: native.RoleCallerSession, Identity: session, Session: session, Process: "epoch-1",
		Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{name.Project}, OnBehalfOf: "person:outside@example.com"},
	}, native.RoleReleaseRequest{HeldRole: native.HeldRole{Role: name.Role, Project: name.Project, HolderEpoch: epoch}, Mode: native.RoleReleaseModeRelease})
	if err != nil || answer.Result != native.RoleEndResultDone {
		t.Fatalf("the release of %s by %s past the listener answered %+v: %v", role, session, answer, err)
	}
}

func TestARoleThatItsSessionReleasesThroughAnotherListenerIsNotClaimedBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		away bool
	}{{"after this listener claimed it back", false}, {"after the session claimed it again", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, older, newer, held := newPrivatelyHeldRig(t)
			steps := []cleanupStep{{call: 3, then: func() { rig.heartbeat(t, newer, sidesHolder, "epoch-1") }}}
			if row.away {
				steps = append(steps, cleanupStep{call: 4, over: serviceAway})
			}
			rig.passWith(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") }, steps...)
			if row.away {
				rig.requireFree(t, "UNKNOWN: after the look that failed", sidesPrivate)
				rig.claimsDirectly(t, sidesHolder, sidesPrivate)
			}
			again := rig.requireHolder(t, "UNKNOWN: before the session's own release", sidesPrivate, sidesHolder, "epoch-1")
			if again <= held {
				t.Fatalf("UNKNOWN: the session holds epoch %d after %d, so nothing was granted in between", again, held)
			}
			rig.releasesPastTheListener(t, sidesHolder, sidesPrivate, again)

			rig.nextPass(t)
			rig.requireFree(t, "after the release through another listener", sidesPrivate)
			if looks := rig.watched(); looks != 0 {
				t.Errorf("the clean-up still looks at %d roles, want the session's own release to end that", looks)
			}
		})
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
			older, newer := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.signedIn(t, sidesHolder, "PRIV")
			rig.makePrivate(t, "PRIV")
			row.takes(rig, t, older, newer)
			rig.requireHolder(t, "UNKNOWN: before the next registration", later, sidesHolder, "epoch-1")

			rig.endPause(t, roleCleanupPause)
			rig.passAfter(t, func() { rig.heartbeat(t, older, sidesHolder, "epoch-1") })
			rig.requireFree(t, "after the next registration", later)
		})
	}
}

func TestACleanUpLeavesTheOtherLooksOutAfterALostAnswerAndStillJudgesTheNextSession(t *testing.T) {
	t.Parallel()
	const second, others = "PRIV.reviewer", "PRIV.architect"
	rig := onlyService(t)
	rig.cleansUp(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesPrivate)
	rig.takes(t, token, sidesHolder, second)
	other := rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, other, sidesOther, others)
	rig.makePrivate(t, "PRIV")
	losesAnswer := func(call int32) cleanupStep {
		isDeaf := &atomic.Bool{}
		deaf := rig.connectOver(t, deafDialer{isDeaf})
		isDeaf.Store(true)
		return cleanupStep{call: call, over: func() *natsgo.Conn { return deaf }, after: func() { rig.endCallOver(t, deaf) }}
	}

	registers := func() { rig.heartbeat(t, token, sidesHolder, "epoch-1") }
	if calls := rig.passWith(t, registers, losesAnswer(2)); calls != 2 {
		t.Errorf("the clean-up made %d calls, want the list and the one that got no answer", calls)
	}
	rig.endPause(t, roleCleanupPause)
	rig.passAfter(t, registers)
	rig.requireFree(t, "after the next registration", sidesPrivate)
	rig.requireFree(t, "after the next registration", second)

	rig.register(t, sidesHolder, "epoch-1", "INFRA", "PRIV")
	rig.heartbeat(t, other, sidesOther, "epoch-1")
	if calls := rig.passWith(t, func() { rig.endPause(t, roleCleanupPause) }, losesAnswer(1)); calls != 4 {
		t.Errorf("the clean-up made %d calls, want one look at two released roles, which got no answer, and then the list, the lease and the release of the next session", calls)
	}
	rig.requireFree(t, "after the clean-up that lost an answer", others)
	rig.nextPass(t)
	rig.requireHolder(t, "once the service answers again", sidesPrivate, sidesHolder, "epoch-1")
	rig.requireHolder(t, "once the service answers again", second, sidesHolder, "epoch-1")
}

func TestAClaimBackNamesNobodyWhomTheEntrysOwnRegistrationDoesNotProve(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	body, err := json.Marshal(registrationOf(sidesHolder))
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.callShared(t, http.MethodPost, cleanupRegister, string(body)), http.StatusOK, "the registration with the shared token")
	entry, found, err := rig.deps.sessions.ReadEntry(testwait.Context(t), sidesHolder)
	if err != nil || !found {
		t.Fatalf("read the session's entry: found %t, %v", found, err)
	}
	entry.Projects = []string{"PRIV"}
	standsForItself := func(when string) {
		t.Helper()
		authority := rig.storedAuthority(entry)
		if name, want := authority.Delegated.Scope.OnBehalfOf, native.RoleServiceOnBehalfOf(native.RoleCallerSession, sidesHolder); name != want {
			t.Errorf("%s the claim back is made for %q, want %q", when, name, want)
		}
		if _, err := native.EncodeRoleRequestAuthority(authority); err != nil {
			t.Errorf("%s the service cannot read whom the claim back is for: %v", when, err)
		}
	}
	standsForItself("while no name is recorded")
	rig.register(t, sidesHolder, "epoch-1", "INFRA")
	standsForItself("where a person registered the session after the entry was read")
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
	rig.watchEnds(t)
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

	elsewhere := session.SessionEntry{SessionID: sidesHolder, Projects: []string{"INFRA", "OTHER", "PRIV"}}
	if named := rig.storedAuthority(elsewhere).Delegated.Scope.Projects; !slices.Equal(named, []string{"INFRA", "PRIV"}) {
		t.Errorf("for a session that registered at another listener with OTHER too, the claim back names the projects %v, want the two that this edge listener serves", named)
	}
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
