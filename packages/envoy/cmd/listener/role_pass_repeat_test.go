package main

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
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

	t.Run("a copy behind one that nobody can decode", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, privateRigOptions{})
		item := daemonsTask()
		rig.plants(t, bus.KeptRoleSubject(passRole), undecodableCopy(t, item), "planted-"+id.New())
		item.SourceSession = passDaemonSession
		first := rig.route(t, "daemon", item, nil).require(t, "the task on the daemon's own route", http.StatusAccepted)
		item.SourceSession = ""
		handOver(t, rig, item).require(t, "the task, handed over", http.StatusAccepted).
			requireOwnRepeat(t, "the task, handed over", first.taken.EventID)
	})

	for name, row := range map[string]struct {
		gap    func(kept uint64) bus.KeptGap
		status int
	}{
		"a copy in a gap of the lane's cursor":                 {gap: func(kept uint64) bus.KeptGap { return bus.KeptGap{From: kept, Through: kept} }, status: http.StatusAccepted},
		"a copy that a record nobody can read may have passed": {gap: func(kept uint64) bus.KeptGap { return bus.KeptGap{Through: kept, Cursor: kept} }, status: http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := setUp(t, privateRigOptions{})
			item := daemonsTask()
			item.SourceSession = passDaemonSession
			first := rig.route(t, "daemon", item, nil).require(t, "the task on the daemon's own route", http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			kept := streamLastSeqOn(t, rig.harness.client, bus.KeptRoleSubject(passRole))
			later := keepUnended(t, rig.harness.client, passRole)
			writeCursor(t, rig.harness.client, passRole, bus.KeptRoleCursor{Kept: later, Gaps: []bus.KeptGap{row.gap(kept)}}, 0)
			finishKeptWalk(t, *rig.deps.delivery)
			item.SourceSession = ""
			again := handOver(t, rig, item).require(t, "the task, handed over", row.status)
			if row.status == http.StatusAccepted {
				again.requireOwnRepeat(t, "the task, handed over", first.taken.EventID)
			}
		})
	}

	for name, row := range map[string]struct {
		age    time.Duration
		status int
	}{
		"a copy in a gap that is half an hour old":  {age: 30 * time.Minute, status: http.StatusAccepted},
		"a copy in a gap whose hour has just ended": {age: 61 * time.Minute, status: http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := setUp(t, privateRigOptions{})
			item := daemonsTask()
			item.SourceSession = passDaemonSession
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			kept, err := rig.harness.client.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(passRole), item,
				bus.KeptMsgID(bus.MsgIDKey(item).String(), passRole), bus.Keep{Since: time.Now().Add(-row.age)})
			if err != nil {
				t.Fatal(err)
			}
			later := keepUnended(t, rig.harness.client, passRole)
			writeCursor(t, rig.harness.client, passRole, bus.KeptRoleCursor{Kept: later, Gaps: []bus.KeptGap{{From: kept.Sequence, Through: kept.Sequence}}}, 0)
			finishKeptWalk(t, *rig.deps.delivery)
			item.SourceSession = ""
			again := handOver(t, rig, item).require(t, "the task, handed over", row.status)
			if row.status == http.StatusAccepted {
				again.requireOwnRepeat(t, "the task, handed over", item.EventID)
			}
		})
	}

	for name, inGap := range map[string]bool{
		"a copy in a block that NATS cannot read": false,
		"a copy in a gap that NATS cannot read":   true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := setUp(t, privateRigOptions{url: reads.URL()})
			item := daemonsTask()
			item.SourceSession = passDaemonSession
			first := rig.route(t, "daemon", item, nil).require(t, "the task on the daemon's own route", http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			kept := streamLastSeqOn(t, rig.harness.client, bus.KeptRoleSubject(passRole))
			keepUnended(t, rig.harness.client, passRole)
			block := bus.KeptGap{From: kept, Through: kept}
			if inGap {
				writeCursor(t, rig.harness.client, passRole, bus.KeptRoleCursor{Kept: kept, Gaps: []bus.KeptGap{block}}, 0)
			}
			reads.Block(block)
			sweep := newKeptRoleSweep()
			sweepAgain(t, *rig.deps.delivery, sweep)
			item.SourceSession = ""
			handOver(t, rig, item).require(t, "the task while nobody knows whether it is kept", http.StatusServiceUnavailable)

			reads.Heal()
			sweepAgain(t, *rig.deps.delivery, sweep)
			handOver(t, rig, item).require(t, "the task once the block can be read", http.StatusAccepted).
				requireOwnRepeat(t, "the task once the block can be read", first.taken.EventID)
		})
	}

	t.Run("a task that is not kept, and a block with nothing of its role", func(t *testing.T) {
		t.Parallel()
		reads := bustest.StartUnreadableReads(t, testnats.URL(t))
		rig := setUp(t, privateRigOptions{url: reads.URL()})
		other := keepUnended(t, rig.harness.client, passRole+"-other")
		keepUnended(t, rig.harness.client, passRole)
		reads.Block(bus.KeptGap{From: other, Through: other})
		finishKeptWalk(t, *rig.deps.delivery)
		countUnreadKept(testwait.Context(t), *rig.deps.delivery)
		handOver(t, rig, daemonsTask()).require(t, "a task that is not kept", http.StatusNotFound)
	})

	t.Run("a copy behind a block that NATS cannot read", func(t *testing.T) {
		t.Parallel()
		reads := bustest.StartUnreadableReads(t, testnats.URL(t))
		rig := setUp(t, privateRigOptions{url: reads.URL()})
		older := streamLastSeqOn(t, rig.harness.client, bus.KeptRoleSubject(passRole))
		item := daemonsTask()
		item.SourceSession = passDaemonSession
		first := rig.route(t, "daemon", item, nil).require(t, "the task on the daemon's own route", http.StatusAccepted)
		awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
		reads.Block(bus.KeptGap{From: older, Through: older})
		finishKeptWalk(t, *rig.deps.delivery)
		item.SourceSession = ""
		handOver(t, rig, item).require(t, "the task, handed over", http.StatusAccepted).
			requireOwnRepeat(t, "the task, handed over", first.taken.EventID)
	})

	t.Run("a copy far past the lane's cursor", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, privateRigOptions{})
		item := daemonsTask()
		item.SourceSession = passDaemonSession
		first := rig.route(t, "daemon", item, nil).require(t, "the task on the daemon's own route", http.StatusAccepted)
		awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
		delivery := *rig.deps.delivery
		delivery.clock, delivery.keptSearchMax = clocktest.TimeoutsAtGiveUp(t, clock.Real()), 1
		rig.deps.delivery = &delivery
		startWalksThatOnlyClaimsWake(t, delivery)
		item.SourceSession = ""
		handOver(t, rig, item).require(t, "the task, handed over", http.StatusAccepted).
			requireOwnRepeat(t, "the task, handed over", first.taken.EventID)
	})

	t.Run("a forged copy that spells the daemon's key as another member", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, privateRigOptions{})
		item := daemonsTask()
		forged := item
		forged.DedupeKey = "forged-" + id.New()
		rig.plants(t, bus.KeptRoleSubject(passRole), withKeyAfter(t, forged, "Dedupe_Key", item.DedupeKey), "planted-"+id.New())
		handOver(t, rig, item).require(t, "the task, handed over", http.StatusNotFound)
	})

	t.Run("a copy with a keyed id and no coordinates", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, privateRigOptions{})
		item := daemonsTask()
		rig.plants(t, bus.KeptRoleSubject(passRole), marshalListenerEnvelope(t, item), "envoy.storage.v1."+strings.Repeat("a", 64))
		handOver(t, rig, item).require(t, "the task, handed over", http.StatusNotFound)
	})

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

