//go:build testhooks

package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *sidesRig) release(t *testing.T, token, session, process string, named ...string) *httptest.ResponseRecorder {
	t.Helper()
	topics := make([]string, len(named))
	for i, role := range named {
		topics[i] = contracts.RoleTopicPrefix + role
	}
	return r.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{"session_id": session, "topics": topics, "client_instance_id": process})
}

func (r *sidesRig) registersFor(t *testing.T, token, session string, topics ...string) {
	t.Helper()
	requireStatus(t, r.claimRole(t, token, "/v1/interests/subscribe", map[string]any{
		"session_id": session, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": topics,
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}), http.StatusOK, "the registration of "+session)
}

func (r *sidesRig) follows(t *testing.T, session, topic string) bool {
	t.Helper()
	name, _ := bus.SessionConsumerName(session)
	info, err := r.harness.client.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", session, err)
	}
	return slices.Contains(append(info.Config.FilterSubjects, info.Config.FilterSubject), topic)
}

func (r *sidesRig) requireHeld(t *testing.T, when string, atListener, atService bool) {
	t.Helper()
	if held := r.claimAtListener(t, sidesSmall).HolderSessionID == sidesHolder; held != atListener {
		t.Errorf("%s the listener's role is held: %t, want %t", when, held, atListener)
	}
	if lease := r.lease(t, sidesRole); (lease.Holder != nil && lease.Holder.Session == sidesHolder) != atService {
		t.Errorf("%s the lease of the service's role is %+v (holder %+v), want it held: %t", when, lease, lease.Holder, atService)
	}
}

func TestAReleaseOfRolesOfBothSidesChangesNothingWhereOneOfThemHearsTryAgain(t *testing.T) {
	t.Parallel()
	for _, all := range []bool{true, false} {
		t.Run(map[bool]string{true: "a removal of all", false: "a release by name"}[all], func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesSmall)
			rig.takes(t, token, sidesHolder, sidesRole)
			release := func() *httptest.ResponseRecorder {
				if all {
					return rig.release(t, token, sidesHolder, "epoch-1")
				}
				return rig.release(t, token, sidesHolder, "epoch-1", sidesSmall, sidesRole)
			}
			rig.stopService(t)
			requireTryAgain(t, release(), "a release of a role of each side while the service is away", listenerwire.CodeBusUnanswered, "", "no role service took the call")
			rig.startService(t)
			rig.requireHeld(t, "after the refused release", true, true)
			requireStatus(t, release(), http.StatusOK, "the release once the service is there")
			rig.requireHeld(t, "after the release", false, false)
		})
	}
}

func TestAReleaseGivesNoRoleOfTheServiceBackWhereAnotherOneHearsTryAgain(t *testing.T) {
	t.Parallel()
	moves := func(small, rest roles.Group) func(t *testing.T, rig *sidesRig) {
		return func(t *testing.T, rig *sidesRig) { rig.serve(t, small, rest) }
	}
	for name, away := range map[string]func(t *testing.T, rig *sidesRig){
		"the group of the one moves":   moves(movingFrom(roles.GroupService, sidesSmall), onService()),
		"the group of the other moves": moves(onService(sidesSmall), movingFrom(roles.GroupService)),
		"the second question to the service is lost": func(t *testing.T, rig *sidesRig) {
			closed, err := natsgo.Connect(rig.url)
			if err != nil {
				t.Fatal(err)
			}
			closed.Close()
			var asked atomic.Int32
			service := rig.deps.sides.service
			conn := service.conn
			service.conn = func() *natsgo.Conn {
				if asked.Add(1) == 2 {
					return closed
				}
				return conn()
			}
		},
	} {
		for _, named := range [][]string{{sidesSmall, sidesRole}, {sidesRole, sidesSmall}, nil} {
			t.Run(name+", names "+strings.Join(named, " and "), func(t *testing.T) {
				t.Parallel()
				rig := newSidesRig(t, onService(sidesSmall), onService())
				token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
				epochs := map[string]uint64{}
				for _, role := range []string{sidesSmall, sidesRole} {
					epochs[role] = rig.takes(t, token, sidesHolder, role)
				}
				away(t, rig)
				requireTryAgain(t, rig.release(t, token, sidesHolder, "epoch-1", named...), "the release", listenerwire.CodeBusUnanswered, "", "")
				rig.serveAtOnce(t, onService(sidesSmall), onService())
				for role, epoch := range epochs {
					if lease := rig.lease(t, role); lease.Holder == nil || lease.Holder.Session != sidesHolder || lease.HolderEpoch != epoch {
						t.Errorf("after the refused release the lease of %s is %+v (holder %+v), want %s with epoch %d", role, lease, lease.Holder, sidesHolder, epoch)
					}
				}
			})
		}
	}
}

