package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAMessageThatOutgrowsTheLimitWhenCopiedHoldsBackNoneBehindIt stores the largest message that fits the
// server's max payload where it stands. What Envoy adds to its next copy takes that copy past the limit,
// whether or not it names where the message was first published.
func TestAMessageThatOutgrowsTheLimitWhenCopiedHoldsBackNoneBehindIt(t *testing.T) {
	t.Parallel()
	const previous = "ses_sized_outgrown"
	own, holder := contracts.LegacyAgentSubject(previous), contracts.LegacyAgentSubject(sizedHolder)
	for _, row := range []struct {
		name, path, role string
		on               func(role string) (from, to, origin string)
		move             func(t *testing.T, rig *sizedRig, role string)
	}{
		{
			"the kept lane's forward to the holder", originCopyDrain, "sized-outgrown-drain",
			func(role string) (string, string, string) {
				return bus.KeptRoleSubject(role), holder, contracts.RoleTopicPrefix + role
			},
			func(t *testing.T, rig *sizedRig, role string) {
				if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
					t.Errorf("drain role %s's lane: %v", role, err)
				}
			},
		},
		{
			"the sweep's hand-over of the lane it walked", originCopyDrain, "sized-outgrown-sweep",
			func(role string) (string, string, string) {
				return bus.KeptRoleSubject(role), holder, contracts.RoleTopicPrefix + role
			},
			func(t *testing.T, rig *sizedRig, role string) {
				sweep := newKeptRoleSweep()
				sweepAgain(t, rig.cfg, sweep)
				walk := rig.cfg.roleKeepDrains.walked.Load()
				if walk == nil || len(walk.lanes[role][0]) != 2 {
					t.Fatalf("the sweep left the drains the walk %+v, want one with both messages of role %s", walk, role)
				}
				sweepAgain(t, rig.cfg, sweep)
				if sweep.from <= walk.last.Sequence {
					t.Errorf("the next sweep starts at %d, want it past both messages, the last at %d", sweep.from, walk.last.Sequence)
				}
			},
		},
		{
			"the takeover's copy to the kept lane", originCopyTakeover, "sized-outgrown-pass",
			func(role string) (string, string, string) {
				return own, bus.KeptRoleSubject(role), contracts.RoleTopicPrefix + role
			},
			func(t *testing.T, rig *sizedRig, role string) { rig.handOver(t, role, previous, sizedHolder) },
		},
		{
			"the hand-over to the successor", originCopyHandover, "sized-outgrown-hand",
			func(string) (string, string, string) { return own, holder, own },
			func(t *testing.T, rig *sizedRig, role string) { rig.handOver(t, role, previous, sizedHolder) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSizedRig(t)
			claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, row.role, nil)
			from, to, origin := row.on(row.role)
			store := func(length int) (contracts.Envelope, error) {
				item := listenerCopy(row.role, sizedSender, "a stored message")
				if row.path == originCopyHandover {
					item.Topic = own
				}
				item.DedupeKey, item.Payload = id.New()[:6], sizedPayload(length)
				_, err := rig.harness.client.PublishStoredAckKeptFor(testwait.Context(t), from, item, item.DedupeKey, bus.ForwardKeep(origin, bus.Keep{}))
				return item, err
			}
			large, err := store(sizedCap)
			for length := sizedCap - 1; copyTooLarge(err); length-- {
				large, err = store(length)
			}
			if err != nil {
				t.Fatalf("store the largest message that fits: %v", err)
			}
			next, err := store(1)
			if err != nil {
				t.Fatalf("store the message behind it: %v", err)
			}

			row.move(t, rig, row.role)

			moved := storedEnvelopes(t, rig.harness.client, to)
			if copiesOf(moved, large.EventID) != 0 || copiesOf(moved, next.EventID) != 1 {
				t.Errorf("%s holds %d copies of the message that outgrew the limit and %d of the one behind it, want 0 and 1",
					to, copiesOf(moved, large.EventID), copiesOf(moved, next.EventID))
			}
			letters := sentTo(t, rig.harness.client, sizedSender)
			if len(letters) != 1 || letters[0].SourceEventID != large.EventID || strings.Contains(letters[0].Payload, "first published") {
				t.Fatalf("the sender got %+v, want one letter for %s that does not blame where it was first published", letters, large.EventID)
			}
			want := letterText{hides: []string{previous, sizedHolder}, role: true, received: true}
			switch row.path {
			case originCopyDrain:
				want.received, want.shorter = false, true
				requireLetterText(t, letters[0], want)
			case originCopyTakeover:
				requireOriginLetter(t, letters[0], "role "+row.role, want)
			case originCopyHandover:
				want.hides, want.role = []string{sizedHolder}, false
				requireOriginLetter(t, letters[0], "session "+previous, want)
				if said := letters[0].PayloadSummary; !strings.Contains(said, "to session "+previous+":") {
					t.Errorf("the letter's summary is %q, want it to name %s, which the sender addressed", said, previous)
				}
			}
			if got := originCopyEnded.FindAllString(metricsBody(t, rig.harness), -1); len(got) != 1 || !strings.Contains(got[0], `path="`+row.path+`"} 1`) {
				t.Errorf("the listener counts %v, want one message ended by %s", got, row.path)
			}
		})
	}
}

