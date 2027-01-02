//go:build testhooks

package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

const sidesPastTheHour = roleKeepWindow + time.Minute

func (r *sidesRig) sweepsAfter(t *testing.T, ahead time.Duration) string {
	t.Helper()
	return r.sweepsAfterUnder(testwait.Context(t), ahead)
}

func (r *sidesRig) sweepsAfterUnder(ctx context.Context, ahead time.Duration) string {
	swept, logs := *r.deps.delivery, &logtest.Buffer{}
	swept.logger = logging.NewWithWriter("test", logs)
	swept.now = func() time.Time { return time.Now().Add(ahead) }
	sweepOnce(ctx, swept)
	return logs.String()
}

func (r *sidesRig) newestInLane(t *testing.T) uint64 {
	t.Helper()
	stored, err := r.harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(sidesRole))
	if err != nil {
		t.Fatal(err)
	}
	return stored.Sequence
}

func (r *sidesRig) requireLane(t *testing.T, when string, want bus.KeptRoleCursor) {
	t.Helper()
	read, err := r.harness.client.ReadKeptRoleCursor(testwait.Context(t), sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	read.Cursor.EndID = ""
	if !reflect.DeepEqual(read.Cursor, want) {
		t.Errorf("%s the lane's record is %+v, want %+v", when, read.Cursor, want)
	}
}

func (r *sidesRig) requireMarked(t *testing.T, when string, sequence uint64) {
	t.Helper()
	read, err := r.harness.client.ReadKeptRoleCursor(testwait.Context(t), sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	if read.Cursor.Claiming != sequence || read.Cursor.DeadLetter == "" || read.Cursor.Kept >= sequence {
		t.Errorf("%s the lane's record is %+v, want the mark of the end of the message at %d", when, read.Cursor, sequence)
	}
}

func (r *sidesRig) requireTold(t *testing.T, when string, want int) {
	t.Helper()
	if told := r.storedFor(t, sidesOther); len(told) != want {
		t.Errorf("%s the sender is told %+v, want %d letters", when, told, want)
	}
}

func (r *sidesRig) readsTheNotes(t *testing.T) {
	t.Helper()
	for _, key := range roleKeys {
		if err := r.deps.sides.look(testwait.Context(t), key); err != nil {
			t.Fatalf("UNKNOWN: the listener did not read %s: %v", key, err)
		}
	}
}

func notFinished(group roles.Group) roles.Group {
	group.StartedAt = time.Now()
	return group
}

func placedAt(group roles.Group, place rolelease.Place) roles.Group {
	group.Place = place
	return group
}

func TestTheLaneEndsWithoutAWordWhatThePlaceSaysIsDoneAndKeepsEachOtherMessage(t *testing.T) {
	t.Parallel()
	for _, side := range []roles.Group{onListener(), onService()} {
		t.Run(string(side.Side), func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			lane := func(body []byte, options ...natsgo.PubOpt) {
				t.Helper()
				if _, err := rig.harness.client.JS().Publish(bus.KeptRoleSubject(sidesRole), body, options...); err != nil {
					t.Fatal(err)
				}
			}
			rig.keepAtListener(t, "done")
			lane([]byte("no envelope"))
			place := rolelease.Place{Number: rig.newestInLane(t), At: time.Now(), Void: []string{strings.Repeat("a", 64)}}
			lane(marshalListenerEnvelope(t, passEnvelope(sidesRole, "agent", sidesOther, "void", "a copy that is void")), natsgo.MsgId(place.Void[0]))
			done := rig.newestInLane(t)
			later := rig.keepAtListener(t, "later")

			rig.serveAtOnce(t, onListener(sidesSmall), placedAt(side, place))
			said := rig.sweepsAfter(t, 0)
			if strings.Contains(said, "cannot be decoded") || strings.Contains(said, `"level":"ERROR"`) {
				t.Errorf("the listener reports a message that is done:\n%s", said)
			}
			rig.requireLane(t, "once the listener has passed over what is done,", bus.KeptRoleCursor{Kept: done})
			rig.requireTold(t, "for a message that is done", 0)

			if side.Side != roles.GroupListener {
				rig.serveAtOnce(t, onListener(sidesSmall), placedAt(onListener(), place))
			}
			rig.takes(t, token, sidesHolder, sidesRole)
			testwait.Eventually(t, "the holder to get the message that is not done", func() bool { return len(rig.storedFor(t, sidesHolder)) != 0 })
			rig.awaitHandoverIdle(t, sidesRole)
			if handed := rig.storedFor(t, sidesHolder); len(handed) != 1 || handed[0].PayloadSummary != later.PayloadSummary || handed[0].DedupeKey == "" {
				t.Errorf("the holder gets %+v, want the one message that is not done", handed)
			}
			rig.requireTold(t, "after all", 0)
		})
	}
}

func TestTheRelayPassesOverWhatThePlaceSaysIsDoneAndKeepsEachOtherMessage(t *testing.T) {
	t.Parallel()
	relay := startSidesRelay(t, onListener(), sidesNakDelay)
	relay.takes(t, relay.holder, sidesHolder, sidesRole)
	relay.serveAtOnce(t, onListener(sidesSmall), onService())
	mail := relay.roleMail(t, 3)
	relay.areGivenBackAgain(t, mail)

	place := rolelease.Place{Number: mail[0].seq, At: time.Now()}
	relay.serveAtOnce(t, onListener(sidesSmall), placedAt(onService(), place))
	testwait.Eventually(t, "the relay to pass over the message that is done", func() bool {
		info, err := relay.consumers.Info(testwait.Context(t), sidesHolder)
		return err == nil && info.AckFloor.Stream >= mail[0].seq
	})
	relay.areGivenBackAgain(t, mail[1:])
	relay.requireWaiting(t, "behind the place", mail[1:])

	relay.serveAtOnce(t, onListener(sidesSmall), placedAt(onListener(), place))
	relay.hears(t, "the holder to receive the messages behind the place", mail[1:]...)
	requireNoneHeard(t, relay.heard, "after the way back the session", mail[0].event)
	relay.requireNotCopied(t, mail[0])
	if told := relay.storedFor(t, sidesWriter); len(told) != 0 {
		t.Errorf("the sender is told %+v, want no word", told)
	}
}

func (r *sidesRig) passesOnce(t *testing.T) (bus.TakeoverRecord, error) {
	t.Helper()
	ctx, cfg := testwait.Context(t), *r.deps.delivery
	stored := func() bus.StoredTakeoverRecord {
		t.Helper()
		records, err := cfg.client.TakeoverRecords(ctx, sidesRole)
		if err != nil || len(records) != 1 {
			t.Fatalf("UNKNOWN: the takeover records of %s are %+v: %v", sidesRole, records, err)
		}
		return records[0]
	}
	_, err := runTakeoverPass(ctx, cfg, stored())
	return stored().Record, err
}

func TestATakeoverGivesOutAnOldMessageOnlyInAMoveAndOnlyWhereItKnowsThatNobodyReadIt(t *testing.T) {
	t.Parallel()
	const ahead = maxRoleKeepWindow + 2*time.Hour
	for _, row := range []struct {
		name  string
		group roles.Group
		known bool
		gives bool
	}{
		{"no move, and nobody knows what was read", onListener(), false, false},
		{"no move, and the message is unread", onListener(), true, false},
		{"a move, and nobody knows what was read", notFinished(onListener()), false, false},
		{"a move, and the message is unread", notFinished(onListener()), true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), row.group)
			ctx, cfg := testwait.Context(t), *rig.deps.delivery
			if row.known {
				if _, err := rig.deps.consumers.consumers.Ensure(ctx, sidesHolder, sessionConsumerFilter(sidesHolder, nil), 1); err != nil {
					t.Fatal(err)
				}
			}
			if floor, known, err := cfg.client.SessionReadFloor(ctx, sidesHolder); err != nil || known != row.known || floor != 0 {
				t.Fatalf("UNKNOWN: the former holder has read up to %d, known %t (%v), want 0, known %t", floor, known, err, row.known)
			}
			mail := rig.roleMail(t, 1)
			rig.deps.delivery.now = func() time.Time { return time.Now().Add(ahead) }
			cfg = *rig.deps.delivery
			record := bus.TakeoverRecord{Role: sidesRole, Previous: sidesHolder, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
			if err := cfg.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(sidesRole, sidesHolder, "one"), record); err != nil {
				t.Fatal(err)
			}
			reconnects := func() {
				t.Helper()
				rig.deps.sides.stores.forget(roleCutoffSubject(contracts.CutoffRest, sidesRole))
				if rig.deps.sides.mayEndForAge(sidesRole, false) {
					t.Fatal("UNKNOWN: the listener knows the cutoff, though it has not read it on this connection")
				}
			}

			reconnects()
			if unread, err := (&reapedRoleLook{cfg: cfg}).holdsUnread(ctx, sidesRole, sidesHolder); err != nil || unread != row.gives {
				t.Errorf("the reaper finds unread mail %t (%v), want %t", unread, err, row.gives)
			}
			reconnects()
			if unread, err := handoverUnread(ctx, cfg, record); err != nil || unread != row.gives {
				t.Errorf("a handover that waits finds unread mail %t (%v), want %t", unread, err, row.gives)
			}
			reconnects()
			if _, err := rig.passesOnce(t); err != nil {
				t.Fatal(err)
			}
			if given := rig.copiesInLane(t, mail[0].event) != 0; given != row.gives {
				t.Errorf("the takeover gave the message out: %t, want %t", given, row.gives)
			}
		})
	}
}

