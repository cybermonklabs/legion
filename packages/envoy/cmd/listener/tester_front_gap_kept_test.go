//go:build testhooks

package main

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTesterAReturningSessionThatGetsNoMailIsToldItsRelaysFrontGapAtItsNextRegistration: a returning
// session is owed an expired message, and the relay its registration starts records its front gap
// before the registration's answer, which tells the expired message alone. No mail comes, so the
// relay sends no first frame to tell the front gap. The session's next registration tells it, and
// where the host confirms no gap, the relay's first frame after that tells it no second time.
func TestTesterAReturningSessionThatGetsNoMailIsToldItsRelaysFrontGapAtItsNextRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		confirms bool
	}{
		{"a host that confirms its gaps", true},
		{"a host that confirms no gap", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newFrontGapTwiceRig(t)
			rig.away(t)
			lost := session.ExpiryCandidate{StreamID: rig.streamID(t), Sequence: rig.deletePastTheFloor(t), AccessFacts: session.ExpiryAccessFacts{Asks: &session.ExpiryAsks{}}}
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				if record.Expiry == nil {
					record.Expiry = &session.KnownExpiry{StreamID: lost.StreamID}
				}
				record.Expiry.Lose(lost)
				return nil
			}); err != nil {
				t.Fatalf("UNKNOWN: record what %s is owed before it returns: %v", rig.sessionID, err)
			}
			front := session.FrontKeyStream(lost.StreamID)
			reportsFront := func() (string, bool) {
				record, found, err := rig.deps.known.Read(testwait.Context(t), rig.sessionID)
				if err != nil || !found || record.Expiry == nil {
					return fmt.Sprintf("found %t: %v", found, err), false
				}
				return fmt.Sprintf("%+v", *record.Expiry), slices.ContainsFunc(record.Expiry.Reports, func(report session.ExpiryReport) bool {
					return slices.ContainsFunc(report.Notices, func(notice session.ExpiryKey) bool { return notice.StreamID == front })
				})
			}
			held, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			t.Cleanup(let)
			rig.deps.consumers.beforeAnswer = sync.OnceFunc(func() {
				close(held)
				<-release
			})
			body, answers := rig.registration(t, expiryReturn{confirms: row.confirms}), make(chan *httptest.ResponseRecorder, 1)
			go func() { answers <- rig.send(t, body) }()
			frontGapReceive(t, "the registration to be held before it writes the session's record", held)
			frontGapStep(t, "the front report of the relay that the registration started to land in the record", reportsFront)
			let()
			first := expiryAnswerOf(t, frontGapReceive(t, "the registration's answer", answers))
			rig.deps.consumers.beforeAnswer = nil
			if !first.gap || first.key != nil && first.key.StreamID == front {
				t.Fatalf("the answer to %s's return is %s, want the gap of the expired message at %d", rig.sessionID, first.raw, lost.Sequence)
			}

			next := rig.comeBack(t, expiryReturn{confirms: row.confirms, confirmed: first.key})
			if !next.gap {
				read, _ := reportsFront()
				t.Fatalf("%s got no mail since it returned, and its next registration tells no gap: %s; want its relay's front gap, which nothing has told it. Its record: %s", rig.sessionID, next.raw, read)
			}
			if row.confirms {
				if next.key == nil {
					t.Fatalf("the next registration of %s tells a gap with no key: %s", rig.sessionID, next.raw)
				}
				named := rig.reported(t, rig.sessionID, *next.key)
				if !slices.ContainsFunc(named, func(key session.ExpiryKey) bool { return key.StreamID == front }) {
					t.Fatalf("the notice %+v of %s's next registration names %+v, want its relay's front gap", *next.key, rig.sessionID, named)
				}
				return
			}
			frontGapStep(t, "the front gap that the next registration told to leave the record", func() (string, bool) {
				read, reported := reportsFront()
				return read, !reported
			})
			kept := rig.store(t, rig.inbox())
			frame := frontGapReceive(t, "the relay's first frame after the next registration", rig.standIn.frames)
			if frame.seq != kept {
				t.Fatalf("UNKNOWN: the first frame carries the message at %d, want the one at %d", frame.seq, kept)
			}
			requireFrameGap(t, frame, false)
		})
	}
}
