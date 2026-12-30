//go:build testhooks

package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
)

func TestALossOfASlackMessageIsToldOnlyWhereItsChannelMayBeRead(t *testing.T) {
	t.Parallel()
	access, rig := privateExpiryRig(t)
	back := expiryReturn{topics: []string{"notifications.slack.>"}, resume: &rig.resume}
	rig.requireNoLoss(t, "before the losses", back)
	private := rig.store(t, "notifications.slack.T123.C123.message")
	public := rig.store(t, "notifications.slack.T123.C999.message")
	rig.pass(t, walkedAge)
	rig.ageOut(t, public)

	access.writeSlackEntry(t, `123 committed`)
	rig.requireNoLoss(t, "while PRIV's channels are unknown", back)

	access.writeSlackEntry(t, `123 committed ["C123"]`)
	told := rig.requireLoss(t, "with the first message's channel private", back, public)
	if named := rig.reported(t, rig.sessionID, *told); slices.Contains(named, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: private}) {
		t.Errorf("with the channel of the message at %d private, the notice %+v names %+v, want no loss of that channel", private, *told, named)
	}
	rig.requireNoLoss(t, "at the public loss's confirmation", back.confirming(told))

	access.writeSlackEntry(t, `123 committed ["C456"]`)
	rig.takes(t)
	rig.requireLoss(t, "once PRIV names another channel", back, private)
}

func TestSlackLossRecordedWithoutChannelsWaitsForItsReadersAccess(t *testing.T) {
	t.Parallel()
	access, rig := privateExpiryRig(t)
	back := expiryReturn{topics: []string{"notifications.slack.>", "notifications.team.>"}, resume: &rig.resume}
	rig.requireNoLoss(t, "before the loss", back)
	lost := rig.store(t, "notifications.slack.T123.C123.message")
	rig.pass(t, walkedAge)
	if err := rig.deps.known.UpdateExpiry(t.Context(), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
		for i := range record.Expiry.Owed {
			record.Expiry.Owed[i].AccessFacts.SlackChannels = nil
		}
		for i := range record.Expiry.Open {
			record.Expiry.Open[i].AccessFacts.SlackChannels = nil
		}
		return nil
	}); err != nil {
		t.Fatalf("store the loss's facts without its channels: %v", err)
	}
	public := rig.store(t, "notifications.team.public")
	rig.pass(t, walkedAge)
	rig.ageOut(t, public)
	access.writeSlackEntry(t, `123 committed ["C123"]`)
	told := rig.requireLoss(t, "the public loss beside the old facts that could name PRIV's channel", back, public)
	if named := rig.reported(t, rig.sessionID, *told); slices.Contains(named, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: lost}) {
		t.Errorf("the public notice names the old private-channel loss at %d: %+v", lost, named)
	}
	rig.requireNoLoss(t, "while the old facts could name PRIV's channel", back.confirming(told))
	if recorded := rig.readExpiry(t, rig.sessionID).Lost; !slices.ContainsFunc(recorded, func(candidate session.ExpiryCandidate) bool {
		return candidate.Sequence == lost
	}) {
		t.Fatalf("the withheld loss at %d is no longer recorded: %+v", lost, recorded)
	}
	access.writeSlackEntry(t, `123 committed []`)
	rig.takes(t)
	rig.requireLoss(t, "once no private project has a channel", back, lost)
}
