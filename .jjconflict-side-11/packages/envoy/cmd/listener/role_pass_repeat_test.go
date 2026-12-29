package main

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const passDaemonSession = ciphertoken.LegionDaemonSessionPrefix + "INFRA"

func TestADaemonsHandOverOfAMessageThatIsKeptAlreadyIsAnsweredWithThatCopy(t *testing.T) {
	t.Parallel()
	daemonsTask := func() contracts.Envelope {
		return passEnvelope(passRole, "agent", "", "legion-outbox:"+id.New(), "the daemon's task")
	}
	handOver := func(t *testing.T, rig *passRig, item contracts.Envelope) passedAs {
		t.Helper()
		item.EventID = id.New()
		return rig.send(t, passOf(t, passDaemon("INFRA"), item))
	}
	setUp := func(t *testing.T, options privateRigOptions) *passRig {
		t.Helper()
		rig := newPassRigWith(t, rolePassMaxInFlight, options)
		rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "before-"+id.New(), "an older message"))).
			require(t, "an older message", http.StatusAccepted)
		return rig
	}

	for name, row := range map[string]struct {
		session string
		fields  map[string]any
		lane    keptLane
	}{
		"a copy that names the daemon":            {session: passDaemonSession, lane: keptLane{role: passRole}},
		"a copy that names nobody":                {lane: keptLane{role: passRole}},
		"a copy with a keep time of the daemon's": {session: passDaemonSession, fields: map[string]any{"keep_for": "60m"}, lane: keptLane{role: passRole, keepFor: time.Hour}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := setUp(t, privateRigOptions{})
			rig.deps.keepRoleWithoutSourceSession = true
			item := daemonsTask()
			item.SourceSession = row.session
			first := rig.route(t, "daemon", item, row.fields).require(t, "the task on the daemon's own route", http.StatusAccepted)
			before := rig.stored(t, row.lane.subject())
			item.SourceSession = ""
			again := handOver(t, rig, item).require(t, "the task, handed over", http.StatusAccepted)
			again.requireOwnRepeat(t, "the task, handed over", first.taken.EventID)
			if !again.taken.Kept || !again.taken.Duplicate || again.taken.KeptUntil != first.taken.KeptUntil {
				t.Errorf("the task, handed over, was answered %s, want the kept copy of %s", again.body, first.body)
			}
			if after := rig.stored(t, row.lane.subject()); !reflect.DeepEqual(after, before) {
				t.Errorf("the lane holds %+v, want %+v as before", after, before)
			}
		})
	}

	for name, change := range map[string]func(item *contracts.Envelope){
		"other words under the same key": func(item *contracts.Envelope) { item.PayloadSummary = "another task" },
		"the same words under a new key": func(item *contracts.Envelope) { item.DedupeKey = "legion-outbox:" + id.New() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := setUp(t, privateRigOptions{})
			item := daemonsTask()
			item.SourceSession = passDaemonSession
			rig.route(t, "daemon", item, nil).require(t, "the task on the daemon's own route", http.StatusAccepted)
			before := rig.stored(t, bus.KeptRoleSubject(passRole))
			item.SourceSession = ""
			change(&item)
			handOver(t, rig, item).require(t, name, http.StatusNotFound)
			if after := rig.stored(t, bus.KeptRoleSubject(passRole)); !reflect.DeepEqual(after, before) {
				t.Errorf("the lane holds %+v, want %+v as before", after, before)
			}
		})
	}

	t.Run("a copy whose keep time has ended", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, privateRigOptions{})
		item := daemonsTask()
		if _, err := rig.harness.client.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(passRole), item,
			bus.KeptMsgID(item.DedupeKey, passRole), bus.Keep{Since: time.Now().Add(-2 * time.Hour)}); err != nil {
			t.Fatalf("store a copy of two hours ago: %v", err)
		}
		handOver(t, rig, item).require(t, "the task, handed over", http.StatusNotFound)
	})

	for name, unread := range map[string]struct {
		kind    bustest.ReadKind
		subject string
	}{
		"a lane cursor that cannot be read":  {bustest.LastRead, bus.KeptRoleCursorSubject(passRole)},
		"a kept message that cannot be read": {bustest.NextRead, bus.KeptTopicPrefix + ">"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := setUp(t, privateRigOptions{url: reads.URL()})
			if _, err := rig.harness.client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(passRole), []byte(`{"kept":0}`), 0); err != nil {
				t.Fatalf("write the lane's cursor: %v", err)
			}
			item := daemonsTask()
			item.SourceSession = passDaemonSession
			first := rig.route(t, "daemon", item, nil).require(t, "the task on the daemon's own route", http.StatusAccepted)
			before := rig.stored(t, bus.KeptRoleSubject(passRole))
			item.SourceSession = ""
			reads.Fail(unread.kind, unread.subject, -1)
			handOver(t, rig, item).require(t, name, http.StatusServiceUnavailable)
			reads.Heal()
			handOver(t, rig, item).require(t, "the task once the lane can be read", http.StatusAccepted).
				requireOwnRepeat(t, "the task once the lane can be read", first.taken.EventID)
			if after := rig.stored(t, bus.KeptRoleSubject(passRole)); !reflect.DeepEqual(after, before) {
				t.Errorf("the lane holds %+v, want %+v as before", after, before)
			}
		})
	}
}
