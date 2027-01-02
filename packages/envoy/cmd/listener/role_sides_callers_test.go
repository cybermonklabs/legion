//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	sidesPerson        = "outside@example.com"
	sidesAnother       = "hopper@example.com"
	sidesDaemonToken   = "sides-token-of-the-daemon"
	sidesSecret        = "PRIV.reviewer"
	sidesFree          = "INFRA.free"
	sidesDaemonSession = "legion-daemon:INFRA"
)

func namedScope(person string, projects ...string) native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: projects, OnBehalfOf: "person:" + person}
}

func signSidesSession(t *testing.T, broker *ciphertokentest.StubBroker, key, session, person, member string, projects ...string) string {
	t.Helper()
	scope, answer := namedScope(person, projects...), sessionAnswer(session, person, key)
	scope.Member, answer.ProjectScope, answer.Projects = member, ciphertoken.ProjectScopeNamed, projects
	if len(projects) > 1 {
		scope.Scope, answer.ProjectScope = native.RoleScopePerson, ciphertoken.ProjectScopePerson
	}
	authority, err := native.EncodeTokenAnswer(scope)
	if err != nil {
		t.Fatal(err)
	}
	answer.Authority = authority
	token := "sides-token-of-" + session + "-on-" + strings.Join(projects, "-")
	broker.Says(token, answer)
	return token
}

func (r *sidesRig) registerAs(t *testing.T, session, person, member string, projects ...string) string {
	t.Helper()
	token := signSidesSession(t, r.broker, r.caller.JKT(), session, person, member, projects...)
	r.heartbeat(t, token, session, "epoch-1")
	return token
}

func (r *sidesRig) claimsItself(t *testing.T, session, role string, scope native.CanonicalScope, mode, previous string) native.RoleClaimAnswer {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	scope.Member = native.TokenMemberFull
	contextID, noContext := scope.ContextID(session)
	subject, noSubject := native.RoleCallSubject(native.RoleCallVerbClaim, session, contextID)
	replies, noReplies := native.RoleServiceReplyPrefix(native.RoleCallerSession, session, contextID)
	authority, noAuthority := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &scope})
	body, noBody := native.EncodeRoleClaimRequest(native.RoleClaimRequest{
		Role: name.Role, Project: name.Project, ClientInstanceID: "epoch-1", Mode: mode, PreviousSessionID: previous,
	})
	if err := errors.Join(noContext, noSubject, noReplies, noAuthority, noBody); err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, r.url, natsgo.CustomInboxPrefix(replies))
	defer conn.Close()
	call := natsgo.NewMsg(subject)
	call.Data = body
	call.Header.Set(native.RoleAuthorityHeader, string(authority))
	message, err := conn.RequestMsgWithContext(testwait.Context(t), call)
	if err != nil {
		t.Fatalf("%s claims %s itself: %v\n%s", session, role, err, r.serviceLogs)
	}
	answer, err := native.DecodeRoleClaimAnswer(message.Data)
	if err != nil {
		t.Fatalf("%s claims %s itself: %s: %v", session, role, message.Data, err)
	}
	return answer
}

type leaseHolder struct {
	session, process, principal, context string
	epoch                                uint64
	handedBack                           bool
}

func (r *sidesRig) storedHolder(t *testing.T, role string) leaseHolder {
	t.Helper()
	named, err := rolelease.ParseRole(role)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.harness.client.JS().GetLastMsg("KV_"+bus.RoleLeasesBucket, "$KV."+bus.RoleLeasesBucket+"."+named.Key())
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return leaseHolder{}
	}
	if err != nil {
		t.Fatalf("read the lease of %s: %v", role, err)
	}
	lease, err := rolelease.DecodeLease(named, stored.Data)
	if err != nil {
		t.Fatalf("read the lease of %s: %s: %v", role, stored.Data, err)
	}
	if lease.Holder == nil {
		return leaseHolder{epoch: lease.Epoch}
	}
	h := lease.Holder
	return leaseHolder{session: h.Session, process: h.Process, principal: h.Principal, context: h.Context, epoch: lease.Epoch, handedBack: !h.HandedBackAt.IsZero()}
}

func (r *sidesRig) linked(t *testing.T, session, replaced string) bool {
	t.Helper()
	_, err := r.harness.client.JS().GetLastMsg("KV_"+bus.RoleSuccessionBucket, "$KV."+bus.RoleSuccessionBucket+"."+rolelease.Link{Session: session, Replaced: replaced}.Key())
	if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func (r *sidesRig) stateOf(t *testing.T, session, role string) native.HolderState {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	read, err := r.deps.sides.service.holder(testwait.Context(t), &roleCaller{
		Kind: native.RoleCallerSession, Identity: session, Session: session, Scope: namedScope(sidesPerson, name.Project),
	}, name)
	if err != nil || read.Holder == nil || read.Holder.Session != session {
		t.Fatalf("the lookup of %s by its holder %s answered %+v (%v)", role, session, read, err)
	}
	return read.Holder.HolderState
}

func statedBy(t *testing.T, call *natsgo.Msg) native.RoleRequestAuthority {
	t.Helper()
	if text := call.Header.Get(native.RoleAuthorityHeader); text != "" {
		stated, err := native.DecodeRoleRequestAuthority([]byte(text))
		if err != nil {
			t.Fatalf("the authority of %s, %s: %v", call.Subject, text, err)
		}
		return stated
	}
	request, err := native.DecodeRoleSendRequest(call.Data)
	if err != nil {
		t.Fatalf("the send %s: %v", call.Subject, err)
	}
	return request.Authority
}

func TestOnePersonBehindTheListenerAndAtTheServiceIsOneAndAnotherIsNot(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	for _, row := range []struct {
		name, person   string
		listenerFirst  bool
		takesTheOthers bool
	}{
		{"listener-then-itself", sidesPerson, true, true},
		{"listener-then-itself-as-another", sidesAnother, true, false},
		{"itself-then-listener", sidesPerson, false, true},
		{"itself-then-listener-as-another", sidesAnother, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			role, before, after := "INFRA."+row.name, "ses_before_"+row.name, "ses_after_"+row.name
			first := rig.registerAs(t, before, sidesPerson, native.TokenMemberFull, "INFRA")
			second := rig.registerAs(t, after, row.person, native.TokenMemberFull, "INFRA")
			if row.listenerFirst {
				rig.takes(t, first, before, role)
			} else if answer := rig.claimsItself(t, before, role, namedScope(sidesPerson, "INFRA"), native.RoleClaimModeSoft, ""); answer.Result != native.RoleClaimResultHeld {
				t.Fatalf("UNKNOWN: the first session holds nothing: %+v\n%s", answer, rig.serviceLogs)
			}
			held := rig.storedHolder(t, role)
			if state := rig.stateOf(t, before, role); state != native.HolderLive {
				t.Fatalf("UNKNOWN: the first session is %s, and each successor may take a role from it", state)
			}

			taken, said := false, ""
			if row.listenerFirst {
				answer := rig.claimsItself(t, after, role, namedScope(row.person, "INFRA"), native.RoleClaimModeSoft, before)
				taken, said = answer.Result == native.RoleClaimResultHeld, fmt.Sprintf("%+v", answer)
			} else {
				answer := rig.claimRole(t, second, "/v1/roles/set", map[string]any{"session_id": after, "role": role, "soft": true, "previous_session_id": before})
				taken, said = answer.Code == http.StatusOK, fmt.Sprintf("%d %s", answer.Code, answer.Body)
			}
			now := rig.storedHolder(t, role)
			if taken != row.takesTheOthers || rig.linked(t, after, before) != row.takesTheOthers {
				t.Errorf("the successor's soft claim answered %s, and the link to its predecessor is there: %t; want both: %t", said, rig.linked(t, after, before), row.takesTheOthers)
			}
			if row.takesTheOthers && (now.session != after || now.epoch <= held.epoch || now.principal != held.principal) || !row.takesTheOthers && now != held {
				t.Errorf("the lease went from %+v to %+v", held, now)
			}
		})
	}
}

