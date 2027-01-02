package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func questionRig(t *testing.T) (*passRig, *rolePass) {
	t.Helper()
	rig := newPassRig(t)
	question := newRoleQuestion(rig.deps, newRoleQuestionGauge(rig.met), rig.pass.requests, rig.harness.config.logger)
	if err := question.subscribe(); err != nil {
		t.Fatalf("subscribe the questions beside the sends: %v", err)
	}
	t.Cleanup(func() {
		question.drain()
		if !question.await(testwait.Context(t)) {
			t.Error("the questions did not finish")
		}
	})
	return rig, question
}

func askRoleQuestion(t *testing.T, conn *nats.Conn, question native.RolePassRead) native.RoleLeaseRead {
	t.Helper()
	body, err := native.EncodeRolePassRead(question)
	if err != nil {
		t.Fatalf("encode the question: %v", err)
	}
	return askRoleQuestionBody(t, conn, body)
}

func askRoleQuestionBody(t *testing.T, conn *nats.Conn, body []byte) native.RoleLeaseRead {
	t.Helper()
	message, err := conn.RequestWithContext(testwait.Context(t), native.RolePassReadSubject, body)
	if err != nil {
		t.Fatalf("ask who holds a role: %v", err)
	}
	answer, err := native.DecodeRoleLeaseRead(message.Data)
	if err != nil {
		t.Fatalf("read the answer %s: %v", message.Data, err)
	}
	return answer
}

func TestARoleQuestionAnswersTheSameHolderAsTheListenersOwnRoute(t *testing.T) {
	t.Parallel()
	for _, by := range []native.VerifiedDelegatedCaller{passDaemon("INFRA"), passDispatch()} {
		t.Run(by.Kind, func(t *testing.T) {
			rig, _ := questionRig(t)
			question := native.RolePassRead{Role: passRole, Project: "INFRA", Caller: by}
			if answer := askRoleQuestion(t, rig.service, question); answer.Result != native.LeaseResultNoLease {
				t.Fatalf("an unclaimed role: %+v", answer)
			}
			rig.claimed(t, passHolder, passRole, "INFRA")
			for _, silent := range []bool{false, true} {
				if silent {
					rig.goesSilent()
				}
				answer := askRoleQuestion(t, rig.service, question)
				route := rig.call(t, http.MethodGet, rig.token, "/v1/roles/"+passRole, "")
				var own struct {
					Holder      string `json:"holder"`
					HolderState string `json:"holder_state"`
					HolderEpoch uint64 `json:"holder_epoch"`
				}
				if err := json.Unmarshal(route.Body.Bytes(), &own); err != nil {
					t.Fatal(err)
				}
				if answer.Result != native.LeaseResultLease || answer.Holder == nil || answer.Holder.Session != own.Holder || string(answer.Holder.HolderState) != own.HolderState || answer.HolderEpoch != own.HolderEpoch || own.Holder != passHolder {
					t.Fatalf("silent %t: the question answered %+v, holder %+v; own route %d %s", silent, answer, answer.Holder, route.Code, route.Body.String())
				}
			}
		})
	}
}

func TestAnUnreadableClaimNeverSaysNobodyHoldsTheRole(t *testing.T) {
	t.Parallel()
	rig, _ := questionRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	setRegistryRoleKV(t, rig.deps.registry, bucketThatFails{KeyValue: registryRoleKV(t, rig.deps.registry), err: errors.New("the leader did not answer")})
	answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()})
	if answer.Result != native.LeaseResultUnavailable || answer.RetryAfterMs == 0 || answer.Holder != nil {
		t.Fatalf("an unreadable claim answered %+v, want unavailable and a retry", answer)
	}
}

func TestARoleQuestionReadsTheClaimLeaderAndNotTheListenersCopy(t *testing.T) {
	t.Parallel()
	rig, _ := questionRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	bucket := registryRoleKV(t, rig.deps.registry)
	key := passRole
	stale, err := bucket.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	rig.released(t, passHolder, passRole)
	rig.claimed(t, passOther, passRole, "INFRA")
	copy := &staleClaimKV{KeyValue: bucket, role: key}
	copy.fallBehind(stale)
	setRegistryRoleKV(t, rig.deps.registry, copy)
	if held, err := rig.deps.registry.RoleClaim(context.Background(), key); err != nil || held.HolderSessionID != passHolder {
		t.Fatalf("the stale-copy control names %+v (%v), want %s", held, err, passHolder)
	}
	answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()})
	if answer.Holder == nil || answer.Holder.Session != passOther {
		t.Fatalf("the question followed the stale copy: %+v, holder %+v", answer, answer.Holder)
	}
}