func TestOneIDOverTheRouteAndTheHandOverStoresOneMessage(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	n := 0
	routeAsSession := func(t *testing.T, item contracts.Envelope) passedAs { return rig.route(t, rig.token, item, nil) }
	notice := func(role, _ string) contracts.Envelope {
		item := passEnvelope(role, "agent", "", "legion-notice:"+id.New(), "one notice")
		item.Payload = `{"notice":1}`
		return item
	}
	routeAsDaemon := func(t *testing.T, item contracts.Envelope) passedAs {
		return rig.route(t, "daemon", item, map[string]any{"keep": false, "handoff": false})
	}
	for _, sender := range []struct {
		name   string
		caller native.VerifiedDelegatedCaller
		item   func(role, holder string) contracts.Envelope
		route  func(t *testing.T, item contracts.Envelope) passedAs

		routeKnowsItsRepeat bool
		toController        bool
	}{
		{"a session's idempotency key", passSession(passSender, "INFRA"),
			func(role, _ string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, bus.PublishDedupePrefix+id.New(), "one id")
			},
			routeAsSession, true, false},
		{"a session's notice of a stall", passSession(passSender, "INFRA"),
			func(role, _ string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, bus.PublishDedupePrefix+"legion-stall:toolu_"+id.New(), "one notice")
			},
			routeAsSession, true, false},
		{"a session's dedupe key", passSession(passSender, "INFRA"),
			func(role, _ string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, "own-key-"+id.New(), "one id")
			},
			routeAsSession, true, false},
		{"a session's dedupe key in the form of a direct send to the holder", passSession(passSender, "INFRA"),
			func(role, holder string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, contracts.AgentSendDedupeKey(holder, id.New()), "one id")
			},
			routeAsSession, true, false},
		{"a session's message to a controller", passSession(passSender, "INFRA"),
			func(role, _ string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, "to-a-controller-"+id.New(), "one id")
			},
			routeAsSession, true, true},
		{"the daemon's notice", passDaemon("INFRA"), notice, routeAsDaemon, true, false},
		{"the notice of a daemon that names itself on its own route", passDaemon("INFRA"), notice,
			func(t *testing.T, item contracts.Envelope) passedAs {
				item.SourceSession = passDaemonSession
				return routeAsDaemon(t, item)
			}, true, false},
		{"the notice of a daemon that names itself both ways", passDaemon("INFRA"),
			func(role, holder string) contracts.Envelope {
				item := notice(role, holder)
				item.SourceSession = passDaemonSession
				return item
			}, routeAsDaemon, true, false},
		{"Dispatch's post", passDispatch(),
			func(role, _ string) contracts.Envelope {
				item := passEnvelope(role, "dispatch", "", bus.PublishDedupePrefix+id.New(), "one post")
				item.SourceEventID = bus.DispatchPostEventID(deliveredPost)
				return item
			}, rig.routeAsDispatch, false, false},
	} {
		for _, held := range []bool{true, false} {
			if !held && sender.caller.Kind == native.RoleCallerDaemon {
				continue
			}
			for _, routeFirst := range []bool{true, false} {
				n++
				role, holder := fmt.Sprintf("legion-infra-infra-%d-reviewer", 900+n), fmt.Sprintf("ses_pass_one_id_%d", n)
				kept := keptLane{role: role}
				if sender.toController {
					role = contracts.ControllerRoleToken(fmt.Sprintf("one%d", n))
					kept = keptLane{role: role, keepFor: directControllerKeepWindow}
				}
				t.Run(fmt.Sprintf("%s, held %t, route first %t", sender.name, held, routeFirst), func(t *testing.T) {
					subject, status := kept.subject(), http.StatusAccepted
					if held {
						subject, status = contracts.LegacyAgentSubject(holder), http.StatusOK
						rig.claimed(t, holder, role, "INFRA")
					}
					item := sender.item(role, holder)
					route := func() passedAs { return sender.route(t, item) }
					handOver := func() passedAs { return rig.send(t, passOf(t, sender.caller, item)) }
					first, second := route, handOver
					if !routeFirst {
						first, second = handOver, route
					}
					first().require(t, "the first send", status)
					stored := rig.one(t, subject)
					again := second().require(t, "the second send", status)
					rig.one(t, subject)
					if routeFirst || sender.routeKnowsItsRepeat {
						again.requireOwnRepeat(t, "the second send", stored.EventID)
					}
					if held {
						return
					}
					rig.claimed(t, holder, role, "INFRA")
					awaitKeptHandoversIdle(t, rig.deps.delivery, role)
					rig.one(t, contracts.LegacyAgentSubject(holder))
					first().require(t, "the first send, once the role has a holder", http.StatusOK)
					second().require(t, "the second send, once the role has a holder", http.StatusOK)
					rig.one(t, contracts.LegacyAgentSubject(holder))
				})
			}
		}
	}
}