type sidesCall = func(r *sidesRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder

var callersWithoutProjects = map[string]sidesCall{
	"the shared token": func(r *sidesRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder {
		return r.callShared(t, method, path, body)
	},
	"an identity of the cluster": func(r *sidesRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder {
		return r.callIdentity(t, listenerTestSubject, method, path, body)
	},
	"no credential": func(r *sidesRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder {
		return r.services(t)["open loopback"](method, path, body)
	},
}

func jsonOf(t *testing.T, fields map[string]any) string {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestARoleOfAPrivateProjectIsClosedToACallerWhoseSignInNamesNoProject(t *testing.T) {
	t.Parallel()
	for name, call := range callersWithoutProjects {
		for _, listenerKnows := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, and the listener knows that the project is private: %t", name, listenerKnows), func(t *testing.T) {
				t.Parallel()
				rig := onlyService(t)
				owner := rig.register(t, sidesHolder, "epoch-1", "PRIV")
				rig.takes(t, owner, sidesHolder, sidesSecret)
				held := rig.storedHolder(t, sidesSecret)
				requireStatus(t, call(rig, t, http.MethodPost, "/v1/interests/subscribe", holderRegistration(sidesOther)), http.StatusOK, "the caller's own registration")
				if listenerKnows {
					rig.makePrivate(t, "PRIV")
				} else {
					rolestoretest.Private(t, rig.admin, "PRIV")
				}
				before, calls := lastWrites(t, rig.admin), rig.watchCalls(t)
				for _, act := range []struct{ name, method, path, body string }{
					{"a lookup", http.MethodGet, "/v1/roles/" + sidesSecret, ""},
					{"a soft claim", http.MethodPost, "/v1/roles/set", jsonOf(t, map[string]any{"session_id": sidesOther, "role": sidesSecret, "soft": true, "client_instance_id": "epoch-1"})},
					{"a hard claim", http.MethodPost, "/v1/roles/set", jsonOf(t, map[string]any{"session_id": sidesOther, "role": sidesSecret, "client_instance_id": "epoch-1"})},
					{"a send with a session", http.MethodPost, publishRoute, jsonOf(t, map[string]any{"topic": contracts.RoleTopicPrefix + sidesSecret, "source_session": sidesOther, "message": "one"})},
					{"a send without a session", http.MethodPost, publishRoute, jsonOf(t, map[string]any{"topic": contracts.RoleTopicPrefix + sidesSecret, "message": "two"})},
				} {
					answer := call(rig, t, act.method, act.path, act.body)
					if answer.Code != http.StatusForbidden || strings.Contains(answer.Body.String(), sidesHolder) {
						t.Errorf("%s answered %d %s, want 403 and no holder named", act.name, answer.Code, answer.Body)
					}
				}
				if listenerKnows {
					rig.heardNothing(t, "a call that the listener refuses itself", calls)
				} else if len(calls) == 0 {
					t.Error("UNKNOWN: the service was asked nothing, so it refused nothing")
				}
				after := lastWrites(t, rig.admin)
				delete(before, "KV_"+bus.RoleOutcomesBucket)
				delete(after, "KV_"+bus.RoleOutcomesBucket)
				if fmt.Sprint(after) != fmt.Sprint(before) || rig.storedHolder(t, sidesSecret) != held {
					t.Errorf("the refused calls moved the stores from %v to %v and the lease from %+v to %+v", before, after, held, rig.storedHolder(t, sidesSecret))
				}
			})
		}
	}
}

func TestAHolderGivesBackARoleOfAPrivateProjectThatItsSignInDoesNotName(t *testing.T) {
	t.Parallel()
	for name, call := range callersWithoutProjects {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token := rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "INFRA", "PRIV")
			epoch := rig.takes(t, token, sidesHolder, sidesSecret)
			rig.makePrivate(t, "PRIV")
			held := rig.storedHolder(t, sidesSecret)
			releases := func(what, process string, stated uint64) listenerwire.UnsubscribeResponse {
				t.Helper()
				fields := map[string]any{"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + sidesSecret}, "holder_epochs": map[string]uint64{sidesSecret: stated}}
				if process != "" {
					fields["client_instance_id"] = process
				}
				answer := call(rig, t, http.MethodPost, "/v1/interests/unsubscribe", jsonOf(t, fields))
				requireStatus(t, answer, http.StatusOK, what)
				var released listenerwire.UnsubscribeResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &released); err != nil {
					t.Fatal(err)
				}
				return released
			}

			if answer := releases("a release that states an earlier epoch", "epoch-1", epoch-1); len(answer.RoleRefusals) != 1 || answer.RoleRefusals[0].Reason != listenerwire.RoleEffectSuperseded || rig.storedHolder(t, sidesSecret) != held {
				t.Errorf("a release that states an earlier epoch answered %+v and left the lease %+v, want it refused and %+v", answer, rig.storedHolder(t, sidesSecret), held)
			}
			if answer := releases("a release by another process", "epoch-9", epoch); len(answer.Removed) != 0 || rig.storedHolder(t, sidesSecret) != held {
				t.Errorf("a release by another process answered %+v and left the lease %+v, want nothing removed and %+v", answer, rig.storedHolder(t, sidesSecret), held)
			}
			releases("a hand-back", "", epoch)
			back := held
			back.handedBack = true
			if now := rig.storedHolder(t, sidesSecret); now != back {
				t.Errorf("a hand-back left the lease %+v, want %+v", now, back)
			}
			releases("a release", "epoch-1", epoch)
			if now := rig.storedHolder(t, sidesSecret); now != (leaseHolder{epoch: epoch}) {
				t.Errorf("a release left the lease %+v, want no holder and the epoch %d", now, epoch)
			}
			if t.Failed() {
				t.Logf("the role service: %s", rig.serviceLogs)
			}
		})
	}
}

