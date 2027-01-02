//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func onlyService(t *testing.T) *sidesRig {
	t.Helper()
	return newSidesRig(t, onListener(sidesSmall), onService())
}

func (r *sidesRig) takes(t *testing.T, token, session, role string) uint64 {
	t.Helper()
	answer := r.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": session, "role": role})
	requireStatus(t, answer, http.StatusOK, "the claim of "+role+" by "+session)
	var taken roleSetResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &taken); err != nil {
		t.Fatal(err)
	}
	return taken.HolderEpoch
}

func TestAPassedOnClaimWritesThePresenceFirstAndIsNoClaimWithoutIt(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	presences, err := rig.harness.client.JS().StreamInfo("KV_" + native.PresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	lease := rig.lease(t, sidesRole)
	if lease.Holder == nil || lease.HolderEpoch != epoch || lease.Holder.HolderState != native.HolderLive || lease.Holder.ClientInstanceID != "epoch-1" {
		t.Errorf("after the claim the lease is %+v (holder %+v), want %s live under the registration's process, epoch %d", lease, lease.Holder, sidesHolder, epoch)
	}
	if after, err := rig.harness.client.JS().StreamInfo("KV_" + native.PresenceBucket); err != nil || after.State.LastSeq <= presences.State.LastSeq {
		t.Errorf("the claim wrote no presence record: %v", err)
	}

	other := rig.register(t, sidesOther, "epoch-1", "INFRA")
	written := rig.deps.presence
	rig.deps.presence = nil
	refused := rig.claimRole(t, other, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole})
	rig.deps.presence = written
	requireStatus(t, refused, http.StatusServiceUnavailable, "a claim whose presence record is not written")
	var refusal listenerwire.APIError
	if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeRoleClaimNotWritten {
		t.Errorf("the claim without a presence answered %s, want the code %s", refused.Body, listenerwire.CodeRoleClaimNotWritten)
	}
	if after := rig.lease(t, sidesRole); after.Holder == nil || after.Holder.Session != sidesHolder || after.HolderEpoch != epoch {
		t.Errorf("the claim without a presence reached the service: %+v", after)
	}
}

func TestTheServiceGetsTheCallersOwnRightsAndNotTheListeners(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	calls := rig.watchActs(t)
	rig.takes(t, token, sidesHolder, sidesRole)
	requireStatus(t, rig.publish(t, token, sidesHolder, sidesRole, "rights"), http.StatusOK, "a send")
	requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, ""), http.StatusOK, "a lookup")
	seen := map[string]int{}
	for _, verb := range []string{native.RoleCallVerbRead, native.RoleCallVerbClaim, native.RoleSendVerb, native.RoleCallVerbRead} {
		call := testwait.Receive(t, "the call "+verb, calls)
		authority := call.Header.Get(native.RoleAuthorityHeader)
		if verb == native.RoleSendVerb {
			request, err := native.DecodeRoleSendRequest(call.Data)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := native.EncodeRoleRequestAuthority(request.Authority)
			if err != nil {
				t.Fatal(err)
			}
			authority = string(encoded)
		}
		stated, err := native.DecodeRoleRequestAuthority([]byte(authority))
		if err != nil {
			t.Fatalf("the authority of %s, %s: %v", call.Subject, authority, err)
		}
		seen[verb]++
		who := stated.Delegated
		if who == nil || who.Kind != native.RoleCallerSession || who.Session != sidesHolder || who.Scope.Scope != native.RoleScopeNamed ||
			strings.Join(who.Scope.Projects, ",") != "INFRA" || who.Scope.OnBehalfOf != "person:outside@example.com" || who.Scope.Member != "" {
			t.Errorf("the call %s states the caller %+v, want %s with the rights of its own token", call.Subject, who, sidesHolder)
		}
		if stated.Ceiling == nil || stated.Ceiling.Scope != native.RoleScopeAll {
			t.Errorf("the call %s states the ceiling %+v, want the listener's own", call.Subject, stated.Ceiling)
		}
	}
	if strings.Contains(rig.serviceLogs.String(), "outside@example.com") {
		t.Errorf("a line of the service names on whose behalf the caller acts:\n%s", rig.serviceLogs)
	}
}

func (r *sidesRig) watchCalls(t *testing.T) <-chan *natsgo.Msg {
	t.Helper()
	return r.watch(t, "*")
}

func (r *sidesRig) watchActs(t *testing.T) <-chan *natsgo.Msg {
	t.Helper()
	return r.watch(t, native.RoleSendVerb, native.RoleCallVerbClaim, native.RoleCallVerbRelease, native.RoleCallVerbRead)
}

