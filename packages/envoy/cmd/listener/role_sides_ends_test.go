//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

type heldNow struct {
	storesNow
	interests, sessions uint64
}

func (r *sidesRig) heldNow(t *testing.T) heldNow {
	t.Helper()
	now := heldNow{storesNow: r.streams(t)}
	for bucket, last := range map[string]*uint64{bus.InterestBucket: &now.interests, bus.SessionBucket: &now.sessions} {
		info, err := r.harness.client.JS().StreamInfo("KV_" + bucket)
		if err != nil {
			t.Fatal(err)
		}
		*last = info.State.LastSeq
	}
	return now
}

func (r *sidesRig) unsubscribes(t *testing.T, token string, named ...string) *httptest.ResponseRecorder {
	t.Helper()
	topics := make([]string, len(named))
	for i, role := range named {
		topics[i] = contracts.RoleTopicPrefix + role
	}
	return r.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{"session_id": sidesHolder, "topics": topics, "client_instance_id": "epoch-1"})
}

func TestEachWayThatGivesRolesUpChangesNoneOfThemWhileTheGroupOfOneMoves(t *testing.T) {
	t.Parallel()
	ways := []struct {
		name string
		do   func(t *testing.T, rig *sidesRig, token string) *httptest.ResponseRecorder
		done int
	}{
		{"an unsubscribe that names the role of the listener first", func(t *testing.T, rig *sidesRig, token string) *httptest.ResponseRecorder {
			return rig.unsubscribes(t, token, sidesRole, sidesSmall)
		}, http.StatusOK},
		{"an unsubscribe that names the role of the listener last", func(t *testing.T, rig *sidesRig, token string) *httptest.ResponseRecorder {
			return rig.unsubscribes(t, token, sidesSmall, sidesRole)
		}, http.StatusOK},
		{"the removal of the session's interests", func(t *testing.T, rig *sidesRig, token string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodDelete, token, "/v1/interests/"+sidesHolder, "")
		}, http.StatusNoContent},
	}
	for _, row := range []struct {
		name string
		from roles.Group
		then roles.Group
	}{
		{"service", onService(sidesSmall), onService(sidesSmall)},
		{"moving from the listener", onListener(sidesSmall), movingFrom(roles.GroupListener, sidesSmall)},
		{"moving from the service", onService(sidesSmall), movingFrom(roles.GroupService, sidesSmall)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, row.from, onListener())
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			takesBoth := func() {
				t.Helper()
				rig.takes(t, token, sidesHolder, sidesSmall)
				rig.takes(t, token, sidesHolder, sidesRole)
			}
			takesBoth()
			moves := row.then.Side == roles.GroupMoving
			if moves {
				rig.serve(t, row.then, onListener())
			}
			for _, way := range ways {
				before := rig.heldNow(t)
				answer := way.do(t, rig, token)
				if moves {
					requireTryAgain(t, answer, way.name, listenerwire.CodeBusUnanswered, "", saysThatItMove)
					if after := rig.heldNow(t); after != before {
						t.Errorf("%s moved the stores from %+v to %+v, want nothing written for either role", way.name, before, after)
					}
					continue
				}
				requireStatus(t, answer, way.done, way.name)
				if lease, claim := rig.lease(t, sidesSmall), rig.claimAtListener(t, sidesRole); lease.Holder != nil || claim.HolderSessionID != "" {
					t.Errorf("%s left the lease %+v at the service and the claim %+v at the listener, want neither", way.name, lease.Holder, claim)
				}
				rig.heartbeat(t, token, sidesHolder, "epoch-1")
				takesBoth()
			}

			before := rig.heldNow(t)
			_, _, err := unfollow(testwait.Context(t), rig.deps, logging.New("test"), listenerwire.InterestsUnfollowRequest{
				RequestID: "row-1", SessionID: sidesHolder, Topics: []string{contracts.RoleTopicPrefix + sidesSmall, contracts.RoleTopicPrefix + sidesRole},
				Asker: listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerPerson},
			})
			if bad := errBadEndpointRequest(""); !errors.As(err, &bad) {
				t.Errorf("Dispatch's removal of two roles' topics is answered %v, want it refused as a bad request on every side", err)
			}
			requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+sidesHolder, ""), http.StatusOK, "the end of the session")
			if after := rig.heldNow(t); after.claims != before.claims || after.leases != before.leases || after.interests != before.interests {
				t.Errorf("Dispatch's removal and the end of the session moved the claims, the leases and the interests from %+v to %+v, want each role still held", before, after)
			}
			if t.Failed() {
				t.Logf("the role service: %s", rig.serviceLogs)
			}
		})
	}
}