func TestTheListenerKnowsTheHolderOfARoleWhoseProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "INFRA", "PRIV")
	rig.makePrivate(t, "PRIV")
	rig.takes(t, token, sidesHolder, sidesSecret)
	rig.takes(t, token, sidesHolder, sidesRole)
	edge := rig.edgeBeside(t, "INFRA")
	testwait.Eventually(t, "the edge listener to know the session", func() bool {
		_, err := edge.deps.sessions.Get(sidesHolder)
		return err == nil
	})
	for _, row := range []struct {
		name          string
		asked         *roleSides
		role, session string
		holds         bool
	}{
		{"the holder of a private project's role", rig.deps.sides, sidesSecret, sidesHolder, true},
		{"the holder of a public project's role", rig.deps.sides, sidesRole, sidesHolder, true},
		{"another session", rig.deps.sides, sidesSecret, sidesOther, false},
		{"the holder, at an edge listener of the role's project", edge.deps.sides, sidesRole, sidesHolder, true},
		{"the holder, at an edge listener that does not serve the role's project", edge.deps.sides, sidesSecret, sidesHolder, false},
	} {
		if holds, err := row.asked.namesHolder(testwait.Context(t), row.role, row.session); err != nil || holds != row.holds {
			t.Errorf("%s: the listener says %t for %s (%v), want %t", row.name, holds, row.role, err, row.holds)
		}
	}
}

func TestAHolderOnTheNewPathIsNamedByItsSessionList(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	addStreamSubject(t, rig.harness.client.JS(), native.SessionListPrefix+">")
	edge := rig.edgeBeside(t, "INFRA")
	for _, at := range []*sidesRig{rig, edge} {
		at.deps.delivery.recipients = &nativeRecipients{client: at.harness.client, clock: at.deps.clk(), delivery: at.deps.consumers, logger: at.harness.config.logger}
	}
	lists := &sessionConsumerRig{harness: rig.harness, deps: rig.deps}
	const shown, hidden, ended, endedsRole = "ses_new_path_shown", "ses_new_path_hidden", "ses_new_path_ended", "INFRA.ended"
	for _, holder := range []struct {
		session, project, role string
		list                   func(*listentry.List)
	}{{shown, "INFRA", sidesRole, nil}, {hidden, "PRIV", sidesFree, nil}, {ended, "INFRA", endedsRole, func(list *listentry.List) { list.Ended = "session" }}} {
		lists.putListEntry(t, holder.session, holder.project, holder.list)
		rig.deps.presence.registered(testwait.Context(t), session.SessionEntry{SessionID: holder.session, MachineID: "test-machine", ClientInstanceID: "epoch-1"}, time.Now())
		if answer := rig.claimsItself(t, holder.session, holder.role, namedScope(sidesPerson, "INFRA"), native.RoleClaimModeHard, ""); answer.Result != native.RoleClaimResultHeld {
			t.Fatalf("the claim of %s by %s itself is answered %+v", holder.role, holder.session, answer)
		}
	}
	itself := signSidesSession(t, rig.broker, rig.caller.JKT(), shown, sidesPerson, native.TokenMemberFull, "INFRA")
	another := rig.registerAs(t, sidesOther, sidesAnother, native.TokenMemberFull, "INFRA")
	testwait.Eventually(t, "the edge listener to know the other session", func() bool {
		_, err := edge.deps.sessions.Get(sidesOther)
		return err == nil
	})
	requireHolders := func(where string, at *sidesRig, want map[string]string) {
		t.Helper()
		for role, holder := range want {
			sent := at.publish(t, another, sidesOther, role, where+role)
			var delivered listenerwire.PublishResponse
			if err := json.Unmarshal(sent.Body.Bytes(), &delivered); err != nil || sent.Code != http.StatusOK || delivered.Holder != holder {
				t.Errorf("%s, a send to %s is answered %d %s (%v), want its holder %q", where, role, sent.Code, sent.Body, err, holder)
			}
			claimed, named := at.claimRole(t, another, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": role, "soft": true}), ""
			for _, session := range []string{shown, hidden, ended} {
				if strings.Contains(claimed.Body.String(), session) {
					named += session
				}
			}
			if claimed.Code != http.StatusConflict || named != holder {
				t.Errorf("%s, a soft claim of %s is answered %d %s, want a conflict that names its holder %q", where, role, claimed.Code, claimed.Body, holder)
			}
			for who, token := range map[string]string{"the session of the first role": itself, "another session": another} {
				answer := at.call(t, http.MethodGet, token, "/v1/roles/"+role, "")
				var held listenerwire.RoleHolder
				if holder == "" {
					if refused := roleRefusalOf(t, where+", the lookup of "+role+" by "+who, answer); refused.Reason != roles.Unclaimed || refused.Holder != "" {
						t.Errorf("%s, %s hears %+v of %s, want a role that nobody holds", where, who, refused, role)
					}
				} else if err := json.Unmarshal(answer.Body.Bytes(), &held); err != nil || answer.Code != http.StatusOK || held.Holder != holder || held.ClientInstanceID != "epoch-1" || held.ClaimRevision != 0 {
					t.Errorf("%s, %s hears %d %s of %s (%v), want its holder %s", where, who, answer.Code, answer.Body, role, err, holder)
				}
			}
		}
	}
	requireHolders("with no private project", rig, map[string]string{sidesRole: shown, sidesFree: hidden, endedsRole: ended})
	requireHolders("at an edge listener that serves one of the projects", edge, map[string]string{sidesRole: shown, sidesFree: "", endedsRole: ended})
	rig.makePrivate(t, "PRIV")
	requireHolders("with a private project that neither token names", rig, map[string]string{sidesRole: shown, sidesFree: "", endedsRole: ended})

	elsewhere := rig.edgeBeside(t, "PRIV")
	for _, at := range []*sidesRig{rig, edge} {
		at.deps.sessions.StopWatch()
		at.deps.known.StopWatch()
	}
	elsewhere.register(t, shown, "epoch-1", "PRIV")
	for _, at := range []*sidesRig{rig, edge} {
		_, recorded, err := at.deps.known.Look().Lookup(shown)
		if _, unheard := at.deps.sessions.Get(shown); !errors.Is(unheard, natsgo.ErrKeyNotFound) || recorded || err != nil {
			t.Fatalf("UNKNOWN: a listener whose copies stand still has heard of the registration: %v, %t (%v)", unheard, recorded, err)
		}
	}
	requireHolders("at an edge listener that has not heard of the holder's registration for another project", edge, map[string]string{sidesRole: ""})
	requireHolders("at a listener that has not heard of the holder's registration for the private project", rig, map[string]string{sidesRole: ""})
}

func TestAHolderThatHasComeBackIsNotNamedByItsOldList(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	addStreamSubject(t, rig.harness.client.JS(), native.SessionListPrefix+">")
	another := rig.registerAs(t, sidesOther, sidesAnother, native.TokenMemberFull, "INFRA")
	rig.makePrivate(t, "PRIV")
	lists := &sessionConsumerRig{harness: rig.harness, deps: rig.deps}
	moves, reads := openMoveRecords(t, rig.url), &moveReads{Requester: bus.TransferReads(rig.harness.client).Requests}
	rows := []struct {
		name, session string
		list          func(*listentry.List)
		later         func(session string)
		begins        int
		named         bool
	}{
		{name: "the new path serves it", session: "ses_back_not", named: true},
		{name: "the move back has ended its list", session: "ses_back_ended", list: func(list *listentry.List) { list.Ended, list.LeftBy = "move", new(uint64(9)) }},
		{name: "the move back is over, and the end of its list is owed", session: "ses_back_owed", later: func(session string) { moves.put(t, session, moveEnded(native.SideLegacy, true)) }},
		{name: "the move back is over, and a send is the first to ask", session: "ses_back_sent", begins: 1, later: func(session string) { moves.put(t, session, moveEnded(native.SideLegacy, true)) }},
		{name: "the record of its move is damaged", session: "ses_back_damaged", later: func(session string) { moves.damage(t, session) }},
		{name: "the record of its move does not know the side", session: "ses_back_unknown", later: func(session string) { moves.sayUnknown(t, session) }},
		{name: "the record of its move cannot be read", session: "ses_back_unread", later: func(string) { reads.fail.Store(true) }},
	}
	for _, row := range rows {
		moves.put(t, row.session, moveEnded(native.SideNative, false))
		lists.putListEntry(t, row.session, "INFRA", row.list)
		rig.deps.presence.registered(testwait.Context(t), session.SessionEntry{SessionID: row.session, MachineID: "test-machine", ClientInstanceID: "epoch-1"}, time.Now())
		if answer := rig.claimsItself(t, row.session, "INFRA."+row.session, namedScope(sidesPerson, "INFRA"), native.RoleClaimModeHard, ""); answer.Result != native.RoleClaimResultHeld {
			t.Fatalf("the claim of %s itself is answered %+v", row.session, answer)
		}
	}
	remembers := &sessionDelivery{consumers: rig.deps.consumers.consumers, paths: sessionpath.New(sessionpath.Options{
		API: bus.JetStreamAPI{Requests: reads}, Clock: clocktest.New(time.Now()), Logger: rig.harness.config.logger.Slog(),
	})}
	ctx, stop := context.WithCancel(context.Background())
	looks := make(chan struct{})
	go func() {
		defer close(looks)
		_ = remembers.paths.Run(ctx, func(string) {})
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the looks at the records of moves to end", looks)
	})
	waitFor(t, "the first look at the records of moves", func() bool { return !remembers.paths.Measure().Complete.IsZero() })
	rig.deps.delivery.recipients = &nativeRecipients{client: rig.harness.client, clock: rig.deps.clk(), delivery: remembers, logger: rig.harness.config.logger}

	acts := []struct {
		name string
		do   func(role string) *httptest.ResponseRecorder
	}{
		{"the lookup", func(role string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodGet, another, "/v1/roles/"+role, "")
		}},
		{"a send", func(role string) *httptest.ResponseRecorder {
			return rig.publish(t, another, sidesOther, role, "to "+role)
		}},
		{"a soft claim", func(role string) *httptest.ResponseRecorder {
			return rig.claimRole(t, another, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": role, "soft": true})
		}},
	}
	for _, row := range rows {
		if row.later != nil {
			row.later(row.session)
		}
		for i := range acts {
			act := acts[(row.begins+i)%len(acts)]
			if side := remembers.lastSide(row.session, nil); i == 0 && (!side.Moved || side.Side != sessionpath.NotOld) {
				t.Fatalf("UNKNOWN: the listener remembers %+v of %s, want its move to the new path", side, row.session)
			}
			var held listenerwire.RoleHolder
			answer := act.do("INFRA." + row.session)
			if err := json.Unmarshal(answer.Body.Bytes(), &held); err != nil || (held.Holder != "") != row.named {
				t.Errorf("%s: %s is answered %d %s (%v), want its holder named: %t", row.name, act.name, answer.Code, answer.Body, err, row.named)
			}
		}
	}
}

