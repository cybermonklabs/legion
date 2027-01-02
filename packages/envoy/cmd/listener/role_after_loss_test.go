//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func (r *sidesRig) losesTheLease(t *testing.T, noted time.Time) {
	t.Helper()
	role, err := rolelease.ParseRole(sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	js, err := r.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	r.stopService(t)
	if err := js.PurgeStream("KV_"+bus.RoleLeasesBucket, &natsgo.StreamPurgeRequest{Subject: "$KV." + bus.RoleLeasesBucket + "." + role.Key()}); err != nil {
		t.Fatalf("delete the lease: %v", err)
	}
	rest := onService()
	rest.LeasesLostAt = noted
	r.serve(t, onListener(sidesSmall), rest)
	r.startService(t)
}

func (r *sidesRig) beats(t *testing.T, token string, epoch uint64) *httptest.ResponseRecorder {
	t.Helper()
	return r.claimRole(t, token, "/v1/interests/subscribe", map[string]any{
		"session_id": sidesHolder, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "holder_epochs": map[string]uint64{sidesRole: epoch},
	})
}

func requireNamesItsRole(t *testing.T, answer *httptest.ResponseRecorder, when string) {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, "the heartbeat "+when)
	var told listenerwire.SubscribeResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &told); err != nil {
		t.Fatal(err)
	}
	if len(told.RoleRefusals) != 0 || !slices.Contains(told.Interest.Topics, contracts.RoleTopicPrefix+sidesRole) {
		t.Errorf("the heartbeat %s is answered %s, want the role named and no refusal", when, answer.Body)
	}
}

func TestAHeartbeatClaimsItsRoleAgainOnlyAfterANotedLossAndOnlyWhereNobodyHeldItSince(t *testing.T) {
	t.Parallel()
	const hidden = "ses_sides_hidden"
	takes := func(t *testing.T, rig *sidesRig, other string) { rig.takes(t, other, sidesOther, sidesRole) }
	for _, row := range []struct {
		name  string
		lost  time.Duration
		since func(t *testing.T, rig *sidesRig, other string)
		holds string

		asksAgain bool
	}{
		{"a minute after the loss", time.Minute, nil, sidesHolder, false},
		{"an hour before the 72 hours are over", rolelease.CopyAge - time.Hour, nil, sidesHolder, false},
		{"an hour after the 72 hours", rolelease.CopyAge + time.Hour, nil, "", false},
		{"after a loss that nobody noted", 0, nil, "", false},
		{"while another session holds the role", time.Minute, takes, sidesOther, false},
		{"after another session has held the role", time.Minute, func(t *testing.T, rig *sidesRig, other string) {
			takes(t, rig, other)
			requireStatus(t, rig.release(t, other, sidesOther, "epoch-1", sidesRole), http.StatusOK, "the other session's release")
		}, "", false},
		{"while a session that it may not see holds the role", time.Minute, func(t *testing.T, rig *sidesRig, _ string) {
			rig.takes(t, rig.register(t, hidden, "epoch-1", "PRIV"), hidden, sidesRole)
			rig.makePrivate(t, "PRIV")
		}, hidden, true},
		{"as another session claims the role", time.Minute, func(t *testing.T, rig *sidesRig, _ string) {
			rig.atCall(2, func() { rig.claimsDirectly(t, sidesOther, sidesRole) })
		}, sidesOther, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			before := rig.takes(t, token, sidesHolder, sidesRole)
			noted := time.Time{}
			if row.lost != 0 {
				noted = time.Now().Add(-row.lost)
			}
			rig.losesTheLease(t, noted)
			if row.since != nil {
				row.since(t, rig, other)
			}
			requireNamesItsRole(t, rig.beats(t, token, before), row.name)
			held := rig.storedHolder(t, sidesRole)
			if held.session != row.holds || row.holds == sidesHolder && (held.process != "epoch-1" || held.epoch <= before) {
				t.Errorf("after the heartbeat the lease is %+v, want the holder %q, and for the session itself its process with an epoch after %d\n%s", held, row.holds, before, rig.serviceLogs)
			}
			asked := false
			rig.atCall(1, func() { asked = true })
			requireNamesItsRole(t, rig.beats(t, token, before), "after that, "+row.name)
			if again := rig.storedHolder(t, sidesRole); again != held {
				t.Errorf("after the next heartbeat the lease is %+v, want it as before, %+v", again, held)
			}
			if asked != row.asksAgain {
				t.Errorf("the next heartbeat asks the role service about the lease: %t, want %t", asked, row.asksAgain)
			}
		})
	}
}

func TestAHeartbeatRightAfterALossLeavesTheRoleToTheNextOne(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	before := rig.takes(t, token, sidesHolder, sidesRole)
	const slowMachine = time.Minute
	rig.losesTheLease(t, time.Now().Add(slowMachine))
	later := rig.serviceOnAClock(t)
	requireNamesItsRole(t, rig.beats(t, token, before), "right after the loss")
	if held := rig.storedHolder(t, sidesRole); held.epoch != 0 {
		t.Errorf("right after the loss the lease is %+v, want none for 30 seconds", held)
	}
	later(slowMachine + 31*time.Second)
	requireNamesItsRole(t, rig.beats(t, token, before), "31 seconds later")
	if held := rig.storedHolder(t, sidesRole); held.session != sidesHolder {
		t.Errorf("31 seconds later the lease is %+v, want %s\n%s", held, sidesHolder, rig.serviceLogs)
	}
}