func TestASoftConditionalClaimOfASecondProcessTakesTheRoleFromNoLiveOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		from, then roles.Group
	}{
		{"listener", onListener(), onListener()},
		{"service", onService(), onService()},
		{"moving from the listener", onListener(), movingFrom(roles.GroupListener)},
		{"moving from the service", onService(), movingFrom(roles.GroupService)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), row.from)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			epoch := rig.takes(t, token, sidesHolder, sidesRole)
			claims := func(process string, soft bool) *httptest.ResponseRecorder {
				t.Helper()
				return rig.claimRole(t, token, "/v1/roles/set-if-holder", map[string]any{
					"session_id": sidesHolder, "role": sidesRole, "soft": soft, "client_instance_id": process,
				})
			}
			if row.then.Side == roles.GroupMoving {
				rig.serve(t, onListener(sidesSmall), row.then)
				before := rig.heldNow(t)
				for _, soft := range []bool{true, false} {
					for _, process := range []string{"epoch-1", "epoch-2"} {
						requireTryAgain(t, claims(process, soft), fmt.Sprintf("the claim of the process %s, soft %t", process, soft), listenerwire.CodeRoleClaimNotWritten, "", saysThatItMove)
					}
				}
				if after := rig.heldNow(t); after != before {
					t.Errorf("the claims moved the stores from %+v to %+v, want no presence, no registration and no claim written", before, after)
				}
				return
			}
			refused := claims("epoch-2", true)
			requireStatus(t, refused, http.StatusConflict, "a soft conditional claim of a second process")
			if body := refused.Body.String(); !strings.Contains(body, fmt.Sprintf(`"holder":%q`, sidesHolder)) || !strings.Contains(body, fmt.Sprintf(`"holder_epoch":%d`, epoch)) {
				t.Errorf("the refusal is %s, want the holder %s with its epoch %d", body, sidesHolder, epoch)
			}
			process, held := "", uint64(0)
			if row.then.Side == roles.GroupListener {
				claim := rig.claimAtListener(t, sidesRole)
				process, held = claim.ClientInstanceID, claim.HolderEpoch()
			} else if lease := rig.lease(t, sidesRole); lease.Holder != nil {
				process, held = lease.Holder.ClientInstanceID, lease.HolderEpoch
			}
			if process != "epoch-1" || held != epoch {
				t.Errorf("after the second process asked, the role is held by the process %q with epoch %d, want epoch-1 with %d", process, held, epoch)
			}
			again := claims("epoch-1", true)
			requireStatus(t, again, http.StatusOK, "the same claim of the first process")
			if !strings.Contains(again.Body.String(), fmt.Sprintf(`"holder_epoch":%d`, epoch)) {
				t.Errorf("the first process is answered %s, want its epoch %d", again.Body, epoch)
			}
			if t.Failed() {
				t.Logf("the role service: %s", rig.serviceLogs)
			}
		})
	}
}

// newGuardedSidesRig is newSidesRig on a hub that asks its clients for a credential: a listener takes no hand-over
// on any other. Its service makes a request on each connection before it serves, as the program does with its login:
// the first request of a service that serves already looks to its stop like a call that is still open.
func newGuardedSidesRig(t *testing.T, small, rest roles.Group) *sidesRig {
	t.Helper()
	url := testnats.URL(t)
	rig := &sidesRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: url}), serviceLogs: &logtest.Buffer{}}
	rig.admin = testnats.Connect(t, url)
	rolestoretest.ProvisionMissing(t, &testnats.Cluster{Servers: []*testnats.Server{testnats.ServerAt(url)}}, rig.admin)
	rolestoretest.Private(t, rig.admin)
	rolestoretest.Serve(t, rig.admin, small, rest)
	dial := func(inbox string) func(context.Context) (*natsgo.Conn, error) {
		return func(context.Context) (*natsgo.Conn, error) {
			conn, err := natsgo.Connect(url, natsgo.CustomInboxPrefix(inbox), natsgo.NoReconnect())
			if err == nil {
				_, err = conn.Request(natsgrant.LoginSubject, nil, 10*time.Second)
			}
			return conn, err
		}
	}
	rig.stop = runRoleService(t, rig.serviceLogs, dial(natsgrant.RoleServiceInbox), dial(natsgrant.RoleStorageInbox))
	rig.followSides(t)
	return rig
}