// TestATakeoversLetterForAnOutgrownCopyHidesAFormerHolder holds a takeover that cannot copy a message to
// its role because the copy is too large whatever its headers. Its sender may not see the session that held
// the role, whose project is private: the letter says that a session may have the message, and not which.
func TestATakeoversLetterForAnOutgrownCopyHidesAFormerHolder(t *testing.T) {
	t.Parallel()
	const role, former, person = "outgrown-hidden", "ses_outgrown_hidden", "person:ada@example.com"
	rig := newSizedRig(t)
	registerScoped(t, rig.cfg.known, person, []string{"PRIV"}, former)
	registerScoped(t, rig.cfg.known, person, nil, sizedHolder)
	sender := &privateHold{allowed: []string{"INFRA"}, source: listedCopy("PRIV")}
	if hidden, err := sender.hidesSession(rig.cfg.sessions, rig.cfg.known, former); err != nil || !hidden {
		t.Fatalf("the rule hides %s from the sender: %t (%v), want true", former, hidden, err)
	}
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
	item := listenerCopy(role, sizedSender, "the message")
	rig.store(t, contracts.LegacyAgentSubject(former), item, item.DedupeKey, "")
	rig.cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		return bus.StoredAck{}, &bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
	}

	passHandover(t, rig.harness.client, rig.cfg, role, former, sizedHolder)

	letters := sentTo(t, rig.harness.client, sizedSender)
	if len(letters) != 1 || letters[0].SourceEventID != item.EventID {
		t.Fatalf("the sender got %+v, want one letter for %s", letters, item.EventID)
	}
	body := string(marshalListenerEnvelope(t, letters[0]))
	if strings.Contains(body, former) || !strings.Contains(body, " may have received the message") {
		t.Errorf("the letter is %s, want it to say that a session may have received the message and not to name %s", body, former)
	}
}

// TestARoleMessageTheRelayCannotCopyReachesTheSessionThatTakesItsRoleBack holds a restarted session's
// relay over a role message that it meets while nobody holds the role. The message behind it arrives at
// once, and the role message arrives once the session takes its role back, also where its copy to the kept
// lane is too large whatever its headers.
func TestARoleMessageTheRelayCannotCopyReachesTheSessionThatTakesItsRoleBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		tooLarge bool
	}{
		{name: "a copy that fits the kept lane"},
		{name: "a copy too large whatever its headers", tooLarge: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, reader = "taken-back", "ses_taken_back"
			rig := newRelayRigPatient(t, func(m *sessionRelays) { m.nakDelay = 200 * time.Millisecond })
			if row.tooLarge {
				setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: func(string, uint64) error {
					return &bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
				}})
			}
			standIn := startSessionStandIn(t, rig.url, reader, func(relayedFrame) []string { return []string{bus.RelayReplyDone} })
			rig.subscribe(t, consumerRegistration(reader, "epoch-1"))
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "taken-back-"+id.New())
			if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(reader), marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("store the role message on the session's subject: %v", err)
			}
			rig.noneThroughMarker(t, standIn, reader)
			if requireOriginCopiesEnded(t, rig.harness, "WARN", originCopyRelay, item.EventID, 0); t.Failed() {
				t.Fatal("the relay ended the role message, so the session cannot get it once it takes the role back")
			}

			if _, _, err := rig.harness.registry.SetRole(reader, rig.harness.config.machineID, role, false); err != nil {
				t.Fatalf("take %s back: %v", role, err)
			}
			startHandover(rig.harness.config, role, runKeptRoleDrain)

			if got := standIn.receive(t, 1)[0]; got.item.EventID != item.EventID {
				t.Errorf("the session received event %s after it took %s back, want the role's message %s", got.item.EventID, role, item.EventID)
			}
		})
	}
}