func TestTheFormerHoldersMessageThatAMoveHasCarriedOverIsGivenOutByNoPass(t *testing.T) {
	t.Parallel()
	requireCopies := func(t *testing.T, rig *sidesRig, when string, mail relayedMail, want int) {
		t.Helper()
		if copies := rig.copiesInLane(t, mail.event); copies != want {
			t.Errorf("%s the lane holds the message at %d %d times, want %d", when, mail.seq, copies, want)
		}
	}
	t.Run("a takeover after the way back", func(t *testing.T) {
		t.Parallel()
		rig := newSidesRig(t, onListener(sidesSmall), onListener())
		ctx, cfg := testwait.Context(t), *rig.deps.delivery
		carried := rig.roleMail(t, 1)[0]
		record := bus.TakeoverRecord{Role: sidesRole, Previous: sidesHolder, ClaimedAt: time.Now().UnixMilli()}
		if err := cfg.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(sidesRole, sidesHolder, "one"), record); err != nil {
			t.Fatal(err)
		}
		passesTwice := func() {
			t.Helper()
			for range 2 {
				if _, err := rig.passesOnce(t); err != nil {
					t.Fatal(err)
				}
			}
		}
		passesTwice()
		requireCopies(t, rig, "before the move", carried, 1)
		rig.serve(t, onListener(sidesSmall), onService())
		if record, err := rig.passesOnce(t); err != nil || record.Next != 0 {
			t.Fatalf("UNKNOWN: while the service serves, the pass leaves the record %+v (%v), want it set back", record, err)
		}
		rig.serve(t, onListener(sidesSmall), placedAt(onListener(), rolelease.Place{Number: rig.lastInLog(t), At: time.Now()}))
		if unread, err := (&reapedRoleLook{cfg: cfg}).holdsUnread(ctx, sidesRole, sidesHolder); err != nil || unread {
			t.Errorf("the reaper finds unread mail %t (%v), want none: the move has carried it over", unread, err)
		}
		later := rig.roleMail(t, 1)[0]
		passesTwice()
		requireCopies(t, rig, "after the way back", carried, 1)
		requireCopies(t, rig, "after the way back", later, 1)
	})
	t.Run("a handover while the service serves", func(t *testing.T) {
		t.Parallel()
		rig := newSidesRig(t, onListener(sidesSmall), onListener())
		registerScoped(t, rig.deps.known, sidesPerson, []string{"INFRA"}, sidesHolder, sidesOther)
		mail := rig.roleMail(t, 2)
		place := rolelease.Place{Number: mail[0].seq, At: time.Now()}
		rig.serveAtOnce(t, onListener(sidesSmall), placedAt(onService(), place))
		record := bus.TakeoverRecord{Role: sidesRole, Previous: sidesHolder, ClaimedAt: time.Now().UnixMilli(), FloorMissed: true}
		if err := rig.harness.client.WriteHandoverRecord(testwait.Context(t), bus.HandoverSubject(sidesRole, sidesHolder, sidesOther), record); err != nil {
			t.Fatal(err)
		}
		stopped, err := rig.passesOnce(t)
		if away, is := awayOf(err); !is || away.why != roleAtService || stopped.Next != mail[1].seq {
			t.Errorf("the pass ends at %d with %v, want it to stop at %d, which no move has carried over", stopped.Next, err, mail[1].seq)
		}
		rig.serve(t, onListener(sidesSmall), placedAt(onListener(), place))
		if _, err := rig.passesOnce(t); err != nil {
			t.Fatal(err)
		}
		requireCopies(t, rig, "after the way back", mail[0], 0)
		requireCopies(t, rig, "after the way back", mail[1], 1)
	})
}