func (r *sidesRig) watch(t *testing.T, verbs ...string) <-chan *natsgo.Msg {
	t.Helper()
	conn := testnats.Connect(t, r.url)
	t.Cleanup(conn.Close)
	calls := make(chan *natsgo.Msg, 64)
	for _, verb := range verbs {
		if _, err := conn.ChanSubscribe(native.RoleServicePrefix+verb+".listener.>", calls); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return calls
}

func TestAMessageThatIsPassedOnNamesItsSendersTitleAndRolesOfBothSides(t *testing.T) {
	t.Parallel()
	const own, title, folder = "INFRA.of-the-sender", "the sender's title", "/the/senders/folder"
	rig := onlyService(t)
	epoch := rig.takes(t, rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "INFRA"), sidesHolder, sidesRole)
	token := signSidesSession(t, rig.broker, rig.caller.JKT(), sidesOther, sidesPerson, "", "INFRA", "PRIV")
	requireStatus(t, rig.claimRole(t, token, subscribeRoute, map[string]any{
		"session_id": sidesOther, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": []string{},
		"title": title, "dir": folder, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}), http.StatusOK, "the sender's registration")
	for _, role := range []string{sidesSmall, own, sidesSecret} {
		rig.takes(t, token, sidesOther, role)
	}
	rig.makePrivate(t, "PRIV")
	requireStatus(t, rig.publish(t, token, sidesOther, sidesRole, "stamped"), http.StatusOK, "the send")

	full := sidesScope()
	full.Member = native.TokenMemberFull
	page := asksInScope(t, rig, full, sidesHolder, native.RoleCallVerbCatchup, native.RoleCatchupRequest{
		HeldRole: native.HeldRole{Role: "reviewer", Project: "INFRA", HolderEpoch: epoch},
	}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
	if len(page.Copies) != 1 {
		t.Fatalf("UNKNOWN: the holder reads %+v at the service, want the one message\n%s", page, rig.serviceLogs)
	}
	var sent contracts.Envelope
	if err := json.Unmarshal([]byte(page.Copies[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	want := &contracts.EnvelopeSender{SessionID: sidesOther, Title: title, Machine: "test-machine", Cwd: folder, Roles: []string{own, sidesSmall}}
	if !reflect.DeepEqual(sent.Sender, want) {
		t.Errorf("the message at the service names its sender as %+v, want %+v, without the role of the private project", sent.Sender, want)
	}
}

func TestACallerWhoseSignInNamesNoProjectWorksOnTheServiceAsToday(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		call func(r *sidesRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder
	}{
		{"the shared token", func(r *sidesRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder {
			return r.callShared(t, method, path, body)
		}},
		{"an identity of the cluster", func(r *sidesRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder {
			return r.callIdentity(t, listenerTestSubject, method, path, body)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			call := func(method, path, body string) *httptest.ResponseRecorder {
				return row.call(rig, t, method, path, body)
			}
			requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", fmt.Sprintf(`{"session_id":%q,"client_instance_id":"epoch-1","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sidesHolder)), http.StatusOK, "the registration")
			requireStatus(t, call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sidesHolder, sidesRole)), http.StatusOK, "the claim")
			if claim := rig.claimAtListener(t, sidesRole); claim.Revision != 0 {
				t.Errorf("the claim lies at the listener too: %+v", claim)
			}
			looked := call(http.MethodGet, "/v1/roles/"+sidesRole, "")
			requireStatus(t, looked, http.StatusOK, "the lookup")
			if !strings.Contains(looked.Body.String(), sidesHolder) {
				t.Errorf("the lookup answered %s, want %s", looked.Body, sidesHolder)
			}
			sent := call(http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":"with a session"}`, contracts.RoleTopicPrefix+sidesRole, sidesHolder))
			requireStatus(t, sent, http.StatusOK, "a send with a session")
			first := call(http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"first text","idempotency_key":"one-key"}`, contracts.RoleTopicPrefix+sidesRole))
			second := call(http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"second text","idempotency_key":"one-key"}`, contracts.RoleTopicPrefix+sidesRole))
			requireStatus(t, first, http.StatusOK, "a send without a session")
			requireStatus(t, second, http.StatusOK, "another text under its key")
			var one, two listenerwire.PublishResponse
			if err := errors.Join(json.Unmarshal(first.Body.Bytes(), &one), json.Unmarshal(second.Body.Bytes(), &two)); err != nil {
				t.Fatal(err)
			}
			if one.EventID == "" || one.EventID == two.EventID || one.DedupeKey != two.DedupeKey {
				t.Errorf("two texts under one key are answered as the messages %q and %q under the keys %q and %q, want two messages and the caller's own key", one.EventID, two.EventID, one.DedupeKey, two.DedupeKey)
			}
			requireStatus(t, call(http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":"epoch-1"}`, sidesHolder, contracts.RoleTopicPrefix+sidesRole)), http.StatusOK, "the release")
			if lease := rig.lease(t, sidesRole); lease.Holder != nil {
				t.Errorf("after the release the lease names %+v", lease.Holder)
			}
			unknown := call(http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":"ses_registered_nowhere","topics":[%q],"client_instance_id":"epoch-1"}`, contracts.RoleTopicPrefix+sidesRole))
			requireStatus(t, unknown, http.StatusNotFound, "a release for a session that is registered nowhere")
			requireStatus(t, call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":"ses_registered_nowhere","role":%q}`, sidesRole)), http.StatusNotFound, "a claim for a session that is registered nowhere")
			if t.Failed() {
				t.Logf("the role service: %s", rig.serviceLogs)
			}
		})
	}
}

func TestTheServiceRefusesWhatItDoesNotKnowAndNamesTheField(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	before := rig.streams(t)
	for _, row := range []struct {
		field, path string
		body        map[string]any
	}{
		{"keep", "/v1/messages/publish", map[string]any{"topic": contracts.RoleTopicPrefix + sidesRole, "source_session": sidesHolder, "message": "one", "keep": false}},
		{"if_claim_revision", "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "if_claim_revision": 0}},
	} {
		answer := rig.claimRole(t, token, row.path, row.body)
		requireStatus(t, answer, http.StatusBadRequest, "a call with "+row.field)
		if !strings.Contains(answer.Body.String(), row.field) {
			t.Errorf("the refusal of %s is %s, want the field named", row.field, answer.Body)
		}
	}
	if after := rig.streams(t); after != before {
		t.Errorf("the refused calls moved the stores from %+v to %+v", before, after)
	}
	if lease := rig.lease(t, sidesRole); lease.HolderEpoch != epoch {
		t.Errorf("the refused calls left the lease %+v, want epoch %d", lease, epoch)
	}
	connected := rig.claimRole(t, token, "/v1/messages/publish", map[string]any{"topic": contracts.RoleTopicPrefix + sidesRole, "source_session": sidesHolder, "message": "two", "connected_only": true})
	requireStatus(t, connected, http.StatusOK, "a send that wants a running session, to a live holder")
	nobody := rig.claimRole(t, token, "/v1/messages/publish", map[string]any{"topic": contracts.RoleTopicPrefix + "INFRA.nobody", "source_session": sidesHolder, "message": "three", "connected_only": true})
	requireStatus(t, nobody, http.StatusConflict, "a send that wants a running session, to a role that nobody holds")
	kept := rig.publish(t, token, sidesHolder, "INFRA.nobody", "kept")
	requireStatus(t, kept, http.StatusAccepted, "a send to a role that nobody holds")
	if !strings.Contains(kept.Body.String(), `"kept":true`) {
		t.Errorf("the send to a role that nobody holds answered %s, want it kept", kept.Body)
	}
}

type deafConn struct {
	net.Conn
	deaf *atomic.Bool
}

func (c deafConn) Read(p []byte) (int, error) {
	for {
		n, err := c.Conn.Read(p)
		if err != nil || !c.deaf.Load() {
			return n, err
		}
	}
}

type deafDialer struct{ deaf *atomic.Bool }

func (d deafDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	return deafConn{conn, d.deaf}, err
}

func TestALostAnswerNeverSaysThatNothingWasStored(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	deaf := &atomic.Bool{}
	conn, err := natsgo.Connect(rig.url, natsgo.SetCustomDialer(deafDialer{deaf}), natsgo.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	hears := rig.deps.sides.service.conn
	rig.deps.sides.service.conn = func() *natsgo.Conn { return conn }
	deaf.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.publish(t, token, sidesHolder, sidesRole, "lost-answer") }()
	testwait.Eventually(t, "the service to store the message whose answer is lost", func() bool { return rig.mailOf(t, sidesRole) == 1 })
	rig.harness.sessionClock.Advance(publishDeliveryWindow)
	lost := testwait.Receive(t, "the send whose answer is lost to end with its window", answered)
	requireStatus(t, lost, http.StatusServiceUnavailable, "a send whose answer is lost")
	var refusal listenerwire.APIError
	if err := json.Unmarshal(lost.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeMaybeStored || strings.HasPrefix(refusal.Error, notSentPrefix) {
		t.Errorf("the lost answer is told as %s, want that the message may be stored", lost.Body)
	}
	rig.deps.sides.service.conn = hears
	requireStatus(t, rig.publish(t, token, sidesHolder, sidesRole, "lost-answer"), http.StatusOK, "the repeat under the same key")
	if copies := rig.mailOf(t, sidesRole); copies != 1 {
		t.Errorf("the role's mailbox holds %d copies, want the one message", copies)
	}
	if repeated := rig.takes(t, token, sidesHolder, sidesRole); repeated != epoch {
		t.Errorf("a repeated claim got epoch %d, want the same %d", repeated, epoch)
	}

	rig.stopService(t)
	absent := rig.publish(t, token, sidesHolder, sidesRole, "no-service")
	requireTryAgain(t, absent, "a send while no service runs", listenerwire.CodeNotSent, notSentPrefix, "no role service took the call")
}

func (r *sidesRig) mailOf(t *testing.T, role string) int {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := native.RoleMailboxSubject(name.Project, name.Role)
	if err != nil {
		t.Fatal(err)
	}
	stream := topology.RoleMailStreamOf(name.Project, name.Role)
	copiesOf := stream.Prefix() + strings.TrimPrefix(mailbox, native.RoleMailboxPrefix) + ".>"
	info, err := r.harness.client.JS().StreamInfo(stream.Name(), &natsgo.StreamInfoRequest{SubjectsFilter: copiesOf})
	if err != nil {
		t.Fatal(err)
	}
	copies := 0
	for _, count := range info.State.Subjects {
		copies += int(count)
	}
	return copies
}

func TestAListenerCountsTheCallsForARoleThatTheServiceServes(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	holder, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	calls := func(role string) {
		t.Helper()
		rig.takes(t, holder, sidesHolder, role)
		requireStatus(t, rig.publish(t, sender, sidesOther, role, "for-"+role), http.StatusOK, "a send to "+role)
		requireStatus(t, rig.call(t, http.MethodGet, holder, "/v1/roles/"+role, ""), http.StatusOK, "the lookup of "+role)
		requireStatus(t, rig.release(t, holder, sidesHolder, "epoch-1", role), http.StatusOK, "the release of "+role)
	}
	counted := func() []string {
		return metricSamples(rig.metrics(), "envoy_listener_role_calls_elsewhere_total{")
	}
	calls(sidesSmall)
	if got := counted(); len(got) != 0 {
		t.Errorf("calls for a role of the listener count as %q", got)
	}
	calls(sidesRole)
	got, want := counted(), []string{}
	for _, act := range []rolelease.Act{rolelease.ActClaim, rolelease.ActMessage, rolelease.ActReadHolder, rolelease.ActRelease} {
		want = append(want, fmt.Sprintf("envoy_listener_role_calls_elsewhere_total{act=%q} 1", act))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("one call of each act for a role of the service counts as %q, want %q", got, want)
	}
}

func TestASendThatIsPassedOnPastTheBoundOnlyWithItsStampIsRefusedOnlyWhileThatLimitIsOn(t *testing.T) {
	t.Parallel()
	for _, limit := range []bool{false, true} {
		t.Run(fmt.Sprintf("limit_%t", limit), func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA"), sidesHolder, sidesRole)
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.deps.finishedBodyLimit, rig.deps.finishedBodyRefused = limit, newFinishedBodyRefusedCounter(rig.met)
			topic := contracts.RoleTopicPrefix + sidesRole
			unstamped := bandText(t, func(text string) int {
				return readersFormSize(t, marshalListenerEnvelope(t, contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sidesOther, Message: text}, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+id.New())))
			}, copyrules.MaxFinishedBody-20)
			acts := rig.watchActs(t)
			answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return publishHandler(rig.deps, logger) }, postJSON(publishRoute, sendBody(map[string]any{
				"topic": topic, "source": "agent", "source_session": sidesOther, "message": unstamped,
			})).WithContext(testwait.Context(t)))
			if !limit {
				if sent := len(rig.heard(t, acts)); sent == 0 || answer.Code != http.StatusOK {
					t.Fatalf("limit off: status %d after %d calls of the role service, want 200 and the send; %.300s", answer.Code, sent, answer.Body.String())
				}
				return
			}
			requireFinishedBodyRefusal(t, answer, record)
			rig.heardNothing(t, "a send past the bound", acts)
			if refused := counterValue(t, string(rig.met.Text(finishedBodyRefusedMetric)), finishedBodyRefusedMetric); refused != 1 {
				t.Errorf("the refusal is counted %d times, want once", refused)
			}
		})
	}
}