func TestALeaseFromBeforeTheLossDoesNotEndTheQuestionsAboutItsRole(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	before := rig.takes(t, token, sidesHolder, sidesRole)
	noted := time.Now().Add(time.Second)
	rest := onService()
	rest.LeasesLostAt = noted
	rig.serve(t, onListener(sidesSmall), rest)
	asked := false
	restore := rig.atCall(1, func() { asked = true })
	requireNamesItsRole(t, rig.beats(t, token, before), "while the old lease can still be read")
	restore()
	if !asked {
		t.Fatal("UNKNOWN: the heartbeat asked nothing about the old lease, so this tests nothing")
	}
	rig.losesTheLease(t, noted)
	rig.serviceOnAClock(t)(32 * time.Second)
	requireNamesItsRole(t, rig.beats(t, token, before), "once the old lease is gone")
	if held := rig.storedHolder(t, sidesRole); held.session != sidesHolder || held.epoch <= before {
		t.Errorf("once the old lease is gone the lease is %+v, want %s with an epoch after %d\n%s", held, sidesHolder, before, rig.serviceLogs)
	}
}

func TestAHeartbeatAfterALossWaitsASecondAtMostForASilentRoleService(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	before := rig.takes(t, token, sidesHolder, sidesRole)
	rig.losesTheLease(t, time.Now().Add(-time.Minute))
	rig.stopService(t)
	asked := make(chan *natsgo.Msg, 8)
	if _, err := rig.admin.ChanSubscribe(native.RoleServicePrefix+"*.listener.>", asked); err != nil {
		t.Fatal(err)
	}
	if err := rig.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.beats(t, token, before) }()
	testwait.Receive(t, "the question to the silent service", asked)
	rig.harness.sessionClock.Advance(roleHolderAskWait)
	requireNamesItsRole(t, testwait.Receive(t, "the heartbeat's answer once the second is over", answered), "while the service is silent")
}

func TestAnOldClaimAtTheListenerNamesNoRoleToClaimAgain(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.register(t, sidesOther, "epoch-1", "INFRA")
	before := rig.takes(t, token, sidesHolder, sidesRole)
	rig.movesToTheService(t, false)
	if _, err := rig.deps.registry.FollowRole(testwait.Context(t), sidesOther, "test-machine", sidesRole, sidesHolder, nil); err != nil {
		t.Fatal(err)
	}
	rig.losesTheLease(t, time.Now().Add(-time.Minute))
	requireStatus(t, rig.beats(t, token, before), http.StatusOK, "the heartbeat")
	if !slices.Contains(rig.deps.registry.CopiedRoles(sidesHolder), sidesRole) {
		t.Fatalf("UNKNOWN: the listener keeps no claim of %s by %s any more, so this tests nothing", sidesRole, sidesHolder)
	}
	if held := rig.storedHolder(t, sidesRole); held.epoch != 0 {
		t.Errorf("the lease is %+v, want none: the session's registration no longer names the role", held)
	}
}

func TestAReleaseWithAnEpochFromBeforeTheLossFreesTheRoleOfTheSameProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		process string
		noted   bool
		states  func(before, held uint64) uint64
		freed   bool
	}{
		{"with the epoch from before the loss", "epoch-1", true, func(before, _ uint64) uint64 { return before }, true},
		{"with that epoch, from another process", "epoch-9", true, func(before, _ uint64) uint64 { return before }, false},
		{"with that epoch, from a process that it does not name", "", true, func(before, _ uint64) uint64 { return before }, false},
		{"with an older epoch from after the loss", "epoch-1", true, func(_, held uint64) uint64 { return held - 1 }, false},
		{"with an older epoch where nobody noted a loss", "epoch-1", false, func(before, _ uint64) uint64 { return before }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			before := rig.takes(t, token, sidesHolder, sidesRole)
			if row.noted {
				rig.losesTheLease(t, time.Now().Add(time.Second))
				rig.serviceOnAClock(t)(32 * time.Second)
				requireNamesItsRole(t, rig.beats(t, token, before), "after the loss")
			} else {
				requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1", sidesRole), http.StatusOK, "the first release")
				rig.takes(t, token, sidesHolder, sidesRole)
			}
			held := rig.storedHolder(t, sidesRole)
			if held.session != sidesHolder || held.epoch <= before {
				t.Fatalf("UNKNOWN: before the release the lease is %+v, want %s with an epoch after %d", held, sidesHolder, before)
			}
			requireStatus(t, rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
				"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + sidesRole}, "client_instance_id": row.process,
				"holder_epochs": map[string]uint64{sidesRole: row.states(before, held.epoch)},
			}), http.StatusOK, "the release "+row.name)
			want := held
			if row.freed {
				want = leaseHolder{epoch: held.epoch}
			}
			if after := rig.storedHolder(t, sidesRole); after != want {
				t.Errorf("after the release %s the lease is %+v, want %+v", row.name, after, want)
			}
		})
	}
}