func TestNoMessageOfARoleEndsForItsAgeWhileAMoveOfItsGroupIsNotFinished(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		during, after roles.Group
	}{
		{"before the stop", notFinished(onListener()), onListener()},
		{"in the stop", movingFrom(roles.GroupListener), onService()},
		{"in the stop of a way back", movingFrom(roles.GroupService), onListener()},
		{"after the opening", notFinished(onService()), onService()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.keepAtListener(t, "old")
			rig.serve(t, onListener(sidesSmall), row.during)
			rig.sweepsAfter(t, sidesPastTheHour)
			rig.requireLane(t, "during the move", bus.KeptRoleCursor{})
			rig.requireTold(t, "during the move", 0)

			rig.serve(t, onListener(sidesSmall), row.after)
			for range 2 {
				rig.sweepsAfter(t, sidesPastTheHour)
				rig.requireLane(t, "after the move", bus.KeptRoleCursor{Kept: rig.newestInLane(t)})
				rig.requireTold(t, "after the move", 1)
			}
		})
	}
}

func TestAnOldMessageOfARoleStillReachesItsHolderWhileAMoveIsNotFinished(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	rig.awaitHandoverIdle(t, sidesRole)
	rig.keepAtListener(t, "old")
	rig.serve(t, onListener(sidesSmall), notFinished(onListener()))
	rig.sweepsAfter(t, sidesPastTheHour)
	if handed := rig.storedFor(t, sidesHolder); len(handed) != 1 {
		t.Errorf("the holder gets %+v, want the message that the move keeps from its end", handed)
	}
	rig.requireTold(t, "during the move", 0)
}