func (r *sidesRig) takesHandOvers(t *testing.T) *passRig {
	t.Helper()
	taker := &passRig{privateRig: r.privateRig}
	taker.pass = newRolePass(r.deps, newRolePassGauge(r.met), newListenerRequests(r.met), r.harness.config.logger)
	if err := taker.pass.subscribe(); err != nil {
		t.Fatalf("subscribe to the hand-overs: %v", err)
	}
	t.Cleanup(func() {
		taker.pass.drain()
		taker.pass.await(testwait.Context(t))
	})
	taker.service = testnats.Connect(t, r.url, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	t.Cleanup(taker.service.Close)
	return taker
}

func sidesScope() native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "person:outside@example.com", Member: native.TokenMemberFull}
}

// asksAsSession makes a call at the role service itself, as a session on the new path does.
func asksAsSession[Q, A any](t *testing.T, r *sidesRig, sessionID, verb string, call Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) A {
	t.Helper()
	return asksInScope(t, r, sidesScope(), sessionID, verb, call, encode, decode)
}

func asksInScope[Q, A any](t *testing.T, r *sidesRig, scope native.CanonicalScope, sessionID, verb string, call Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) A {
	t.Helper()
	contextID, err := scope.ContextID(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	subject, subjectErr := native.RoleServiceSubject(verb, native.RoleCallerSession, sessionID, contextID)
	replies, repliesErr := native.RoleServiceReplyPrefix(native.RoleCallerSession, sessionID, contextID)
	authority, authorityErr := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &scope})
	body, bodyErr := encode(call)
	if err := errors.Join(subjectErr, repliesErr, authorityErr, bodyErr); err != nil {
		t.Fatal(err)
	}
	request := natsgo.NewMsg(subject)
	request.Data, request.Reply = body, replies+"."+id.New()
	request.Header.Set(native.RoleAuthorityHeader, string(authority))
	answers, err := r.admin.SubscribeSync(request.Reply)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.admin.PublishMsg(request); err != nil {
		t.Fatal(err)
	}
	message, err := answers.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("ask the role service %s as %s: %v\n%s", verb, sessionID, err, r.serviceLogs)
	}
	answer, err := decode(message.Data)
	if err != nil {
		t.Fatalf("the role service answered %s with %v %s: %v\n%s", verb, message.Header, message.Data, err, r.serviceLogs)
	}
	return answer
}

