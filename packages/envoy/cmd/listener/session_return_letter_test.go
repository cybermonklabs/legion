//go:build natslive

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func startAgain(t *testing.T, before *relayRig) *sessionRelays {
	t.Helper()
	rig := newRelayRigUnownedOn(t, relayRigClient(t, before.url), before.url, relayPauseFirst, relayPauseMax)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	rig.relays.cfg.handoff = before.relays.cfg.handoff
	followMoves(t, rig.sessionConsumerRig).delivery.returned.ctx = nil
	rig.relays.setOwned(endlessTerm())
	return rig.relays
}

func TestTheLetterAboutAReturnWaitsForTheComparisonAndComesOnce(t *testing.T) {
	t.Parallel()
	const session = "ses_told_once"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	listener := rig.relays
	lost := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	back := native.TransferBack{Places: &native.TransferPlaces{Since: lost.Add(time.Hour), Until: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}}
	put := func() {
		records.putReturned(t, session, rig.streamID(t), rig.store(t, otherTopic), func(s *native.TransferStart) {
			s.Lost, s.Back = []native.TransferLoss{{Since: lost}}, nil
			if back != (native.TransferBack{}) {
				s.Back = &back
			}
		})
	}
	finish := func(when string, waits bool, letters, reports int) {
		t.Helper()
		got, err := listener.finishReturnOnce(testwait.Context(t), session)
		if err != nil || got != waits {
			t.Fatalf("%s: the listener waits %t, %v; want %t", when, got, err, waits)
		}
		if told, ready := len(rig.storedLetters(t)), len(rig.storedReady(t, "infra")); told != letters || ready != reports {
			t.Fatalf("%s: %d letters and %d reports are stored, want %d and %d", when, told, ready, letters, reports)
		}
	}
	put()
	finish("without a consumer of this stay", true, 0, 0)
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	finish("while the comparison is owed", true, 0, 1)
	if report := rig.storedReady(t, "infra")[0]; report.MissingSince == nil || *report.MissingSince != lost.UnixMilli() {
		t.Fatalf("the project's report is %+v, want mail missing since %s, as the record says", report, lost)
	}
	back.Places = nil
	put()
	finish("once it is done", false, 1, 1)
	rig.subscribe(t, consumerRegistration(session, "epoch-3"))
	finish("after another registration", false, 1, 1)
	back.WentTo = &native.TransferWentTo{SessionID: "ses_took_its_place", Since: lost.Add(-time.Hour)}
	put()
	finish("once an owed end names where mail went", false, 2, 1)
	finish("after the second letter", false, 2, 1)
	listener = startAgain(t, rig)
	finish("after a restart of the listener", false, 2, 1)
	letters := rig.storedLetters(t)
	if letters[0].EventID == letters[1].EventID || strings.Contains(letters[0].Payload, back.WentTo.SessionID) || !strings.Contains(letters[1].Payload, back.WentTo.SessionID) {
		t.Fatalf("the letters are %+v, want a second one of its own that names %s", letters, back.WentTo.SessionID)
	}
}

func TestALetterThatWasNeverSentHidesNoLaterLoss(t *testing.T) {
	t.Parallel()
	const session = "ses_letter_dropped"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	start, compared := rig.store(t, otherTopic), time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	names := func(change func(*native.TransferStart)) {
		t.Helper()
		records.putReturned(t, session, rig.streamID(t), start, change)
		records.delivery.askSide(testwait.Context(t), session, nil)
	}
	finish := func(when string, letters int) {
		t.Helper()
		if waits, err := rig.relays.finishReturnOnce(testwait.Context(t), session); err != nil || waits {
			t.Fatalf("%s: the listener waits %t, %v; want it to be done", when, waits, err)
		}
		if told := len(rig.storedLetters(t)); told != letters {
			t.Fatalf("%s: %d letters are stored, want %d", when, told, letters)
		}
	}
	names(func(s *native.TransferStart) {
		s.Back = &native.TransferBack{Places: &native.TransferPlaces{Since: compared, Until: compared.Add(time.Hour)}}
	})
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	send, notSent := rig.relays.cfg.publishDeadLetter, errors.New("not sent")
	rig.relays.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return notSent }
	if _, err := rig.relays.finishReturnOnce(testwait.Context(t), session); !errors.Is(err, notSent) {
		t.Fatalf("the listener's letter ended with %v, want %v", err, notSent)
	}
	if noted, _ := rig.deps.known.Get(session); noted.Returned == nil || noted.Returned.Letter == nil || noted.Returned.Told {
		t.Fatalf("control: the listener noted %+v, want a letter that was not sent", noted.Returned)
	}
	rig.relays.cfg.publishDeadLetter = send
	names(func(*native.TransferStart) {})
	finish("once the comparison found no loss", 0)
	names(func(s *native.TransferStart) {
		s.Lost = []native.TransferLoss{{Since: compared.Add(time.Hour)}}
	})
	finish("once the record names a later loss", 1)
}