func TestTheLogRefusesTheNoticeOfAnEndOnceTheGroupIsCutOff(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"agent", "dispatch"} {
		for _, row := range []struct {
			name string
			then func(done rolelease.Place) roles.Group
			told int
		}{
			{"the group has moved with the message", func(done rolelease.Place) roles.Group { return placedAt(onService(), done) }, 0},
			{"the stop is given up", func(rolelease.Place) roles.Group { return onListener() }, 1},
		} {
			t.Run(source+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newSidesRig(t, onListener(sidesSmall), onListener())
				rig.register(t, sidesOther, "epoch-1", "INFRA")
				item := passEnvelope(sidesRole, source, sidesOther, "marked", "a text that waits")
				if source == "dispatch" {
					item.SourceSession = ""
				}
				kept, err := keepRoleMessage(*rig.deps.delivery, sidesRole, item, bus.Keep{})
				if err != nil {
					t.Fatal(err)
				}
				told := func() int {
					t.Helper()
					if source == "dispatch" {
						return int(rig.storedByTheListener(t)[bus.KeptExpiredSubject(sidesRole)])
					}
					return len(rig.storedFor(t, sidesOther))
				}
				cuts := 0
				cutOff := func() {
					if cuts++; cuts == 1 {
						rig.leaves(t, roles.GroupListener, row.then(rolelease.Place{Number: kept.sequence, At: time.Now()}))
					}
				}
				letter, expiry := rig.deps.delivery.publishDeadLetter, rig.deps.delivery.publishExpiryNotice
				rig.deps.delivery.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
					cutOff()
					return letter(ctx, subject, item, msgID)
				}
				rig.deps.delivery.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
					cutOff()
					return expiry(ctx, notice)
				}

				said := rig.sweepsAfter(t, sidesPastTheHour)
				if cuts != 1 {
					t.Fatalf("UNKNOWN: the listener tried %d notices, want the one that the cutoff comes before", cuts)
				}
				if got := told(); got != 0 {
					t.Errorf("behind the cutoff the log took %d notices, want none", got)
				}
				rig.requireMarked(t, "behind the cutoff", kept.sequence)
				if !strings.Contains(said, roleEndWaitsLine) || strings.Contains(said, `"level":"ERROR"`) {
					t.Errorf("the listener says of an end that the log refused:\n%s", said)
				}

				rig.readsTheNotes(t)
				for range 2 {
					rig.sweepsAfter(t, sidesPastTheHour)
					rig.requireLane(t, "after the stop", bus.KeptRoleCursor{Kept: kept.sequence})
					if got := told(); got != row.told {
						t.Errorf("after the stop the log holds %d notices, want %d", got, row.told)
					}
				}
			})
		}
	}
}