func TestACallForASessionThatIsHiddenFromTheCallerAnswersAsTodayAndReachesNobody(t *testing.T) {
	t.Parallel()
	for _, group := range []roles.Group{onListener(), onService()} {
		t.Run(string(group.Side), func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), group)
			owner := rig.register(t, sidesHolder, "epoch-1", "PRIV")
			rig.takes(t, owner, sidesHolder, sidesRole)
			rig.makePrivate(t, "PRIV")
			before, calls := rig.streams(t), rig.watchCalls(t)
			for _, act := range []struct {
				name, method, path string
				fields             map[string]any
				status             int
				says               string
			}{
				{"a claim", http.MethodPost, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesFree, "client_instance_id": "epoch-1"}, http.StatusNotFound, "session is not registered"},
				{"a release", http.MethodPost, "/v1/interests/unsubscribe", map[string]any{"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + sidesRole}, "client_instance_id": "epoch-1"}, http.StatusOK, `"removed":[]`},
				{"a deletion of its interests", http.MethodDelete, "/v1/interests/" + sidesHolder, nil, http.StatusNoContent, ""},
				{"a deletion", http.MethodDelete, "/v1/sessions/" + sidesHolder + "?client_instance_id=epoch-1", nil, http.StatusOK, `"deleted":true`},
			} {
				body := ""
				if act.fields != nil {
					body = jsonOf(t, act.fields)
				}
				if answer := rig.callShared(t, act.method, act.path, body); answer.Code != act.status || !strings.Contains(answer.Body.String(), act.says) {
					t.Errorf("%s of a hidden session answered %d %s, want %d %s", act.name, answer.Code, answer.Body, act.status, act.says)
				}
			}
			rig.heardNothing(t, "a call for a hidden session", calls)
			if after := rig.streams(t); after != before {
				t.Errorf("the calls for a hidden session moved the stores from %+v to %+v", before, after)
			}
			if entry, err := rig.deps.sessions.RefreshFromLeader(testwait.Context(t), sidesHolder); err != nil || entry.ClientInstanceID != "epoch-1" {
				t.Errorf("the hidden session's registration is %+v (%v), want it as it was", entry, err)
			}
		})
	}
}

func TestASendWithoutASessionThatNamesASourceSessionIsRefused(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	service, nobody := rig.deps.sides.service, roleCaller{Kind: native.RoleCallerUnnamed, Identity: native.RoleUnnamedIdentity, Scope: publicScope(native.RoleUnverified)}
	before := lastWrites(t, rig.admin)

	var refused *roleCallRefused
	if answer, err := service.send(testwait.Context(t), nobody, sidesSend(t, sidesHolder, sidesRole, "names-a-session")); !errors.As(err, &refused) {
		t.Errorf("the listener passes on a send without a session that names a source session: %+v (%v)", answer, err)
	}
	plain := sidesSend(t, "", sidesRole, "names-a-session")
	plain.Authority = service.authority(&nobody)
	body, err := native.EncodeRoleSendRequest(plain)
	if err != nil {
		t.Fatal(err)
	}
	forged := strings.Replace(string(body), `\"dedupe_key\":`, fmt.Sprintf(`\"source_session\":\"%s\",\"dedupe_key\":`, sidesHolder), 1)
	if forged == string(body) {
		t.Fatalf("UNKNOWN: the request %s holds no place for a source session", body)
	}
	said, err := service.ask(testwait.Context(t), native.RoleSendVerb, &nobody, []byte(forged))
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := native.DecodeRoleSendAnswer(said); err != nil || answer.Outcome != native.RoleSendOutcomeRefused || answer.Reason != native.RoleSendRefusalForbiddenCaller {
		t.Errorf("the service answered a send without a session that names a source session with %s (%v), want it refused for its caller", said, err)
	}
	if after := lastWrites(t, rig.admin); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("the refused sends moved the stores from %v to %v", before, after)
	}
	if answer, err := service.ask(testwait.Context(t), native.RoleSendVerb, &nobody, body); err != nil || !strings.Contains(string(answer), native.RoleSendOutcomeDelivered) {
		t.Errorf("the same send without a source session was answered %s (%v), want it delivered", answer, err)
	}

	other := rig.register(t, sidesOther, "epoch-1", "INFRA")
	answer := rig.publish(t, other, sidesHolder, sidesRole, "another-session")
	requireFieldRefusal(t, answer, http.StatusForbidden, "source_session")
}