func TestARoleQuestionKeepsTheCallersProjectAndSessionVisibility(t *testing.T) {
	t.Parallel()
	rig, _ := questionRig(t)
	rig.makePrivate(t, "INFRA")
	rig.claimed(t, passHolder, passRole, "INFRA")
	readOnly := passSession(passSender, "INFRA")
	readOnly.Scope.ReadOnly = true
	operator := native.VerifiedDelegatedCaller{Kind: native.RoleCallerOperator, Identity: "operator",
		Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "operator:operator"}}
	noRights := passSession(passSender, "INFRA")
	noRights.Scope.Scope = native.RoleScopeNone
	for _, row := range []struct {
		caller native.VerifiedDelegatedCaller
		want   native.LeaseResult
	}{
		{passDaemon("OTHER"), native.LeaseResultNotAllowed},
		{passSession(passSender, "OTHER"), native.LeaseResultNotAllowed},
		{passSession(passSender, "INFRA"), native.LeaseResultLease},
		{readOnly, native.LeaseResultLease},
		{operator, native.LeaseResultNotAllowed},
		{noRights, native.LeaseResultNotAllowed},
		{passDispatch(), native.LeaseResultLease},
	} {
		answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: row.caller})
		if answer.Result != row.want {
			t.Fatalf("%s with %v: %+v, want %s", row.caller.Kind, row.caller.Scope.Projects, answer, row.want)
		}
	}
}

func TestARoleQuestionDoesNotShowAHolderFromAnotherPrivateProject(t *testing.T) {
	t.Parallel()
	rig, _ := questionRig(t)
	rig.makePrivate(t, "PRIV")
	rig.claimed(t, passHolder, passRole, "INFRA")
	requireStatus(t, rig.subscribe(t, rig.personToken(passHolder, "PRIV"), passHolder), http.StatusOK, "the holder's private registration")
	entry, err := rig.deps.sessions.Get(passHolder)
	if err != nil {
		t.Fatal(err)
	}
	// The holder's time is judged by the projects its registration names, PRIV: INFRA's daemon may
	// know the holder and is told no time of it; Dispatch, from which nothing is hidden, is told it.
	for _, row := range []struct {
		caller native.VerifiedDelegatedCaller
		want   native.LeaseResult
		timed  bool
	}{
		{passSession(passSender, "INFRA"), native.LeaseResultNoLease, false},
		{passDaemon("INFRA"), native.LeaseResultLease, false},
		{passDispatch(), native.LeaseResultLease, true},
	} {
		answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: row.caller})
		if answer.Result != row.want || answer.Result == native.LeaseResultNoLease && (answer.Holder != nil || answer.HolderEpoch != 0) {
			t.Fatalf("%s's visibility answered %+v, want %s", row.caller.Kind, answer, row.want)
		}
		var want *int64
		if row.timed {
			want = &entry.UpdatedAt
		}
		if answer.Holder != nil && answeredTime(answer.Holder.LastSeen) != answeredTime(want) {
			t.Errorf("%s was answered last_seen %s, want %s", row.caller.Kind, answeredTime(answer.Holder.LastSeen), answeredTime(want))
		}
	}
}