func TestASendWhoseAnswerWasLostIsAcceptedAgainAndStoredOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	for _, send := range []struct {
		role   string
		caller native.VerifiedDelegatedCaller
		item   contracts.Envelope
	}{
		{"legion-infra-infra-31-reviewer", passSession(passSender, "INFRA"), passEnvelope("legion-infra-infra-31-reviewer", "agent", passSender, "lost-"+id.New(), "a session's")},
		{"legion-infra-infra-32-reviewer", passDispatch(), passPost("legion-infra-infra-32-reviewer")},
		{"legion-infra-infra-33-reviewer", passDispatch(), passEvent("legion-infra-infra-33-reviewer")},
	} {
		request, subject := passOf(t, send.caller, send.item), bus.KeptRoleSubject(send.role)
		if err := rig.service.PublishRequest(native.RolePassSubject, natsgrant.RoleServiceInbox+".nobody", encodedPass(t, request)); err != nil {
			t.Fatalf("hand over with nobody to read the answer: %v", err)
		}
		testwait.Eventually(t, "the send whose answer was lost to be stored", func() bool { return len(rig.copies(t, subject)) == 1 })
		rig.send(t, request).require(t, "the same send again", http.StatusAccepted).requireOwnRepeat(t, "the same send again", rig.one(t, subject).EventID)
	}
}