func TestAHolderThatClaimsAgainWithTheSharedTokenKeepsItsRoleItsEpochAndItsPrincipal(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	verified := rig.storedHolder(t, sidesRole)
	if verified.principal == "" {
		t.Fatalf("a claim with an access token wrote the lease %+v, want it to name a principal", verified)
	}
	for _, soft := range []bool{true, false} {
		answer := rig.callShared(t, http.MethodPost, "/v1/roles/set", jsonOf(t, map[string]any{"session_id": sidesHolder, "role": sidesRole, "soft": soft, "client_instance_id": "epoch-1"}))
		requireStatus(t, answer, http.StatusOK, "the holder's claim with the shared token")
		var taken roleSetResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &taken); err != nil {
			t.Fatal(err)
		}
		if now := rig.storedHolder(t, sidesRole); taken.HolderEpoch != verified.epoch || now != verified {
			t.Errorf("the holder's claim with the shared token (soft: %t) answered epoch %d and left the lease %+v, want %+v", soft, taken.HolderEpoch, now, verified)
		}
	}
}

func TestOfTwoCallersWhomNobodyVerifiedNeitherSucceedsTheOther(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	claim := func(session string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"session_id": session, "role": sidesRole, "client_instance_id": "epoch-1"}
		for field, value := range fields {
			body[field] = value
		}
		return rig.callShared(t, http.MethodPost, "/v1/roles/set", jsonOf(t, body))
	}
	for _, session := range []string{sidesHolder, sidesOther} {
		requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", jsonOf(t, map[string]any{
			"session_id": session, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": []string{}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		})), http.StatusOK, "the registration of "+session)
	}
	requireStatus(t, claim(sidesHolder, nil), http.StatusOK, "the first session's claim")
	held := rig.storedHolder(t, sidesRole)
	if held.principal != "" {
		t.Errorf("a claim whose caller nobody verified wrote the lease %+v, want no principal", held)
	}
	if state := rig.stateOf(t, sidesHolder, sidesRole); state != native.HolderLive {
		t.Fatalf("UNKNOWN: the first session is %s, and each successor may take a role from it", state)
	}
	refused := claim(sidesOther, map[string]any{"soft": true, "previous_session_id": sidesHolder})
	if refused.Code != http.StatusConflict || rig.storedHolder(t, sidesRole) != held {
		t.Errorf("the soft claim of a session that nobody verified answered %d %s and left the lease %+v, want 409 and %+v", refused.Code, refused.Body, rig.storedHolder(t, sidesRole), held)
	}
	requireStatus(t, claim(sidesOther, map[string]any{"previous_session_id": sidesHolder}), http.StatusOK, "the second session's hard claim")
	if now := rig.storedHolder(t, sidesRole); now.session != sidesOther || now.epoch <= held.epoch {
		t.Errorf("the hard claim left the lease %+v, want %s with a later epoch than %d", now, sidesOther, held.epoch)
	}
	if rig.linked(t, sidesOther, sidesHolder) {
		t.Error("the service links two sessions whose callers nobody verified")
	}
}

func (r *sidesRig) daemonSends(t *testing.T, role string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	r.broker.Says(sidesDaemonToken, daemonAnswer("INFRA", sidesPerson, r.caller.JKT()))
	body := map[string]any{"topic": contracts.RoleTopicPrefix + role, "source_session": sidesDaemonSession, "message": "from the daemon"}
	for field, value := range fields {
		body[field] = value
	}
	return r.call(t, http.MethodPost, sidesDaemonToken, publishRoute, jsonOf(t, body))
}

func TestASendThatNamesNoSessionToASilentHolderShowsTheHolderAndItsTimeOnlyWhereNothingIsPrivate(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		private, stops bool
		status         int
		named, timed   bool
	}{
		"nothing is private":                  {status: http.StatusNotFound, named: true, timed: true},
		"the holder stopped under PRIV":       {private: true, stops: true, status: http.StatusNotFound, named: true},
		"the holder is registered under PRIV": {private: true, status: http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			later := rig.serviceOnAClock(t)
			rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA"), sidesHolder, sidesRole)
			if row.private {
				rig.makePrivate(t, "PRIV")
				rig.harness.sessionClock.Advance(20*time.Second + 7*time.Millisecond)
				hidden := rig.register(t, sidesHolder, "epoch-1", "PRIV")
				if row.stops {
					requireStatus(t, rig.call(t, http.MethodDelete, hidden, "/v1/sessions/"+sidesHolder, ""), http.StatusOK, "the stop of the holder")
					testwait.Eventually(t, "the listener to remember the stopped registration", func() bool {
						record, found := rig.deps.known.Get(sidesHolder)
						return found && slices.Equal(record.ScopeProjects(), []string{"PRIV"}) && rig.deps.sessions.LastSeenEntry(t.Context(), sidesHolder).UpdatedAt != 0
					})
					putSnapshotRecord(t, rig.privateRig, publicSnapshot(sidesHolder, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli()))
				}
			}
			later(6 * time.Minute)
			lease := rig.lease(t, sidesRole)
			seen := rig.deps.sessions.LastSeenEntry(t.Context(), sidesHolder).UpdatedAt
			if lease.Holder != nil && lease.Holder.LastSeen != nil {
				seen = *lease.Holder.LastSeen
			}
			if lease.Holder == nil || lease.Holder.Session != sidesHolder || lease.Holder.HolderState == native.HolderLive || seen == 0 {
				t.Fatalf("the service answers the lease %+v (holder %+v), want %s silent, with a last time there or at the listener", lease, lease.Holder, sidesHolder)
			}
			for caller, ask := range rig.services(t) {
				for _, keep := range []bool{false, true} {
					what := fmt.Sprintf("a send by %s with keep %t", caller, keep)
					answer := ask(http.MethodPost, publishRoute, jsonOf(t, map[string]any{
						"topic": contracts.RoleTopicPrefix + sidesRole, "message": "from nobody", "dedupe_key": strings.ReplaceAll(what, " ", "-"), "keep": keep,
					}))
					requireStatus(t, answer, row.status, what)
					var refusal listenerwire.RoleRefusal
					if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
						t.Fatal(err)
					}
					if strings.Contains(answer.Body.String(), sidesHolder) != row.named {
						t.Errorf("%s is answered %s, want the holder named: %t", what, answer.Body, row.named)
					}
					if row.named && strings.Contains(refusal.Error, noSourceSessionNotKept) != keep {
						t.Errorf("%s is answered %s, want it to say that nothing was kept only where the send asks for it", what, answer.Body)
					}
					if row.timed && (refusal.LastSeen == nil || *refusal.LastSeen != seen) {
						t.Errorf("%s is answered %s, want the last time %d", what, answer.Body, seen)
					}
					if !row.timed && (refusal.LastSeen != nil || strings.Contains(answer.Body.String(), strconv.FormatInt(seen, 10)) || row.named && !strings.Contains(refusal.Error, "(last seen unavailable)")) {
						t.Errorf("%s is answered %s, want no time of the holder, and a named holder's called unavailable", what, answer.Body)
					}
				}
			}
		})
	}
}