func TestARemovalOfAllLeavesARoleOfAnotherProcessWhereverItIsServed(t *testing.T) {
	t.Parallel()
	for name, process := range map[string]string{"no process": "", "another process": "epoch-9"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesSmall)
			rig.takes(t, token, sidesHolder, sidesRole)
			requireStatus(t, rig.release(t, token, sidesHolder, process), http.StatusOK, "a removal of all")
			rig.requireHeld(t, "after a removal of all by "+name, true, true)
		})
	}
}

func TestAReleaseOfARoleThatItsCallerMayNotSeeTellsNothingOfItsHolder(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	owner, other := rig.register(t, sidesHolder, "epoch-1", "PRIV"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.makePrivate(t, "PRIV")
	free := rig.release(t, other, sidesOther, "epoch-1", "PRIV.reviewer")
	epoch := rig.takes(t, owner, sidesHolder, "PRIV.reviewer")
	held := rig.release(t, other, sidesOther, "epoch-1", "PRIV.reviewer")
	if free.Code != http.StatusOK || held.Code != free.Code || held.Body.String() != free.Body.String() {
		t.Errorf("the release of a private role answers %d %s where nobody holds it and %d %s where another session does, want the same 200", free.Code, free.Body, held.Code, held.Body)
	}
	if lease := rig.lease(t, "PRIV.reviewer"); lease.Holder == nil || lease.Holder.Session != sidesHolder || lease.HolderEpoch != epoch {
		t.Errorf("the lease is %+v (holder %+v), want %s with epoch %d", lease, lease.Holder, sidesHolder, epoch)
	}
}

func TestARemovalOfAllNamesNoRoleThatItsCallerMayNotKnowOf(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]func(t *testing.T, rig *sidesRig){
		"its group moves": func(t *testing.T, rig *sidesRig) {
			rig.serve(t, onListener(sidesSmall), movingFrom(roles.GroupService))
		},
		"the service is away": func(t *testing.T, rig *sidesRig) { rig.stopService(t) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			owner := rig.registerAs(t, sidesHolder, "outside@example.com", "", "INFRA", "PRIV")
			rig.takes(t, owner, sidesHolder, sidesSecret)
			rig.makePrivate(t, "PRIV")
			away(t, rig)
			outsider := func(topics ...string) *httptest.ResponseRecorder {
				return rig.callShared(t, http.MethodPost, "/v1/interests/unsubscribe", jsonOf(t, map[string]any{"session_id": sidesHolder, "topics": topics, "client_instance_id": "epoch-1"}))
			}
			all := outsider()
			requireTryAgain(t, all, "a removal of all by a caller who may not know of the role", listenerwire.CodeBusUnanswered, "one of the session's roles cannot be checked or released now. Nothing was stored or changed.", "")
			if strings.Contains(all.Body.String(), "PRIV") {
				t.Errorf("a removal of all names the private role: %s", all.Body)
			}
			requireTryAgain(t, outsider(contracts.RoleTopicPrefix+sidesSecret), "a release that names the role", listenerwire.CodeBusUnanswered, "", sidesSecret)
			requireTryAgain(t, rig.release(t, owner, sidesHolder, "epoch-1"), "a removal of all by a caller who may know of the role", listenerwire.CodeBusUnanswered, "", sidesSecret)
		})
	}
}

func TestARemovalOfAllThatStopsOnceARoleIsFreeSaysThatItMayHaveBeenCarriedOut(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	rig.takes(t, token, sidesHolder, sidesSmall)
	claims, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	sides := rig.deps.sides
	rig.deps.registry.GuardRoles(func(role string) error {
		if _, err := claims.Get(sidesRole); role == sidesSmall && errors.Is(err, natsgo.ErrKeyNotFound) {
			return sides.away(role, roleKeyUnread)
		}
		return sides.serves(role)
	}, sides.namesHolder, storeMoves{sides})
	answer := rig.release(t, token, sidesHolder, "epoch-1")
	requireStatus(t, answer, http.StatusServiceUnavailable, "a removal of all that stops at its second role")
	if said := answer.Body.String(); !strings.Contains(said, "The call may have been carried out: send the same call again") || strings.Contains(said, "Nothing was stored or changed") {
		t.Errorf("the removal answered %s, want that it may have been carried out", said)
	}
	if first, second := rig.claimAtListener(t, sidesRole), rig.claimAtListener(t, sidesSmall); first.HolderSessionID != "" || second.HolderSessionID != sidesHolder {
		t.Errorf("after the removal the claims are %+v and %+v, want the first role free and the second held", first, second)
	}
	rig.deps.registry.GuardRoles(sides.serves, sides.namesHolder, storeMoves{sides})
	requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1"), http.StatusOK, "the same removal again")
	if second := rig.claimAtListener(t, sidesSmall); second.HolderSessionID != "" {
		t.Errorf("after the same removal again the second role has the claim %+v", second)
	}
}