func TestAHandOverHasAnEffectOnlyWhereTheListenerServesTheRoleAndNeverGoesBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		group roles.Group
		why   string
	}{
		{onListener(), ""},
		{onService(), "is served by the role service, not by this listener"},
		{movingFrom(roles.GroupListener), saysThatItMove},
		{movingFrom(roles.GroupService), saysThatItMove},
	} {
		t.Run(string(row.group.Side)+" "+string(row.group.From), func(t *testing.T) {
			t.Parallel()
			rig := newGuardedSidesRig(t, onListener(sidesSmall), onListener())
			epoch := rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA"), sidesHolder, sidesRole)
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			if row.why != "" {
				rig.serve(t, onListener(sidesSmall), row.group)
			}
			taker, calls := rig.takesHandOvers(t), rig.watchCalls(t)
			before := rig.heldNow(t)
			item := passEnvelope(sidesRole, "agent", sidesOther, "handed-over", "from the role service")
			answer := taker.send(t, passOf(t, passSession(sidesOther, "INFRA"), item))
			if row.why == "" {
				answer.require(t, "a hand-over of a role that the listener serves", http.StatusOK)
				if stored := rig.storedFor(t, sidesHolder); answer.taken.Holder != sidesHolder || len(stored) != 1 || stored[0].EventID != answer.taken.EventID {
					t.Errorf("the hand-over is answered %s and the holder has %+v, want the message once with the answer's event", answer.body, stored)
				}
				scope, body := sidesScope(), passEnvelope(sidesRole, "agent", sidesOther, "sent-at-the-service", "for the holder at the listener")
				sent := asksAsSession(t, rig, sidesOther, native.RoleSendVerb, native.RoleSendRequest{
					PublicationID: body.DedupeKey, Role: "reviewer", Project: "INFRA", Projects: []string{"INFRA"},
					Envelope: marshalListenerEnvelope(t, body), DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &scope},
				}, native.EncodeRoleSendRequest, native.DecodeRoleSendAnswer)
				if sent.Outcome != native.RoleSendOutcomeDelivered || sent.Holder == nil || sent.Holder.Session != sidesHolder || sent.Holder.HolderEpoch != epoch {
					t.Errorf("a send at the role service is answered %+v (holder %+v), want it delivered to %s with epoch %d", sent, sent.Holder, sidesHolder, epoch)
				}
			} else {
				answer.requireCode(t, "a hand-over of a role that the listener does not serve", listenerwire.CodeNotSent)
				if answer.retryAfterMS == 0 || !strings.HasPrefix(answer.refusal.Error, notSentPrefix) || !strings.Contains(answer.refusal.Error, row.why) {
					t.Errorf("the hand-over is answered %s, again after %d ms, want \"try again\" with a time and the reason %q", answer.body, answer.retryAfterMS, row.why)
				}
				if after := rig.heldNow(t); after != before {
					t.Errorf("the hand-over moved the stores from %+v to %+v, want nothing written", before, after)
				}
			}
			if copies := rig.mailOf(t, sidesRole); copies != 0 {
				t.Errorf("the hand-over went back: the service holds %d messages for the role", copies)
			}
			select {
			case call := <-calls:
				t.Errorf("the listener called the service with %s", call.Subject)
			default:
			}
		})
	}
}

func TestACallThatReachesAServiceWhoseRecordNamesTheListenerAsksNoListener(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	inner := *rig.readKeys.Load()
	ahead := readKey(func(ctx context.Context, key string) (rolestore.GroupRead, error) {
		read, err := inner(ctx, key)
		if key == bus.RoleGroupRest {
			read.Group.Side = roles.GroupService
		}
		return read, err
	})
	rig.readKeys.Store(&ahead)
	testwait.Eventually(t, "the listener to take the role for one of the service", func() bool { return rig.deps.sides.of(sidesRole).service() })
	conn := testnats.Connect(t, rig.url)
	t.Cleanup(conn.Close)
	asked := make(chan *natsgo.Msg, 64)
	for _, subject := range []string{native.RolePassSubject, native.RolePassReadSubject} {
		if _, err := conn.ChanSubscribe(subject, asked); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	calls, before := rig.watchCalls(t), rig.streams(t)
	const why = "the role service, which serves role " + sidesRole
	for _, act := range []struct {
		name, code, prefix string
		do                 func() *httptest.ResponseRecorder
	}{
		{"a send", listenerwire.CodeNotSent, notSentPrefix, func() *httptest.ResponseRecorder { return rig.publish(t, token, sidesHolder, sidesRole, "row-7") }},
		{"a hard claim", listenerwire.CodeRoleClaimNotWritten, "", func() *httptest.ResponseRecorder {
			return rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
		}},
		{"a soft claim", listenerwire.CodeRoleClaimNotWritten, "", func() *httptest.ResponseRecorder {
			return rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "soft": true})
		}},
		{"a conditional claim", listenerwire.CodeRoleClaimNotWritten, "", func() *httptest.ResponseRecorder {
			return rig.claimRole(t, token, "/v1/roles/set-if-holder", map[string]any{"session_id": sidesHolder, "role": sidesRole})
		}},
		{"a release", listenerwire.CodeBusUnanswered, "", func() *httptest.ResponseRecorder { return rig.unsubscribes(t, token, sidesRole) }},
		{"a lookup", listenerwire.CodeBusUnanswered, "", func() *httptest.ResponseRecorder {
			return rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, "")
		}},
	} {
		requireTryAgain(t, act.do(), act.name, act.code, act.prefix, why)
		testwait.Receive(t, "the call of the listener for "+act.name, calls)
		select {
		case question := <-asked:
			t.Errorf("%s came back to a listener on %s", act.name, question.Subject)
		default:
		}
	}
	after := rig.streams(t)
	if after.presences = before.presences; after != before {
		t.Errorf("the calls moved the stores from %+v to %+v, want nothing written but the claims' presences", before, after)
	}
	if t.Failed() {
		t.Logf("the role service: %s", rig.serviceLogs)
	}
}