func TestADaemonsSendThatIsNotKeptIsPassedOnAsTheDaemonsOwn(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	later := rig.serviceOnAClock(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	calls := rig.watchActs(t)
	once := map[string]any{"keep": false}

	if refused := roleRefusalOf(t, "a daemon's send to a role that nobody holds", rig.daemonSends(t, sidesRole, once)); refused.Reason != roles.Unclaimed || refused.Holder != "" {
		t.Errorf("a daemon's send to a role that nobody holds is refused with %+v, want %s", refused, roles.Unclaimed)
	}
	call := testwait.Receive(t, "the daemon's send at the service", calls)
	if who := statedBy(t, call).Delegated; !strings.HasPrefix(call.Subject, native.RoleServicePrefix+native.RoleSendVerb+".") || who == nil || who.Kind != native.RoleCallerDaemon ||
		who.Identity != "infra" || who.Session != "" || who.Scope.Scope != native.RoleScopeNamed || strings.Join(who.Scope.Projects, ",") != "INFRA" {
		t.Errorf("the service got %s of the caller %+v, want a send of the daemon of INFRA", call.Subject, who)
	}

	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	requireHolderTook(t, "a daemon's send to a live holder", rig.daemonSends(t, sidesRole, once))
	if copies := rig.mailOf(t, sidesRole); copies != 1 {
		t.Errorf("after a daemon's send to a live holder the mailbox holds %d copies, want one", copies)
	}

	later(6 * time.Minute)
	requireSilentHolder(t, "a daemon's send to a silent holder", rig.daemonSends(t, sidesRole, once), epoch)
	requireSilentHolder(t, "a daemon's send to a silent holder that names no session", rig.daemonSends(t, sidesRole, map[string]any{"keep": false, "source_session": ""}), epoch)
	if copies := rig.mailOf(t, sidesRole); copies != 1 {
		t.Errorf("after the refused sends the mailbox holds %d copies, want the one that was delivered", copies)
	}
	if t.Failed() {
		t.Logf("the role service: %s", rig.serviceLogs)
	}
}

func roleRefusalOf(t *testing.T, what string, answer *httptest.ResponseRecorder) (refused listenerwire.RoleRefusal) {
	t.Helper()
	requireStatus(t, answer, http.StatusNotFound, what)
	if err := json.Unmarshal(answer.Body.Bytes(), &refused); err != nil {
		t.Fatal(err)
	}
	return refused
}

func (r *sidesRig) sharedSends(t *testing.T, role, key, session string, keep bool) *httptest.ResponseRecorder {
	t.Helper()
	return r.callShared(t, http.MethodPost, publishRoute, jsonOf(t, map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "message": "from nobody", "dedupe_key": key, "source_session": session, "keep": keep,
	}))
}

func requireHolderTook(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, what)
	if !strings.Contains(answer.Body.String(), fmt.Sprintf(`"holder":%q`, sidesHolder)) {
		t.Errorf("%s answered %s, want the holder %s", what, answer.Body, sidesHolder)
	}
}

func requireSilentHolder(t *testing.T, what string, answer *httptest.ResponseRecorder, epoch uint64) {
	t.Helper()
	refused := roleRefusalOf(t, what, answer)
	if refused.Reason != roles.Lapsed || refused.Holder != sidesHolder || string(refused.HolderState) != string(native.HolderUnresponsive) || refused.HolderEpoch != epoch {
		t.Errorf("%s is refused with %+v, want %s with the holder %s, unresponsive, at epoch %d", what, refused, roles.Lapsed, sidesHolder, epoch)
	}
}

func TestASendThatNamesNoSessionAndIsNotKeptHearsWhoHoldsTheRole(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	later := rig.serviceOnAClock(t)
	token := rig.registerAs(t, sidesHolder, "outside@example.com", "", "INFRA", "PRIV")
	sends := func(key, session string, keep bool) *httptest.ResponseRecorder {
		t.Helper()
		return rig.sharedSends(t, sidesRole, key, session, keep)
	}
	requirePrivate := func(what string) {
		t.Helper()
		answer := rig.sharedSends(t, sidesPrivate, what, "", false)
		requireStatus(t, answer, http.StatusForbidden, what)
		if said := answer.Body.String(); strings.Contains(said, "no holder") || strings.Contains(said, sidesHolder) {
			t.Errorf("%s answered %s, want nothing said about a holder", what, said)
		}
	}
	rig.makePrivate(t, "PRIV")
	requirePrivate("a send to a private project's role that nobody holds")
	rig.takes(t, token, sidesHolder, sidesPrivate)
	requirePrivate("a send to a private project's role with a live holder")

	unheld := sends("unheld", "", false)
	if refused := roleRefusalOf(t, "a send to a role that nobody holds", unheld); refused.Reason != roles.Unclaimed || refused.Holder != "" || strings.Contains(refused.Error, "nothing was kept") {
		t.Errorf("a send to a role that nobody holds is refused with %+v, want %s alone", refused, roles.Unclaimed)
	}
	requireFieldRefusal(t, sends("named", "ses_registered_nowhere", false), http.StatusBadRequest, "keep")

	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	requireSilentHolder(t, "a repeat of the refused send, once a session holds the role", sends("unheld", "", false), epoch)
	requireHolderTook(t, "a send to a live holder", sends("held", "", false))

	later(6 * time.Minute)
	requireSilentHolder(t, "a send to a silent holder", sends("silent", "", false), epoch)
	requireSilentHolder(t, "a send to a silent holder that may be kept", sends("silent-kept", "", true), epoch)
	if copies := rig.mailOf(t, sidesRole); copies != 1 {
		t.Errorf("the mailbox holds %d copies, want the one that was delivered", copies)
	}

	rig.atCall(2, func() { rig.stopService(t) })
	requireTryAgain(t, sends("unasked", "", false), "a send whose holder the service no longer names", listenerwire.CodeNotSent, notSentPrefix, "no role service took the call")
	if t.Failed() {
		t.Logf("the role service: %s", rig.serviceLogs)
	}
}

func TestASendThatNamesNoSessionHearsOfNoHolderWhoClaimedForPrivateProjectsAlone(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	later := rig.serviceOnAClock(t)
	token := rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "PRIV")
	rig.makePrivate(t, "PRIV")
	rig.takes(t, token, sidesHolder, sidesRole)
	later(6 * time.Minute)
	answer := rig.sharedSends(t, sidesRole, "hidden-holder", "", false)
	if refused := roleRefusalOf(t, "the send", answer); refused.Reason != roles.Unclaimed || strings.Contains(answer.Body.String(), sidesHolder) {
		t.Errorf("the send is refused with %s, want %s and no holder named", answer.Body, roles.Unclaimed)
	}
	if t.Failed() {
		t.Logf("the role service: %s", rig.serviceLogs)
	}
}