var otherWords = map[string]func(item *contracts.Envelope){
	"other words":                  func(item *contracts.Envelope) { item.PayloadSummary = "other words" },
	"another payload":              func(item *contracts.Envelope) { item.Payload = `{"other":true}` },
	"an answer to another message": func(item *contracts.Envelope) { item.InReplyTo = "another-event" },
	"no answer to any message":     func(item *contracts.Envelope) { item.InReplyTo = "" },
	"another message replaced":     func(item *contracts.Envelope) { item.Supersedes = "another-event" },
	"another urgency":              func(item *contracts.Envelope) { item.Urgency = "low" },
	"no reply expected":            func(item *contracts.Envelope) { item.ExpectsReply = contracts.ExpectsReplyUnset },
}

func TestARepeatOverTheHandOverIsKnownAsItsCallersOwnOnlyByWhatThatCallerWrote(t *testing.T) {
	t.Parallel()
	t.Run("two sessions under one id", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		key := "shared-" + id.New()
		first := rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
			require(t, "the first session's send", http.StatusAccepted)
		second := rig.send(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, key, "the second sender's words")))
		second.requireKeyTaken(t, "the second session's send", "the first sender's words")
		if stored := rig.one(t, bus.KeptRoleSubject(passRole)); stored.EventID != first.taken.EventID || second.taken.EventID != stored.EventID {
			t.Fatalf("the lane holds event %s, want the first session's %s", stored.EventID, first.taken.EventID)
		}
		rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
			requireOwnRepeat(t, "the first session's repeat", first.taken.EventID)
	})
	t.Run("a session's text under the daemon's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.deps.legionKeyPolicy, rig.deps.keepRoleWithoutSourceSession = legionKeyObserve, true
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
		forged := item
		forged.PayloadSummary = "a forged notice"
		rig.route(t, rig.token, forged, nil).require(t, "the session's forged notice", http.StatusOK)
		rig.send(t, passOf(t, passDaemon("INFRA"), item)).requireKeyTaken(t, "the daemon's notice", "a forged notice")
	})
	t.Run("other words of a session under its own key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		const live = "legion-infra-infra-41-reviewer"
		rig.claimed(t, passHolder, live, "INFRA")
		for when, row := range map[string]struct {
			role, subject string
			status        int
		}{
			"while the first message waits": {passRole, bus.KeptRoleSubject(passRole), http.StatusAccepted},
			"while its holder is live":      {live, contracts.LegacyAgentSubject(passHolder), http.StatusOK},
		} {
			t.Run(when, func(t *testing.T) {
				item := passEnvelope(row.role, "agent", passSender, "reused-"+id.New(), "the first words")
				item.InReplyTo, item.Supersedes, item.Urgency, item.ExpectsReply = "an-earlier-event", "an-older-event", "high", contracts.ExpectsReplyOptional
				handOver := func(item contracts.Envelope) passedAs {
					item.EventID = id.New()
					return rig.send(t, passOf(t, passSession(passSender, "INFRA"), item))
				}
				first := handOver(item).require(t, "the first send", row.status)
				before := rig.stored(t, row.subject)
				for name, change := range otherWords {
					next := item
					change(&next)
					handOver(next).require(t, name, row.status).requireKeyTaken(t, name, item.PayloadSummary)
				}
				again := item
				again.ExpiresAt = new(time.Now().Add(time.Hour).UnixMilli())
				handOver(again).require(t, "the same words again", row.status).requireOwnRepeat(t, "the same words again", first.taken.EventID)
				rig.route(t, rig.token, item, nil).require(t, "the same words on the listener's own route", row.status).
					requireOwnRepeat(t, "the same words on the listener's own route", first.taken.EventID)
				next := item
				next.PayloadSummary = "other words"
				routed := rig.route(t, rig.token, next, nil).require(t, "other words on the listener's own route", row.status)
				if !routed.taken.Duplicate || strings.Contains(routed.body, item.PayloadSummary) {
					t.Errorf("other words on the listener's own route were answered %s, want the key taken and nothing of the first message", routed.body)
				}
				if after := rig.stored(t, row.subject); !reflect.DeepEqual(after, before) {
					t.Errorf("the stream holds %+v, want the first message alone, unchanged: %+v", after, before)
				}
			})
		}
	})
	t.Run("other words of the daemon under its own key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		for name, session := range map[string]string{"named": passDaemonSession, "nameless": ""} {
			item := passEnvelope(passRole, "agent", session, "legion-answer:"+id.New(), "the first answer")
			rig.send(t, passOf(t, passDaemon("INFRA"), item)).require(t, "the first "+name+" answer", http.StatusOK)
			item.EventID, item.PayloadSummary = id.New(), "another answer"
			rig.send(t, passOf(t, passDaemon("INFRA"), item)).requireKeyTaken(t, "another "+name+" answer", "the first answer")
		}
	})
	t.Run("the words of another project's daemon under the daemon's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.broker.Says("other-daemon", daemonAnswer("OTHER", "ada@example.com", rig.caller.JKT()))
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
		others := item
		others.SourceSession = ciphertoken.LegionDaemonSessionPrefix + "OTHER"
		rig.route(t, "other-daemon", others, map[string]any{"keep": false, "handoff": false}).require(t, "the other daemon's notice", http.StatusOK)
		rig.send(t, passOf(t, passDaemon("INFRA"), item)).requireKeyTaken(t, "the daemon's notice", item.PayloadSummary)
	})
	t.Run("another post under Dispatch's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		item := passEnvelope(passRole, "dispatch", "", bus.PublishDedupePrefix+id.New(), "the first post")
		item.SourceEventID = bus.DispatchPostEventID(deliveredPost)
		rig.send(t, passOf(t, passDispatch(), item)).require(t, "the first post", http.StatusAccepted)
		other := deliveredPost
		other.ID = "0f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"
		next := item
		next.EventID, next.SourceEventID, next.PayloadSummary = id.New(), bus.DispatchPostEventID(other), "the second post"
		rig.send(t, passOf(t, passDispatch(), next)).requireKeyTaken(t, "the second post", "the first post")
	})
	t.Run("a session's message that names no source session", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "unsigned-"+id.New(), "the first sender's words")
		item.InReplyTo, item.Supersedes, item.Urgency, item.ExpectsReply = "an-earlier-event", "an-older-event", "high", contracts.ExpectsReplyOptional
		first := rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "the send", http.StatusOK)
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).requireOwnRepeat(t, "the same send again", first.taken.EventID)
		const elsewhere = "legion-infra-infra-42-reviewer"
		rig.claimed(t, passHolder, elsewhere, "INFRA")
		toAnother := item
		toAnother.EventID, toAnother.Topic = id.New(), contracts.RoleTopicPrefix+elsewhere
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), toAnother)).requireKeyTaken(t, "the same words to another role under the id", item.PayloadSummary)
		others := maps.Clone(otherWords)
		others["the same words from a session's name"] = func(item *contracts.Envelope) { item.SourceSession = passOther }
		for name, change := range others {
			next := item
			next.EventID = id.New()
			change(&next)
			rig.send(t, passOf(t, passSession(passOther, "INFRA"), next)).requireKeyTaken(t, name+" under the id", item.PayloadSummary)
		}
		rig.one(t, contracts.LegacyAgentSubject(passHolder))
	})
	t.Run("a session's words under the daemon's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.deps.legionKeyPolicy = legionKeyObserve
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
		rig.send(t, passOf(t, passDaemon("INFRA"), item)).require(t, "the daemon's notice", http.StatusOK)
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).requireKeyTaken(t, "a session's send of the daemon's words", item.PayloadSummary)
	})
	t.Run("a comment's key that only its own event names", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		comment := passPost(passRole)
		rig.send(t, passOf(t, passDispatch(), comment)).require(t, "the comment", http.StatusOK)
		held := rig.one(t, contracts.LegacyAgentSubject(passHolder))
		other := deliveredPost
		other.ID = "0f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"
		next := passEnvelope(passRole, "dispatch", "", comment.DedupeKey, "another comment")
		next.SourceEventID, next.MentionDedupeKeys = bus.DispatchPostEventID(other), map[string]string{passOther: held.DedupeKey + "-other"}
		rig.send(t, passOf(t, passDispatch(), next)).requireKeyTaken(t, "another comment that names another key", comment.PayloadSummary)
		rig.one(t, contracts.LegacyAgentSubject(passHolder))
		for name, sender := range map[string]struct {
			caller        native.VerifiedDelegatedCaller
			sourceSession string
		}{"a session": {passSession(passSender, "INFRA"), passSender}, "a daemon": {passDaemon("INFRA"), ""}} {
			item := passEnvelope(passRole, "agent", sender.sourceSession, comment.DedupeKey, "words of "+name)
			item.MentionDedupeKeys = map[string]string{passHolder: held.DedupeKey}
			if answer := rig.send(t, passOf(t, sender.caller, item)); strings.Contains(answer.body, comment.PayloadSummary) || strings.Contains(answer.body, comment.EventID) {
				t.Errorf("%s that names the comment's key was answered %s, want nothing of the comment", name, answer.body)
			}
			ctx, err := withPassedCaller(t.Context(), sender.caller)
			if err != nil {
				t.Fatal(err)
			}
			if senderOf((&http.Request{}).WithContext(ctx), item).answer(held, item).EventID == held.EventID {
				t.Errorf("the comment counts as the message of %s that names its key", name)
			}
		}
	})
}