func TestAfterARestartTheMissingNoticeOfAnEndIsSentButNoneForAMessageThatIsDone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		then func(done rolelease.Place) roles.Group
		told int
	}{
		{"the listener serves", func(rolelease.Place) roles.Group { return onListener() }, 1},
		{"the listener serves before a stop", func(rolelease.Place) roles.Group { return notFinished(onListener()) }, 1},
		{"the place has the message", func(done rolelease.Place) roles.Group { return placedAt(onListener(), done) }, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.keepAtListener(t, "marked")
			sequence := rig.newestInLane(t)
			letter := rig.deps.delivery.publishDeadLetter
			running, stop := context.WithCancel(testwait.Context(t))
			rig.deps.delivery.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
				stop()
				return context.Canceled
			}
			rig.sweepsAfterUnder(running, sidesPastTheHour)
			rig.requireMarked(t, "before the restart", sequence)
			rig.requireTold(t, "before the restart", 0)

			rig.deps.delivery.publishDeadLetter, rig.deps.delivery.roleKeepDrains = letter, newRoleKeepGuards()
			rig.serve(t, onListener(sidesSmall), movingFrom(roles.GroupListener))
			rig.sweepsAfter(t, sidesPastTheHour)
			rig.requireMarked(t, "in a stop", sequence)
			rig.requireTold(t, "in a stop", 0)

			rig.serve(t, onListener(sidesSmall), row.then(rolelease.Place{Number: sequence, At: time.Now()}))
			for range 2 {
				rig.sweepsAfter(t, sidesPastTheHour)
				rig.requireLane(t, "after the restart", bus.KeptRoleCursor{Kept: sequence})
				rig.requireTold(t, "after the restart", row.told)
			}
		})
	}
}

func TestAnEndWithoutANoteKeepsItsMarkOnceACutoffOfEitherGroupStands(t *testing.T) {
	t.Parallel()
	for _, group := range []contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest} {
		t.Run(string(group), func(t *testing.T) {
			t.Parallel()
			rig := newSidesRigWithoutNotes(t)
			js, err := rig.admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			rig.keepAtListener(t, "marked")
			sequence, tries := rig.newestInLane(t), 0
			letter := rig.deps.delivery.publishDeadLetter
			rig.deps.delivery.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
				if tries++; tries == 1 {
					if _, err := js.Publish(roleCutoffSubject(group, sidesRole), contracts.CutoffValue(7)); err != nil {
						t.Error(err)
					}
				}
				return letter(ctx, subject, item, msgID)
			}
			for range 2 {
				rig.sweepsAfter(t, sidesPastTheHour)
				rig.requireMarked(t, "behind the cutoff", sequence)
			}
			if tries != 1 {
				t.Errorf("the listener tried %d notices, want none once it knows of the cutoff", tries)
			}
		})
	}
}
