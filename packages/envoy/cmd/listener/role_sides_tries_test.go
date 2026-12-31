//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestASendWhoseRoleChangesItsSideBetweenTwoTriesHearsItAtOnce(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	tries := 0
	rig.deps.delivery.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep) (func() (bus.StoredAck, error), error) {
		tries++
		rig.loseKeys()
		return nil, natsgo.ErrTimeout
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.publish(t, token, sidesHolder, sidesRole, "changes-sides") }()
	answer := testwait.Receive(t, "the send to end before its window does", answered)
	requireStatus(t, answer, http.StatusServiceUnavailable, "a send whose first try got no answer and whose role nobody can judge since")
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeMaybeStored {
		t.Errorf("the send answered %s, want that the first try may have stored it", answer.Body)
	}
	if tries != 1 {
		t.Errorf("the send was tried %d times, want once", tries)
	}
}

func TestAKeepAsksWhoServesTheRoleBeforeEachTry(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	tries, stub := 0, *rig.deps.delivery
	stub.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		tries++
		rig.loseKeys()
		return bus.StoredAck{}, bus.ErrDuplicateInProcess
	}
	_, err := keepRoleMessage(stub.keepsWhereServed(sidesRole), sidesRole, passEnvelope(sidesRole, "agent", sidesOther, "kept-tries", "a text"), bus.Keep{})
	if away, is := awayOf(err); !is || away.why != roleKeyUnread {
		t.Errorf("the keep ended with %v, want that nobody can say who serves the role", err)
	}
	if tries != 1 {
		t.Errorf("the keep was tried %d times, want once", tries)
	}
}

func TestATakeoverThatNobodyCanJudgeStaysDuePastItsTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rest roles.Group
		lost bool
	}{{"moving", movingFrom(roles.GroupListener), false}, {"unread", onListener(), true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), row.rest)
			ctx, cfg := testwait.Context(t), *rig.deps.delivery
			subject := bus.TakeoverSubject(sidesRole, sidesHolder, "one")
			record := bus.TakeoverRecord{Role: sidesRole, Previous: sidesHolder, ClaimedAt: time.Now().Add(-2 * takeoverRecordLife).UnixMilli()}
			if err := cfg.client.WriteTakeoverRecord(ctx, subject, record); err != nil {
				t.Fatal(err)
			}
			keepOneFor(t, rig, sidesHolder)
			records, err := cfg.client.TakeoverRecords(ctx, sidesRole)
			if err != nil || len(records) != 1 {
				t.Fatalf("UNKNOWN: the take-over records of %s are %+v: %v", sidesRole, records, err)
			}
			if row.lost {
				rig.loseKeys()
			}
			if _, err := runTakeoverPass(ctx, cfg, records[0]); err == nil {
				t.Error("the pass ended without an error, though nobody can say who serves the role")
			}
			after, err := cfg.client.TakeoverRecords(ctx, sidesRole)
			if err != nil || len(after) != 1 || after[0].Record.Finished || after[0].Sequence != records[0].Sequence {
				t.Errorf("after the pass the records are %+v: %v, want the one from before, unfinished", after, err)
			}
		})
	}
}

func keepOneFor(t *testing.T, rig *sidesRig, session string) {
	t.Helper()
	body, err := json.Marshal(passEnvelope(sidesRole, "agent", sidesOther, "for-the-predecessor", "a text"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(session), body); err != nil {
		t.Fatal(err)
	}
}

func TestAMessageThatTheServiceKeepsNamesTheHolderThatItWaitsFor(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.stopService(t)
	encoded, err := native.EncodeRoleSendAnswer(native.RoleSendAnswer{
		PublicationID: "waits", Outcome: native.RoleSendOutcomeStored, EventID: "01a2c000-0000-7000-8000-000000000001",
		Holder: &native.RoleSendHolder{Session: sidesOther, Process: "epoch-1", HolderEpoch: 7, HolderState: string(native.HolderUnresponsive)},
	})
	if err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, rig.url)
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe(native.RoleServicePrefix+native.RoleSendVerb+".listener.>", func(call *natsgo.Msg) { _ = call.Respond(encoded) }); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	answer := rig.publish(t, token, sidesHolder, sidesRole, "waits")
	requireStatus(t, answer, http.StatusAccepted, "a send that the service keeps")
	var kept listenerwire.PublishResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil {
		t.Fatal(err)
	}
	if !kept.Kept || kept.KeptReason != roles.Lapsed || kept.Holder != sidesOther || string(kept.HolderState) != string(native.HolderUnresponsive) {
		t.Errorf("the kept send answered %s, want the silent holder %s and the reason", answer.Body, sidesOther)
	}
}

func TestALookupWhoseHoldersRegistrationCannotBeReadAnswersTheSameOnBothSides(t *testing.T) {
	t.Parallel()
	statuses := map[string]int{}
	for name, rest := range map[string]roles.Group{"listener": onListener(), "service": onService()} {
		rig := newSidesRig(t, onListener(sidesSmall), rest)
		token, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
		rig.takes(t, token, sidesHolder, sidesRole)
		if _, err := rig.harness.client.JS().Publish("$KV."+bus.SessionBucket+"."+sidesHolder, []byte(`{"broken`)); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the listener to see the broken registration", func() bool {
			entry, err := rig.deps.sessions.Get(sidesHolder)
			return err != nil || entry.SessionID == ""
		})
		answer := rig.call(t, http.MethodGet, other, "/v1/roles/"+sidesRole, "")
		statuses[name] = answer.Code
		t.Logf("%s: %d %s", name, answer.Code, answer.Body)
	}
	if statuses["listener"] != statuses["service"] {
		t.Errorf("the lookup answers %v, want one status", statuses)
	}
}

func TestACallWhoseCallerNoLongerWaitsIsNotSent(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	name, err := contracts.RoleClaimOf(sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	calls := rig.watchCalls(t)
	over, end := context.WithCancel(t.Context())
	end()
	caller := roleCaller{Kind: native.RoleCallerSession, Identity: sidesHolder, Session: sidesHolder, Scope: publicScope(native.RoleUnverified)}
	if _, err := rig.deps.sides.service.holder(over, &caller, name); !errors.Is(err, errRoleServiceAbsent) {
		t.Errorf("the late call ended with %v, want that no service took it", err)
	}
	if _, err := rig.deps.sides.service.holder(testwait.Context(t), &caller, name); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the call whose caller waits", calls)
	if len(calls) != 0 {
		t.Errorf("the late call went out: %s", (<-calls).Subject)
	}
}