func TestASendThatIsNotKeptIsAnsweredAsSentOnceTheServiceHasStoredIt(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	rig.takes(t, rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "PRIV"), sidesHolder, sidesRole)
	rig.takes(t, rig.register(t, sidesOther, "epoch-1", "INFRA"), sidesOther, sidesFree)
	rig.makePrivate(t, "INFRA")
	later := rig.serviceOnAClock(t)
	sends := func(role, key string, keep bool) *httptest.ResponseRecorder {
		t.Helper()
		return rig.daemonSends(t, role, map[string]any{"dedupe_key": key, "keep": keep})
	}
	requireStored := func(what, role string, answer *httptest.ResponseRecorder, status, copies int) {
		t.Helper()
		requireStatus(t, answer, status, what)
		var sent listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil {
			t.Fatal(err)
		}
		said := answer.Body.String()
		if sent.EventID == "" || sent.Kept != (status == http.StatusAccepted) || sent.Duplicate || strings.Contains(said, sidesHolder) || strings.Contains(said, sidesOther) {
			t.Errorf("%s answered %s, want the stored message's id, kept with a 202 alone, no duplicate and no holder", what, said)
		}
		if held := rig.mailOf(t, role); held != copies {
			t.Errorf("after %s the mailbox holds %d copies, want %d", what, held, copies)
		}
	}
	requireStored("a first send that the live holder may not see", sidesRole, sends(sidesRole, "hidden", false), http.StatusOK, 1)
	requireStored("such a send that may be kept", sidesRole, sends(sidesRole, "hidden-kept", true), http.StatusAccepted, 2)

	first := sends(sidesFree, "answer-lost", false)
	requireStatus(t, first, http.StatusOK, "a send to a live holder")
	if !strings.Contains(first.Body.String(), fmt.Sprintf(`"holder":%q`, sidesOther)) {
		t.Errorf("a send to a live holder answered %s, want the holder %s", first.Body, sidesOther)
	}
	if err := rig.harness.client.JS().PurgeStream("KV_" + bus.RoleOutcomesBucket); err != nil {
		t.Fatal(err)
	}
	later(6 * time.Minute)
	requireStored("the repeat of that send, once its holder is silent", sidesFree, sends(sidesFree, "answer-lost", false), http.StatusOK, 1)
	if t.Failed() {
		t.Logf("the role service: %s", rig.serviceLogs)
	}
}

func TestAnAnswerWhoseReadOfTheServicesHolderFailedNamesTheRoleAlone(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	later := rig.serviceOnAClock(t)
	reader := rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.claimsDirectly(t, sidesHolder, sidesRole)
	later(6 * time.Minute)
	faultSessionReads(t, rig.deps.consumers, rig.harness.sessions, func(key string) error {
		if key == sidesHolder {
			return fmt.Errorf("read session %s from the bucket: no answer", key)
		}
		return nil
	})
	const text = busUnansweredPrefix + ": read the holder session of role " + sidesRole
	requireRoleNamedAlone(t, rig.call(t, http.MethodGet, reader, "/v1/roles/"+sidesRole, ""), http.StatusServiceUnavailable, text, sidesHolder)
	requireRoleNamedAlone(t, rig.sharedSends(t, sidesRole, "unread", "", false), http.StatusServiceUnavailable, text, sidesHolder)
}

func TestAKeepTimeIsRefusedByItsNameForARoleOfTheService(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	before, calls := lastWrites(t, rig.admin), rig.watchCalls(t)
	for _, role := range []string{sidesRole, sidesFree} {
		fields := map[string]any{"topic": contracts.RoleTopicPrefix + role, "source_session": sidesHolder, "message": "for an hour", keepForField: "60m"}
		requireFieldRefusal(t, rig.daemonSends(t, role, map[string]any{keepForField: "60m"}), http.StatusBadRequest, keepForField)
		requireFieldRefusal(t, rig.call(t, http.MethodPost, token, publishRoute, jsonOf(t, fields)), http.StatusForbidden, keepForField)
		requireFieldRefusal(t, rig.callShared(t, http.MethodPost, publishRoute, jsonOf(t, fields)), http.StatusForbidden, keepForField)
		requireFieldRefusal(t, rig.callIdentity(t, listenerTestSubject, http.MethodPost, publishRoute, jsonOf(t, fields)), http.StatusForbidden, keepForField)
	}
	rig.heardNothing(t, "a send with a keep time", calls)
	if after := lastWrites(t, rig.admin); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("the refused sends moved the stores from %v to %v", before, after)
	}
}

func TestTheOptionsThatTheServiceDoesNotKnowWorkAsTodayForARoleOfTheListener(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	first, second := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	kept := func(subject string) bool {
		t.Helper()
		_, err := rig.harness.client.LastStoredMessage(testwait.Context(t), subject)
		if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}

	once := rig.claimRole(t, first, publishRoute, map[string]any{"topic": contracts.RoleTopicPrefix + sidesFree, "source_session": sidesHolder, "message": "now or never", "keep": false})
	requireStatus(t, once, http.StatusNotFound, "a send that is not kept, to a role that nobody holds")
	if !strings.Contains(once.Body.String(), string(roles.Unclaimed)) || kept(bus.KeptRoleSubject(sidesFree)) {
		t.Errorf("a send that is not kept answered %s, and a copy lies in the lane: %t", once.Body, kept(bus.KeptRoleSubject(sidesFree)))
	}
	hour := rig.daemonSends(t, sidesFree, map[string]any{keepForField: "60m"})
	requireStatus(t, hour, http.StatusAccepted, "a daemon's send with a keep time")
	if !kept(bus.KeptRoleForSubject(time.Hour, sidesFree)) {
		t.Errorf("a daemon's send with a keep time answered %s and lies in no lane of an hour", hour.Body)
	}

	requireStatus(t, rig.claimRole(t, first, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "if_claim_revision": 0}), http.StatusOK, "a claim of a role without a record")
	claim := rig.claimAtListener(t, sidesRole)
	requireStatus(t, rig.claimRole(t, second, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole, "if_claim_revision": 0}), http.StatusConflict, "a claim on a revision that is gone")
	if now := rig.claimAtListener(t, sidesRole); now.Revision != claim.Revision || now.HolderSessionID != sidesHolder {
		t.Errorf("a claim on a revision that is gone moved the claim from %+v to %+v", claim, now)
	}
	requireStatus(t, rig.claimRole(t, second, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole, "if_claim_revision": claim.Revision}), http.StatusOK, "a claim on the revision that is there")
	if now := rig.claimAtListener(t, sidesRole); now.HolderSessionID != sidesOther {
		t.Errorf("a claim on the revision that is there left the claim %+v, want %s", now, sidesOther)
	}
}