func TestTheRepeatOfASendThatHasEndedAtTheServiceHearsThatItHasEnded(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	captureLaneSubjects(t, rig.harness.client.JS())
	holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	held := native.HeldRole{Role: "reviewer", Project: "INFRA", HolderEpoch: rig.takes(t, holder, sidesHolder, sidesRole)}
	requireStatus(t, rig.publish(t, other, sidesOther, sidesRole, "ends"), http.StatusOK, "the send")
	page := asksAsSession(t, rig, sidesHolder, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: held}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
	if page.Result != native.RoleCatchupResultPage || len(page.Copies) != 1 {
		t.Fatalf("UNKNOWN: the holder reads %+v at the service, want the one message", page)
	}
	refused := asksAsSession(t, rig, sidesHolder, native.RoleCallVerbRefuse, native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq},
		Reason:             native.DeadLetterReason{Kind: "unreadable"},
	}, native.EncodeRoleRefuseRequest, native.DecodeRoleEndAnswer)
	if refused.Result != native.RoleEndResultDone || rig.mailOf(t, sidesRole) != 0 {
		t.Fatalf("UNKNOWN: the holder's refusal is answered %+v and the role has %d messages, want the message ended\n%s", refused, rig.mailOf(t, sidesRole), rig.serviceLogs)
	}
	for range 2 {
		repeat := rig.publish(t, other, sidesOther, sidesRole, "ends")
		requireStatus(t, repeat, http.StatusGone, "the repeat of a send that has ended")
		if again := repeat.Header().Get("Retry-After"); again != "" || !strings.Contains(repeat.Body.String(), "has ended unread ("+native.RoleEndedRecipientRefused+")") {
			t.Errorf("the repeat is answered %s, again after %q, want a final answer that says how the message ended", repeat.Body, again)
		}
	}
	if copies := rig.mailOf(t, sidesRole); copies != 0 {
		t.Errorf("the repeats stored %d messages", copies)
	}
}

func TestALookupSaysThatNobodyHoldsARoleOnlyOnceItsHolderHadTimeToClaimAgain(t *testing.T) {
	t.Parallel()
	const nobodys = "INFRA.nobodys"
	small, rest := onListener(sidesSmall), onService()
	small.LeasesLostAt = time.Now().Add(-time.Minute)
	rest.LeasesLostAt = small.LeasesLostAt
	rig := newSidesRig(t, small, rest)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	looks := func(role string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodGet, token, "/v1/roles/"+role, "")
	}
	const why = "it lost its leases a moment ago"
	requireTryAgain(t, looks(sidesRole), "a lookup of a role with no lease", listenerwire.CodeBusUnanswered, "", why)
	requireStatus(t, looks(sidesSmall), http.StatusNotFound, "a lookup of a role of the listener that nobody holds")

	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	requireNamed := func(when string) {
		t.Helper()
		answer := looks(sidesRole)
		requireStatus(t, answer, http.StatusOK, "a lookup of a role that was claimed again "+when)
		var found listenerwire.RoleHolder
		if err := json.Unmarshal(answer.Body.Bytes(), &found); err != nil || found.Holder != sidesHolder || found.HolderEpoch != epoch {
			t.Errorf("%s the lookup answered %s (%v), want %s with epoch %d", when, answer.Body, err, sidesHolder, epoch)
		}
	}
	requireNamed("within the window")
	requireTryAgain(t, looks(nobodys), "a lookup of another role with no lease", listenerwire.CodeBusUnanswered, "", why)

	rig.harness.sessionClock.Advance(session.LiveWindow)
	requireStatus(t, looks(nobodys), http.StatusNotFound, "a lookup of a role with no lease after the window")
	requireNamed("after the window")
	if t.Failed() {
		t.Logf("the role service: %s", rig.serviceLogs)
	}
}