// A role question answers the holder's last_seen from its known-session record alone, judged by that
// record's projects for every caller, a project's daemon and the holder itself too. While the record
// that a stop under PRIV left is current, a caller without PRIV is told no time of it, whether or not
// it may know the holder; the holder asking with a token that no longer names PRIV is still told its
// hold and epoch. Once a public record replaced it, every caller is answered the public record's time
// and none the private stop's.
func TestARoleQuestionAnswersTheTimeOfTheHoldersKnownRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		caller native.VerifiedDelegatedCaller
		also   string
		holder bool // the caller is told the holder while the stop's record is current
		shown  bool // the caller is told the stop's time while the stop's record is current
	}{
		{"session_without_PRIV", passSession(passSender, "INFRA"), "", false, false},
		{"session_names_PRIV", passSession(passSender, "INFRA", "PRIV"), "", true, true},
		{"session_names_PRIV_and_not_the_private_PRIW", passSession(passSender, "INFRA", "PRIV"), "PRIW", true, true},
		{"Dispatch", passDispatch(), "", true, true},
		{"daemon_of_the_roles_project", passDaemon("INFRA"), "", true, false},
		{"the_holder_itself_without_PRIV", passSession(passHolder, "INFRA"), "", true, false},
	} {
		for _, replaced := range []bool{false, true} {
			record := "stops_record_current"
			if replaced {
				record = "public_record_replaced_it"
			}
			t.Run(row.name+"/"+record, func(t *testing.T) {
				t.Parallel()
				rig, _ := questionRig(t)
				rig.makePrivate(t, "PRIV")
				if row.also != "" {
					rig.makePrivate(t, row.also)
				}
				rig.claimed(t, passHolder, passRole, "INFRA")
				rig.harness.sessionClock.Advance(time.Minute)
				stopped := stopUnderPRIVWith(t, rig.privateRig, rig.personToken(passHolder, "PRIV"), passHolder)
				holder, want := row.holder, int64(0)
				if row.shown {
					want = stopped.LastSeen
				}
				if replaced {
					public := publicSnapshot(passHolder, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli())
					putSnapshotRecord(t, rig.privateRig, public)
					if stopped.LastSeen == public.LastSeen {
						t.Fatalf("UNKNOWN: the stop's record and the public record both name last_seen %d, so no answer tells them apart", public.LastSeen)
					}
					holder, want = true, public.LastSeen
				}
				answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: row.caller})
				if !holder {
					if answer.Result != native.LeaseResultNoLease || answer.Holder != nil || answer.HolderEpoch != 0 {
						t.Fatalf("the question answered %+v, holder %+v; want no lease: the holder's record names only PRIV", answer, answer.Holder)
					}
					return
				}
				if answer.Result != native.LeaseResultLease || answer.Holder == nil || answer.Holder.Session != passHolder {
					t.Fatalf("the question answered %+v, want the lease of %s, so its time is not under test", answer, passHolder)
				}
				var lastSeen int64
				if answer.Holder.LastSeen != nil {
					lastSeen = *answer.Holder.LastSeen
				}
				if lastSeen != want {
					t.Errorf("the question answered last_seen %d, want %d (the stop under PRIV left %d)", lastSeen, want, stopped.LastSeen)
				}
			})
		}
	}
}

func TestARoleQuestionLetsTheHolderReadItsEpochToReleaseTheRole(t *testing.T) {
	t.Parallel()
	rig, _ := questionRig(t)
	rig.makePrivate(t, "INFRA")
	rig.claimed(t, passHolder, passRole, "INFRA")
	answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passSession(passHolder, "OTHER")})
	if answer.Result != native.LeaseResultLease || answer.Holder == nil || answer.Holder.Session != passHolder || answer.HolderEpoch == 0 {
		t.Fatalf("the holder could not read the epoch needed to release its role: %+v", answer)
	}
}

func TestAnUnreadableHolderNeverSaysNobodyHoldsTheRole(t *testing.T) {
	t.Parallel()
	rig, _ := questionRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	faultSessionReads(t, rig.deps.consumers, rig.deps.sessions, func(key string) error {
		if key == passHolder {
			return errors.New("the holder's leader did not answer")
		}
		return nil
	})
	answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()})
	if answer.Result != native.LeaseResultUnavailable || answer.RetryAfterMs == 0 || answer.Holder != nil {
		t.Fatalf("an unreadable holder answered %+v", answer)
	}
}

func TestARoleQuestionReadsTheSessionLeaderEvenWhileItsCopyIsLive(t *testing.T) {
	t.Parallel()
	rig, _ := questionRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	_, state := rig.deps.sessions.Lookup(passHolder)
	if state != session.Live {
		t.Fatalf("the cached control is %s, want live", state)
	}
	js, err := rig.service.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := bucket.Get(passHolder)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatal(err)
	}
	record["updated_at"], err = json.Marshal(rig.deps.clk().Now().Add(-session.LiveWindow - time.Second).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	rig.deps.sessions.StopWatch()
	if _, err := bucket.Put(passHolder, body); err != nil {
		t.Fatal(err)
	}
	if _, state := rig.deps.sessions.Lookup(passHolder); state != session.Live {
		t.Fatalf("the local copy caught up, so the leader read is not under test: %s", state)
	}
	answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()})
	if answer.Holder == nil || answer.Holder.HolderState != native.HolderUnresponsive {
		t.Fatalf("the question followed the live cached session: %+v, holder %+v", answer, answer.Holder)
	}
}

