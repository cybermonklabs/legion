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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestASendWhoseRoleChangesItsSideBetweenTwoTriesHearsItAtOnce(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	sender := rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	tries := 0
	rig.deps.delivery.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep) (func() (bus.StoredAck, error), error) {
		tries++
		rig.loseKeys()
		return nil, natsgo.ErrTimeout
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.publish(t, sender, sidesOther, sidesRole, "changes-sides") }()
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

func TestAMessageThatTheServiceKeepsIsAnsweredWithoutAReasonThatItDidNotGive(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesOther, "epoch-1", "INFRA")
	answer := rig.publish(t, token, sidesOther, sidesRole, "waits")
	requireStatus(t, answer, http.StatusAccepted, "a send to a role of the service that nobody holds")
	var kept map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil {
		t.Fatal(err)
	}
	if kept["kept"] != true {
		t.Errorf("the send answered %s, want that the message is kept", answer.Body)
	}
	for _, field := range []string{"kept_reason", "holder", "holder_state"} {
		if said, is := kept[field]; is {
			t.Errorf("the answer says %s %v, which the service did not say: %s", field, said, answer.Body)
		}
	}
}

func TestALookupOfARoleOfTheServiceGoesByWhatTheServiceSaysOfItsHolder(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		rest               roles.Group
		broken, unanswered bool
		status             int
	}{
		"the listener, and a broken registration":      {onListener(), true, false, http.StatusNotFound},
		"the service, and a broken registration":       {onService(), true, false, http.StatusOK},
		"the service, and a registration":              {onService(), false, false, http.StatusOK},
		"the service, and registrations that are away": {onService(), true, true, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), row.rest)
			token, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			epoch := rig.takes(t, token, sidesHolder, sidesRole)
			if row.broken {
				if _, err := rig.harness.client.JS().Publish("$KV."+bus.SessionBucket+"."+sidesHolder, []byte(`{"broken`)); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the listener to see the broken registration", func() bool {
					entry, err := rig.deps.sessions.Get(sidesHolder)
					return err != nil || entry.SessionID == ""
				})
			}
			seen := time.Now().Add(-7 * time.Second).UnixMilli()
			if row.rest.Side == roles.GroupService {
				rig.stopService(t)
				end := rig.answersInPlaceOfTheService(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch, Holder: &native.RoleLeaseHolder{
					Session: sidesHolder, ClientInstanceID: "epoch-1", HolderState: native.HolderLive, LastSeen: &seen,
				}}, native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
				defer end()
			}
			if row.unanswered {
				if err := rig.harness.client.JS().DeleteStream("KV_" + bus.SessionBucket); err != nil {
					t.Fatal(err)
				}
			}
			answer := rig.call(t, http.MethodGet, other, "/v1/roles/"+sidesRole, "")
			requireStatus(t, answer, row.status, "the lookup")
			if row.status != http.StatusOK {
				return
			}
			var held listenerwire.RoleHolder
			if err := json.Unmarshal(answer.Body.Bytes(), &held); err != nil {
				t.Fatal(err)
			}
			if held.Holder != sidesHolder || held.LastSeen == nil || *held.LastSeen != seen {
				t.Errorf("the lookup answers %s, want %s, seen at %d", answer.Body, sidesHolder, seen)
			}
		})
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