func TestALossThatIsNamedWhileASessionSleepsIsToldOnceItWakes(t *testing.T) {
	t.Parallel()
	const session, another = "ses_asleep", "ses_took_its_place"
	rig, records := newReturnRig(t, session)
	start, lost := rig.store(t, otherTopic), time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	names := func(back *native.TransferBack) {
		t.Helper()
		records.putReturned(t, session, rig.streamID(t), start, func(s *native.TransferStart) {
			s.Lost, s.Back = []native.TransferLoss{{Since: lost}}, back
		})
		records.delivery.askSide(testwait.Context(t), session, nil)
		records.delivery.pathMoved(session)
		records.delivery.returned.work.Wait()
	}
	wakes := func(epoch string, letters int) []contracts.Envelope {
		t.Helper()
		rig.subscribe(t, consumerRegistration(session, epoch))
		records.delivery.returned.work.Wait()
		stored := rig.storedLetters(t)
		if len(stored) != letters {
			t.Fatalf("after the registration in %s the letters are %+v, want %d", epoch, stored, letters)
		}
		return stored
	}
	sleeps := func() {
		t.Helper()
		rig.deregister(t, session, "")
		rig.requireNoConsumer(t, session)
	}
	names(nil)
	wakes("epoch-1", 1)

	sleeps()
	earlier := lost.Add(-time.Hour)
	names(&native.TransferBack{Places: &native.TransferPlaces{Since: earlier, Until: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}})
	names(nil)
	wakes("epoch-2", 1)

	sleeps()
	names(&native.TransferBack{WentTo: &native.TransferWentTo{SessionID: another, Since: earlier}})
	if letters := wakes("epoch-3", 2); letters[0].EventID == letters[1].EventID || !strings.Contains(letters[1].Payload, another) {
		t.Fatalf("the letters are %+v, want a second one of its own that names %s", letters, another)
	}
	sleeps()
	wakes("epoch-4", 2)
}

