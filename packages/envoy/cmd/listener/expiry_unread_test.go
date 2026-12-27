package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

func TestMailNoWalkReadIsToldWhereNoSavedPositionCoversIt(t *testing.T) {
	t.Parallel()
	readOne := func(t *testing.T, rig *expiryRig) uint64 {
		t.Helper()
		standIn := rig.attach(t, answerDone)
		rig.store(t, rig.inbox())
		read := rig.finish(t, standIn)
		standIn.close()
		rig.leave(t)
		return read
	}
	for _, row := range []struct {
		name string
		lose func(t *testing.T, rig *expiryRig)
		told bool
	}{
		{name: "a position read past it only after it was gone", told: true, lose: func(t *testing.T, rig *expiryRig) {
			readOne(t, rig)
			rig.ageOut(t, rig.store(t, rig.inbox()))
			rig.requireNoLoss(t, "before the walk finds the message gone", expiryReturn{})
			readOne(t, rig)
			rig.pass(t, walkedAge)
		}},
		{name: "a position read past it while it was stored", lose: func(t *testing.T, rig *expiryRig) {
			rig.ageOut(t, readOne(t, rig))
			rig.pass(t, walkedAge)
		}},
		{name: "a session that registered first after it was gone", lose: func(t *testing.T, rig *expiryRig) {
			rig.ageOut(t, rig.storeBeside(t))
			rig.pass(t, walkedAge)
			rig.join(t, "ses_expiry_newcomer")
		}},
		{name: "a purge of one subject above the walk's place", lose: func(t *testing.T, rig *expiryRig) {
			rig.store(t, "notifications.team.expiry-kept")
			rig.storeBeside(t)
			if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: contracts.LegacyAgentSubject("ses_expiry_bystander")}); err != nil {
				t.Fatalf("purge one subject: %v", err)
			}
			rig.pass(t, walkedAge)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			first := rig.resume + 1
			row.lose(t, rig)
			if !row.told {
				rig.requireNoLoss(t, "after "+row.name, expiryReturn{})
				return
			}
			told := rig.requireLoss(t, "after "+row.name, expiryReturn{}, first)
			rig.requireNoLoss(t, "at the confirmation", expiryReturn{}.confirming(told))
			rig.pass(t, walkedAge+time.Hour)
			rig.requireNoLoss(t, "after the next pass", expiryReturn{})
		})
	}
}

func TestTheWalkOpensOneRangeForEachTimeMessagesCanGoUnread(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 27, 0, 0, 0, 0, time.UTC)
	const stream = "stream-a"
	place := func(through uint64, early bool) session.ExpiryWalk {
		return session.ExpiryWalk{StreamID: stream, Through: through, EarlyDrop: early}
	}
	unread := func(first, through uint64) []session.ExpiryRange {
		return []session.ExpiryRange{{StreamID: stream, FirstSequence: first, Through: through, StoredAt: now.UnixMilli()}}
	}
	for _, row := range []struct {
		name    string
		held    session.ExpiryWalk
		found   bool
		stream  bus.ExpiryStreamState
		through uint64
		opened  []session.ExpiryRange
	}{
		{"the first walk of a stream that has dropped mail", session.ExpiryWalk{}, false,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 90}, 40, nil},
		{"a stream made again", place(100, false), true,
			bus.ExpiryStreamState{StreamID: "stream-b", First: 1, Last: 9}, 0, nil},
		{"messages above the place still stored", place(40, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 90}, 40, nil},
		{"messages above the place gone", place(40, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 61, Last: 90}, 60, unread(41, 60)},
		{"a setting that drops mail early, first seen", place(40, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 90, EarlyDrop: true}, 40, unread(41, 90)},
		{"the same setting still there", place(40, true), true,
			bus.ExpiryStreamState{StreamID: stream, First: 61, Last: 95, EarlyDrop: true}, 60, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			walk, opened := placeExpiryWalk(row.held, row.found, row.stream, now)
			if walk.StreamID != row.stream.StreamID || walk.Through != row.through || opened != (len(row.opened) > 0) || !slices.Equal(walk.Ranges, row.opened) {
				t.Errorf("the walk stands at %+v (opened %t), want through %d with the ranges %+v", walk, opened, row.through, row.opened)
			}
		})
	}
}

func TestOneSessionsUnreadableAccessHoldsNoOtherSessionsNotice(t *testing.T) {
	t.Parallel()
	clock := &edgeClock{}
	access := newPrivateRigWith(t, privateRigOptions{now: clock.now})
	access.relays.setOwned(false)
	sender := func(sessionID string) func(*testing.T, string) *httptest.ResponseRecorder {
		token := access.namedToken(sessionID, "INFRA")
		return func(t *testing.T, body string) *httptest.ResponseRecorder {
			t.Helper()
			return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
		}
	}
	held := expiryRigOn(t, access.relayRig)
	held.send = sender(privIntruder)
	held.join(t, privIntruder)
	const otherSession = "ses_expiry_other"
	other := &expiryRig{relayRig: held.relayRig, send: sender(otherSession)}
	other.join(t, otherSession)

	unread := held.storeProjectMail(t, "PRIV")
	lost := other.store(t, other.inbox())
	clock.advance(privateProjectsStale + time.Second)
	held.pass(t, walkedAge)
	held.ageOut(t, lost)
	other.requireLoss(t, "with the private list unread", expiryReturn{resume: &other.resume}, lost)
	held.requireUntold(t, "with the private list unread", expiryReturn{resume: &held.resume})
	access.read(t)
	held.requireLoss(t, "once the list is read", expiryReturn{resume: &held.resume}, unread)
}