func TestTheLeaseOfAPassedOnClaimHoldsNoContext(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	passed := rig.storedHolder(t, sidesRole)
	if want := (leaseHolder{session: sidesHolder, process: "epoch-1", principal: passed.principal, epoch: epoch}); passed != want || passed.principal == "" {
		t.Errorf("a claim that is passed on wrote the lease %+v, want %+v with a principal", passed, want)
	}
	if answer := rig.claimsItself(t, sidesHolder, sidesRole, namedScope(sidesPerson, "INFRA"), native.RoleClaimModeSoft, ""); answer.Result != native.RoleClaimResultHeld {
		t.Fatalf("the holder's own claim at the service answered %+v, want its role kept", answer)
	}
	if own := rig.storedHolder(t, sidesRole); own.context == "" {
		t.Fatalf("UNKNOWN: the holder's own claim at the service left no context: %+v", own)
	}
	rig.takes(t, token, sidesHolder, sidesRole)
	if again := rig.storedHolder(t, sidesRole); again != passed {
		t.Errorf("the holder's next claim through the listener left the lease %+v, want %+v", again, passed)
	}
}

func TestACallThatNamesNoSessionTakesAndEndsNoRole(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	epoch := rig.takes(t, token, sidesHolder, sidesRole)
	held, before, service := rig.storedHolder(t, sidesRole), lastWrites(t, rig.admin), rig.deps.sides.service
	for who, caller := range map[string]*roleCaller{
		"nobody":   nil,
		"a daemon": {Kind: native.RoleCallerDaemon, Identity: "infra", Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "daemon:infra"}},
	} {
		for _, role := range []string{"reviewer", "free"} {
			for _, mode := range []string{native.RoleClaimModeSoft, native.RoleClaimModeHard} {
				answer, err := askRoleService(testwait.Context(t), service, native.RoleCallVerbClaim, caller,
					native.RoleClaimRequest{Role: role, Project: "INFRA", ClientInstanceID: "epoch-1", Mode: mode}, native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
				if err != nil || answer.Result != native.RoleClaimResultRefused || answer.Reason != native.RoleClaimRefusalNotAllowed || answer.Holder != nil {
					t.Errorf("a %s claim of %s for %s answered %+v (%v), want it refused", mode, role, who, answer, err)
				}
			}
			answer, err := askRoleService(testwait.Context(t), service, native.RoleCallVerbRelease, caller,
				native.RoleReleaseRequest{HeldRole: native.HeldRole{Role: role, Project: "INFRA", HolderEpoch: epoch}, Mode: native.RoleReleaseModeRelease}, native.EncodeRoleReleaseRequest, native.DecodeRoleEndAnswer)
			if err != nil || answer.Result == native.RoleEndResultDone {
				t.Errorf("a release of %s for %s answered %+v (%v), want it refused", role, who, answer, err)
			}
		}
	}
	if after := lastWrites(t, rig.admin); fmt.Sprint(after) != fmt.Sprint(before) || rig.storedHolder(t, sidesRole) != held {
		t.Errorf("the refused calls moved the stores from %v to %v and the lease from %+v to %+v", before, after, held, rig.storedHolder(t, sidesRole))
	}
}

func TestACallerWhoseRightsSayWhetherItIsAMemberIsServedWithoutThatWord(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	for _, member := range []string{native.TokenMemberFull, native.TokenMemberLimited} {
		t.Run(member, func(t *testing.T) {
			role, session := "INFRA.of-"+member, "ses_rights_"+member
			token := rig.registerAs(t, session, sidesPerson, member, "INFRA")
			calls := rig.watchActs(t)
			rig.takes(t, token, session, role)
			requireStatus(t, rig.publish(t, token, session, role, "rights-"+member), http.StatusOK, "a send")
			requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+role, ""), http.StatusOK, "a lookup")
			requireStatus(t, rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
				"session_id": session, "topics": []string{contracts.RoleTopicPrefix + role}, "client_instance_id": "epoch-1",
			}), http.StatusOK, "a release")
			if now := rig.storedHolder(t, role); now.session != "" {
				t.Errorf("after the release the lease is %+v", now)
			}
			for _, verb := range []string{native.RoleCallVerbRead, native.RoleCallVerbClaim, native.RoleSendVerb, native.RoleCallVerbRead, native.RoleCallVerbRead, native.RoleCallVerbRelease} {
				call := testwait.Receive(t, "the call "+verb, calls)
				if !strings.HasPrefix(call.Subject, native.RoleServicePrefix+verb+".") {
					t.Fatalf("UNKNOWN: the service got %s, and the test waits for a %s", call.Subject, verb)
				}
				if who := statedBy(t, call).Delegated; who == nil || who.Session != session || who.Scope.Member != "" || strings.Contains(string(call.Data)+call.Header.Get(native.RoleAuthorityHeader), "member") {
					t.Errorf("the %s states the caller %+v, want %s and no word on its membership", verb, who, session)
				}
			}
		})
	}
}

func TestNoLineOfTheListenersLogSaysOnWhoseBehalfItCalls(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	rig.deps.delivery.logger = rig.harness.config.logger
	holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, holder, sidesHolder, sidesRole)
	publish := func(session, role string) string {
		return jsonOf(t, map[string]any{"topic": contracts.RoleTopicPrefix + role, "source_session": session, "message": "for the holder"})
	}
	claim := func(session, role string, soft bool) string {
		return jsonOf(t, map[string]any{"session_id": session, "role": role, "soft": soft, "client_instance_id": "epoch-1"})
	}
	rolestoretest.Private(t, rig.admin, "PRIV")
	acts := func(when string, refused int, statuses ...int) {
		t.Helper()
		for i, answer := range []*httptest.ResponseRecorder{
			rig.call(t, http.MethodPost, holder, publishRoute, publish(sidesHolder, sidesRole)),
			rig.call(t, http.MethodGet, holder, "/v1/roles/"+sidesRole, ""),
			rig.call(t, http.MethodPost, other, "/v1/roles/set", claim(sidesOther, sidesRole, true)),
			rig.call(t, http.MethodPost, other, "/v1/roles/set", claim(sidesOther, sidesSecret, false)),
			rig.call(t, http.MethodPost, other, publishRoute, publish(sidesOther, sidesSecret)),
			rig.callIdentity(t, listenerTestSubject, http.MethodPost, publishRoute, publish(sidesHolder, sidesSecret)),
			rig.callIdentity(t, listenerTestSubject, http.MethodPost, "/v1/roles/set", claim(sidesHolder, sidesSecret, false)),
		} {
			want := refused
			if i < len(statuses) {
				want = statuses[i]
			}
			if answer.Code != want {
				t.Errorf("%s the call number %d answered %d %s, want %d", when, i, answer.Code, answer.Body, want)
			}
		}
	}
	acts("while the service runs", http.StatusForbidden, http.StatusOK, http.StatusOK, http.StatusConflict)
	rig.stopService(t)
	acts("while no service runs", http.StatusServiceUnavailable)

	logged := rig.harness.logs.String()
	if lines := logLines(logged, "listener publish"); len(lines) < 6 {
		t.Fatalf("UNKNOWN: the listener's log holds %d lines of the six sends:\n%s", len(lines), logged)
	}
	for _, behalf := range []string{"person:" + sidesPerson, "oidc:" + listenerTestSubject, "on_behalf_of", "OnBehalfOf"} {
		if lines := logLines(logged, behalf); len(lines) != 0 {
			t.Errorf("the listener's log says on whose behalf it calls, %s:\n%s", behalf, strings.Join(lines, ""))
		}
	}
}
