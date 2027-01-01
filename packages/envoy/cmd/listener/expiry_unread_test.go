//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

func TestMailNoWalkReadIsToldOnlyAsTheStreamsFrontTellsIt(t *testing.T) {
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
		lose func(t *testing.T, rig *expiryRig) (back expiryReturn, gone uint64)
	}{
		{"a resume point before it", func(t *testing.T, rig *expiryRig) (expiryReturn, uint64) {
			read := readOne(t, rig)
			gone := rig.store(t, rig.inbox())
			rig.ageOut(t, gone)
			return expiryReturn{resume: &read}, gone
		}},
		{"no resume point, consumer or resume record left", func(t *testing.T, rig *expiryRig) (expiryReturn, uint64) {
			readOne(t, rig)
			rig.ageOut(t, rig.store(t, rig.inbox()))
			return expiryReturn{}, 0
		}},
		{"a position read past it while it was stored", func(t *testing.T, rig *expiryRig) (expiryReturn, uint64) {
			rig.ageOut(t, readOne(t, rig))
			return expiryReturn{}, 0
		}},
		{"a session that registered first after it was gone", func(t *testing.T, rig *expiryRig) (expiryReturn, uint64) {
			rig.ageOut(t, rig.storeBeside(t))
			rig.join(t, "ses_expiry_newcomer")
			return expiryReturn{resume: &rig.resume}, 0
		}},
		{"a purge of one subject above the walk's place", func(t *testing.T, rig *expiryRig) (expiryReturn, uint64) {
			rig.store(t, "notifications.team.expiry-kept")
			rig.storeBeside(t)
			if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: contracts.LegacyAgentSubject("ses_expiry_bystander")}); err != nil {
				t.Fatalf("purge one subject: %v", err)
			}
			return expiryReturn{resume: &rig.resume}, 0
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			back, gone := row.lose(t, rig)
			if gone == 0 {
				rig.requireNoLoss(t, "before the walk's next cycle", back)
				rig.pass(t, walkedAge)
				rig.requireNoLoss(t, "after the walk's next cycle", back)
				return
			}
			told := rig.requireFront(t, "before the walk's next cycle", back, gone)
			rig.pass(t, walkedAge)
			rig.requireFront(t, "after the walk's next cycle, unconfirmed", back, gone)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
			rig.pass(t, walkedAge+time.Hour)
			rig.requireNoLoss(t, "after the next pass", back)
		})
	}
}

func TestAWalkNotesOnlyWhatItCanVouchFor(t *testing.T) {
	t.Parallel()
	held := session.ExpiryWalk{StreamID: "stream-a", KnownFrom: 21, Through: 40, NotedFrom: 30}
	ofAnOlderBuild := held
	ofAnOlderBuild.NotedFrom = 0
	for _, row := range []struct {
		name        string
		held        session.ExpiryWalk
		first, want uint64
	}{
		{"a place of a walker that notes", held, 35, 30},
		{"a place of an older build", ofAnOlderBuild, 35, 41},
		{"a place that the front has passed", held, 61, 61},
	} {
		if walk := placeExpiryWalk(row.held, true, bus.ExpiryStreamState{StreamID: "stream-a", First: row.first, Last: 90}, time.Now()); walk.NotedFrom != row.want {
			t.Errorf("%s: with the front at %d the walk has noted from %d on, want %d", row.name, row.first, walk.NotedFrom, row.want)
		}
	}
}

func TestKnownFromPassesEverySequenceTheWalkCannotVouchFor(t *testing.T) {
	t.Parallel()
	const stream = "stream-a"
	moved, now := int64(1766707200000), time.Date(2026, time.December, 27, 0, 0, 0, 0, time.UTC)
	place := func(knownFrom, through uint64, early bool) session.ExpiryWalk {
		return session.ExpiryWalk{StreamID: stream, KnownFrom: knownFrom, KnownFromMovedAt: moved, Through: through, EarlyDrop: early}
	}
	for _, row := range []struct {
		name               string
		held               session.ExpiryWalk
		found              bool
		stream             bus.ExpiryStreamState
		knownFrom, through uint64
		moves              bool
	}{
		{"the first walk of an empty stream", session.ExpiryWalk{}, false,
			bus.ExpiryStreamState{StreamID: stream}, 1, 0, true},
		{"the first walk of a stream that has dropped mail", session.ExpiryWalk{}, false,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 90}, 41, 40, true},
		{"a stream made again", place(60, 100, true), true,
			bus.ExpiryStreamState{StreamID: "stream-b", First: 3, Last: 9}, 3, 2, true},
		{"messages after the place still stored", place(21, 40, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 90}, 21, 40, false},
		{"messages after the place gone", place(21, 40, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 61, Last: 90}, 61, 60, true},
		{"messages after the place gone below a higher known-from", place(101, 40, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 61, Last: 90}, 101, 60, false},
		{"a place past the stream's end", place(21, 100, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 4, Last: 9}, 101, 3, true},
		{"a place past the stream's end below a higher known-from", place(121, 100, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 4, Last: 9}, 121, 3, false},
		{"a setting that drops mail early, first seen", place(21, 40, false), true,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 90, EarlyDrop: true}, 21, 40, false},
		{"the same setting still there", place(21, 40, true), true,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 95, EarlyDrop: true}, 21, 40, false},
		{"the same setting gone", place(21, 40, true), true,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 95}, 96, 40, true},
		{"the same setting gone below a higher known-from", place(121, 40, true), true,
			bus.ExpiryStreamState{StreamID: stream, First: 41, Last: 95}, 121, 40, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := session.ExpiryWalk{StreamID: row.stream.StreamID, KnownFrom: row.knownFrom, KnownFromMovedAt: moved,
				Through: row.through, EarlyDrop: row.stream.EarlyDrop, NotedFrom: max(row.knownFrom, row.through+1)}
			if row.moves {
				want.KnownFromMovedAt = now.UnixMilli()
			}
			if walk := placeExpiryWalk(row.held, row.found, row.stream, now); walk != want {
				t.Errorf("from %+v on a stream that holds %d to %d, the walk stands at %+v, want %+v", row.held, row.stream.First, row.stream.Last, walk, want)
			}
		})
	}
}

func TestOneSessionsUnreadableAccessHoldsNoOtherSessionsNotice(t *testing.T) {
	t.Parallel()
	clock := &edgeClock{}
	access := newPrivateRigWith(t, privateRigOptions{now: clock.now, url: expiryURL(t), clock: newAheadClock()})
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