func TestADispatchReleasesNoRoleThatTheListenerDoesNotServe(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	calls := rig.watchCalls(t)
	answer := rig.callDispatch(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"`+sidesHolder+`","topics":["`+contracts.RoleTopicPrefix+sidesRole+`"],"client_instance_id":"epoch-1"}`)
	requireTryAgain(t, answer, "a release by Dispatch", listenerwire.CodeBusUnanswered, "", "Dispatch asks the listener for it")
	if len(calls) != 0 {
		t.Errorf("the release by Dispatch asked the service with %s", (<-calls).Subject)
	}
	if !strings.Contains(registryBody(t, rig.met), `cause="dispatch_through_listener"`) {
		t.Error("the release by Dispatch is not counted under its cause")
	}
}

func TestADispatchClaimsNoRoleThatTheListenerDoesNotServe(t *testing.T) {
	t.Parallel()
	for _, then := range []roles.Group{onService(), movingFrom(roles.GroupService)} {
		t.Run(string(then.Side), func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesRole)
			if then.Side == roles.GroupMoving {
				rig.serve(t, onListener(sidesSmall), then)
			}
			why := "Dispatch asks the listener for it"
			cause := roleDispatchLate
			if then.Side == roles.GroupMoving {
				why = saysThatItMove
				cause = roleMoves
			}
			before, calls := rig.heldNow(t), rig.watchCalls(t)
			for what, claim := range map[string][2]string{
				"a hard claim":              {"/v1/roles/set", `false`},
				"a soft claim":              {"/v1/roles/set", `true`},
				"a claim with a condition":  {"/v1/roles/set-if-holder", `false`},
				"a soft one with condition": {"/v1/roles/set-if-holder", `true`},
			} {
				answer := rig.callDispatch(t, http.MethodPost, claim[0], `{"session_id":"`+sidesOther+`","role":"`+sidesRole+`","soft":`+claim[1]+`}`)
				requireTryAgain(t, answer, what+" by Dispatch", listenerwire.CodeRoleClaimNotWritten, "", why)
			}
			rig.heardNothing(t, "a claim by Dispatch", calls)
			if after := rig.heldNow(t); after != before {
				t.Errorf("the claims by Dispatch moved the stores from %+v to %+v, want nothing written", before, after)
			}
			if counted := rig.triedAgain(); !slices.Equal(counted, []string{`envoy_listener_role_try_again_total{cause="` + string(cause) + `"} 4`}) {
				t.Errorf("the metrics count %v, want four claims under %q", counted, cause)
			}
		})
	}
}

func TestAReleaseThatTheServiceDoesNotSettleMayHaveBeenCarriedOut(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	held := rig.lease(t, sidesRole)
	requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1", sidesRole), http.StatusOK, "the release that the service carries out")
	rig.stopService(t)
	t.Cleanup(rig.answersInPlaceOfTheService(t, held, native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000}))
	unsettled, err := native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.admin.Subscribe(native.RoleServicePrefix+native.RoleCallVerbRelease+".listener.>", func(call *natsgo.Msg) { _ = call.Respond(unsettled) }); err != nil {
		t.Fatal(err)
	}
	if err := rig.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	requireLostClaim(t, rig.release(t, token, sidesHolder, "epoch-1", sidesRole), "a release that the service does not settle")
}

func TestTheRemovalOfASessionsInterestsDropsTheKeptListOfItsRoles(t *testing.T) {
	t.Parallel()
	for _, role := range []string{sidesSmall, sidesRole} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onService())
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, role)
			if named := rig.listedRoles(t, token, sidesHolder); !slices.Equal(named, []string{role}) {
				t.Fatalf("UNKNOWN: before the removal the list names %v, want %s", named, role)
			}
			requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/interests/"+sidesHolder, ""), http.StatusNoContent, "the removal")
			if named := rig.listedRoles(t, token, sidesHolder); len(named) != 0 {
				t.Errorf("right after the removal the list names %v, want no role", named)
			}
		})
	}
}

func TestTheRemovalOfASessionsInterestsTakesARoleThatItsCallerMayNotKnowOfToo(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall, sidesSecret), onService())
	owner := rig.registerAs(t, sidesHolder, "outside@example.com", "", "INFRA", "PRIV")
	for _, role := range []string{sidesSmall, sidesSecret, sidesRole} {
		rig.takes(t, owner, sidesHolder, role)
	}
	rig.makePrivate(t, "PRIV")
	requireStatus(t, rig.callShared(t, http.MethodDelete, "/v1/interests/"+sidesHolder, ""), http.StatusNoContent, "a removal by a caller who may not know of one role")
	for _, role := range []string{sidesSmall, sidesSecret} {
		if claim := rig.claimAtListener(t, role); claim.HolderSessionID != "" {
			t.Errorf("after the removal %s is still held: %+v", role, claim)
		}
	}
	if lease := rig.lease(t, sidesRole); lease.Holder != nil {
		t.Errorf("after the removal the service's role is still held by %+v", lease.Holder)
	}
}

func TestTheRemovalOfASessionsInterestsNamesNoRoleThatItsCallerMayNotKnowOf(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	owner := rig.registerAs(t, sidesHolder, "outside@example.com", "", "INFRA", "PRIV")
	rig.takes(t, owner, sidesHolder, sidesSecret)
	rig.makePrivate(t, "PRIV")
	rig.serve(t, onListener(sidesSmall), movingFrom(roles.GroupService))
	outsider := rig.callShared(t, http.MethodDelete, "/v1/interests/"+sidesHolder, "")
	requireTryAgain(t, outsider, "a removal by a caller who may not know of the role", listenerwire.CodeBusUnanswered, "one of the session's roles cannot be checked or released now", "")
	if strings.Contains(outsider.Body.String(), "PRIV") {
		t.Errorf("the removal names the private role: %s", outsider.Body)
	}
	requireTryAgain(t, rig.call(t, http.MethodDelete, owner, "/v1/interests/"+sidesHolder, ""), "a removal by a caller who may know of the role", listenerwire.CodeBusUnanswered, "", sidesSecret)
}

func TestTheRemovalOfASessionsInterestsFreesARoleOfAProjectThatItsRegistrationDoesNotName(t *testing.T) {
	t.Parallel()
	const unserved = "PRIV.tester"
	rig := onlyService(t)
	nowhere, infra := rig.registerAs(t, sidesHolder, sidesPerson, ""), rig.registerAs(t, sidesOther, sidesPerson, "", "INFRA")
	epoch := rig.takes(t, nowhere, sidesHolder, sidesSecret)
	rig.takes(t, infra, sidesOther, unserved)
	rig.makePrivate(t, "PRIV")
	rig.stopService(t)
	rig.startService(t)
	stranger := roleCaller{Kind: native.RoleCallerSession, Identity: sidesOther, Session: sidesOther, Scope: publicScope(native.RoleUnverified)}
	if read, err := rig.deps.sides.service.holder(testwait.Context(t), &stranger, contracts.RoleClaimName{Project: "PRIV", Role: "reviewer"}); err != nil || read.Result != native.LeaseResultNotAllowed {
		t.Fatalf("UNKNOWN: the service answers another session with %+v (%v), want that PRIV is closed to it", read, err)
	}
	requireStatus(t, rig.call(t, http.MethodDelete, nowhere, "/v1/interests/"+sidesHolder, ""), http.StatusNoContent, "the removal for a session whose registration names no project")
	if now := rig.storedHolder(t, sidesSecret); now != (leaseHolder{epoch: epoch}) {
		t.Errorf("after the removal the lease is %+v, want no holder and the epoch %d", now, epoch)
	}

	edge, held := rig.edgeBeside(t, "INFRA"), rig.storedHolder(t, unserved)
	testwait.Eventually(t, "the edge listener to know the session", func() bool {
		_, err := edge.deps.sessions.Get(sidesOther)
		return err == nil
	})
	refused := edge.call(t, http.MethodDelete, infra, "/v1/interests/"+sidesOther, "")
	requireStatus(t, refused, http.StatusForbidden, "the removal at a listener that does not serve the role's project")
	if now := rig.storedHolder(t, unserved); now != held || strings.Contains(refused.Body.String(), "PRIV") {
		t.Errorf("the refused removal answered %s and moved the lease from %+v to %+v", refused.Body, held, now)
	}
}