type questionReadWait struct {
	nats.KeyValue
	began chan context.Context
}

func (kv questionReadWait) NewestFromLeader(ctx context.Context, _ string) (nats.KeyValueEntry, error) {
	kv.began <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestARoleQuestionFinishesWithinItsReadBudget(t *testing.T) {
	t.Parallel()
	rig, question := questionRig(t)
	clk := clocktest.New(time.Now())
	question.deps.clock = clk
	began := make(chan context.Context, 1)
	setRegistryRoleKV(t, rig.deps.registry, questionReadWait{KeyValue: registryRoleKV(t, rig.deps.registry), began: began})
	body, err := native.EncodeRolePassRead(native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()})
	if err != nil {
		t.Fatal(err)
	}
	replied := make(chan *nats.Msg, 1)
	failed := make(chan error, 1)
	go func() {
		msg, err := rig.service.RequestWithContext(testwait.Context(t), native.RolePassReadSubject, body)
		if err != nil {
			failed <- err
			return
		}
		replied <- msg
	}()
	testwait.Receive(t, "the question's leader read", began)
	clk.AwaitArmedAt(t, "the question's read budget", clk.Now().Add(listenerSendRequestBudget))
	clk.Advance(listenerSendRequestBudget)
	select {
	case msg := <-replied:
		answer, err := native.DecodeRoleLeaseRead(msg.Data)
		if err != nil || answer.Result != native.LeaseResultUnavailable {
			t.Fatalf("the bounded read answered %+v (%v)", answer, err)
		}
	case err := <-failed:
		t.Fatal(err)
	case <-testwait.Context(t).Done():
		t.Fatal("the question outlived its read budget")
	}
}

func TestARoleQuestionWithNoStoresIsUnavailable(t *testing.T) {
	t.Parallel()
	question := native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()}
	for _, deps := range []*listenerDeps{nil, {}, {registry: &store.Registry{}}} {
		if _, err := whoHolds(t.Context(), deps, question); err == nil {
			t.Fatal("missing stores answered as a successful read")
		}
	}
}

func TestARoleQuestionRefusesWrongInputAndBusyOrStoppingListeners(t *testing.T) {
	t.Parallel()
	rig, question := questionRig(t)
	for _, body := range [][]byte{nil, []byte(`{"protocol":2}`), []byte(`{"protocol":1,"role":"*"}`)} {
		if answer := askRoleQuestionBody(t, rig.service, body); answer.Result != native.LeaseResultUnavailable || answer.RetryAfterMs == 0 {
			t.Fatalf("wrong input %q answered %+v", body, answer)
		}
	}
	for range cap(question.slots) {
		question.slots <- struct{}{}
	}
	request := native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()}
	if answer := askRoleQuestion(t, rig.service, request); answer.Result != native.LeaseResultUnavailable {
		t.Fatalf("a full listener answered %+v", answer)
	}
	if answer, err := rig.ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusBadRequest {
		t.Fatalf("a full question queue held the independent send queue: %+v (%v)", answer, err)
	}
	for range cap(question.slots) {
		<-question.slots
	}
	for range cap(rig.pass.slots) {
		rig.pass.slots <- struct{}{}
	}
	if answer := askRoleQuestion(t, rig.service, request); answer.Result != native.LeaseResultNoLease {
		t.Fatalf("a full send queue held the independent question queue: %+v", answer)
	}
	for range cap(rig.pass.slots) {
		<-rig.pass.slots
	}
	question.running.CloseAdmission()
	if answer := askRoleQuestion(t, rig.service, request); answer.Result != native.LeaseResultUnavailable {
		t.Fatalf("a stopping listener answered %+v", answer)
	}
}

func TestARoleQuestionUsesNoOtherReplyInbox(t *testing.T) {
	t.Parallel()
	_, question := questionRig(t)
	message := &nats.Msg{Subject: native.RolePassReadSubject, Reply: "_INBOX_envoy.dispatch.somebody.roles.reply", Data: []byte(`{}`)}
	question.take(message)
	if len(question.slots) != 0 {
		t.Fatal("a foreign reply inbox took a serving slot")
	}
}