func TestAReturnThatLeavesNothingBehindHasNoLetter(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_had_finished"
	rig, records := newReturnRig(t, sessionID)
	records.delivery.returned.ctx = nil
	records.putReturned(t, sessionID, rig.streamID(t), rig.store(t, otherTopic), func(*native.TransferStart) {})
	records.delivery.askSide(testwait.Context(t), sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if waits, err := rig.relays.finishReturnOnce(testwait.Context(t), sessionID); waits || err != nil {
		t.Fatalf("the listener waits %t, %v; want it done", waits, err)
	}
	reports := rig.storedReady(t, "infra")
	if letters := rig.storedLetters(t); len(letters) != 0 || len(reports) != 1 || reports[0].MissingSince != nil {
		t.Fatalf("the letters are %+v and the reports %+v; want no letter and one report with no time", letters, reports)
	}

	waiting := newNoticeIdentity()
	if err := rig.relays.noteReturn(testwait.Context(t), sessionID, 2, func(done *session.KnownReturn) { done.Told, done.Letter = false, &waiting }); err != nil {
		t.Fatal(err)
	}
	change, err := records.delivery.paths.ReadReturn(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	told := func() bool {
		known, _ := rig.relays.cfg.known.Get(sessionID)
		return known.Returned != nil && known.Returned.Told
	}
	if waits, err := rig.relays.tellSessionOfReturn(testwait.Context(t), sessionID, change, time.Time{}, session.KnownReturn{}, nil); !waits || err != nil || told() {
		t.Fatalf("after another listener noted a letter that this one's read of the record does not know, it waits %t, %v, and the letter counts as sent: %t; want it to read the record again", waits, err, told())
	}
	if waits, err := rig.relays.finishReturnOnce(testwait.Context(t), sessionID); waits || err != nil || !told() {
		t.Fatalf("where the record still names no loss, the listener waits %t, %v, and is done: %t; want it done", waits, err, told())
	}
}

func TestAReturnNamesATopicThatThisPathDoesNotBring(t *testing.T) {
	t.Parallel()
	const sessionID, everything = "ses_followed_everything", "notifications.>"
	rig, records := newReturnRig(t, sessionID)
	records.delivery.returned.ctx = nil
	records.putReturned(t, sessionID, rig.streamID(t), rig.store(t, otherTopic), func(s *native.TransferStart) { s.Topics = append(s.Topics, everything) })
	records.delivery.askSide(testwait.Context(t), sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	for range 2 {
		if waits, err := rig.relays.finishReturnOnce(testwait.Context(t), sessionID); waits || err != nil {
			t.Fatalf("the listener waits %t, %v; want it done", waits, err)
		}
	}
	if row, _ := rig.deps.registry.Cached(sessionID); !slices.Contains(row.Topics, otherTopic) || slices.Contains(row.Topics, everything) {
		t.Fatalf("the session follows %q, want %s and not %s", row.Topics, otherTopic, everything)
	}
	const line = "\n- Your session no longer follows notifications.>, because this path does not bring it. Follow narrower topics instead.\nYour session gets all other new messages as usual."
	if letters := rig.storedLetters(t); len(letters) != 1 || !strings.Contains(letters[0].Payload, line) {
		t.Fatalf("the letters are %+v, want one that says %q", letters, line)
	}
}

func TestAReturnToAnUnknownPlaceSaysFromWhenMailComes(t *testing.T) {
	t.Parallel()
	for name, reason := range map[string]native.FloorUnknownReason{
		"from the first message after the start":                                            native.FloorUnknownUnreadable,
		"from the change, where the log ends at the start, and that its topics are unknown": native.FloorUnknownNoList,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const session, topics = "ses_place_unknown", "Envoy no longer knows which topics your session followed last, so check which topics it follows now."
			isListed, after := reason != native.FloorUnknownNoList, 0
			if isListed {
				after = 2
			}
			rig, records := newReturnRig(t, session)
			records.delivery.returned.ctx = nil
			start := rig.store(t, otherTopic)
			for range after {
				rig.store(t, otherTopic)
			}
			records.putReturned(t, session, rig.streamID(t), start, func(s *native.TransferStart) {
				s.Source, s.Reason = native.StartSourceNone, reason
			})
			records.delivery.askSide(testwait.Context(t), session, nil)
			change, err := records.delivery.paths.ReadReturn(testwait.Context(t), session)
			if err != nil {
				t.Fatal(err)
			}
			want := change.At
			if after > 0 {
				stored, err := readStoredFrom(testwait.Context(t), rig.harness.client, ">", start+1)
				if err != nil || len(stored) != after {
					t.Fatalf("the log keeps %d messages after %d, %v; want %d", len(stored), start, err, after)
				}
				want = stored[0].Time
			}
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			if _, err := rig.relays.finishReturnOnce(testwait.Context(t), session); err != nil {
				t.Fatal(err)
			}
			reports := rig.storedReady(t, "infra")
			if len(reports) != 1 || reports[0].MissingSince == nil || *reports[0].MissingSince != want.UnixMilli() {
				t.Errorf("the project's wake lane holds the reports %+v, want one with mail missing since %s", reports, want)
			}
			line := "Messages from " + shownTime(want) + " on can come again, and older ones can be missing."
			if letters := rig.storedLetters(t); len(letters) != 1 || !strings.Contains(letters[0].Payload, line) || strings.Contains(letters[0].Payload, topics) == isListed {
				t.Errorf("the letters are %+v, want one that says %q, and %q only after %s", letters, line, topics, native.FloorUnknownNoList)
			}
		})
	}
}
