//go:build testhooks

package main

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// A session's list of topics and rights is no message. A record can still hold a follow of one that an earlier listener
// took in. Its session is owed no list, and hears of no loss when one expires.
func TestAListThatExpiresUnderAFollowOfAnEarlierListenerIsNoLoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, of string }{{"its own list", expirySession}, {"another session's list", "ses_expiry_list_other"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			addStreamSubject(t, rig.harness.client.JS(), native.SessionListPrefix+">")
			topic := native.SessionListPrefix + row.of
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				record.Topics = append(slices.Clone(record.Topics), topic)
				return nil
			}); err != nil {
				t.Fatalf("give the record of %s a follow of %s: %v", rig.sessionID, topic, err)
			}
			list := rig.storeRaw(t, topic, []byte(`{"topics":[]}`))
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk passed the list")
			rig.ageOut(t, list)
			rig.requireNoLoss(t, "after the list expired", expiryReturn{})
		})
	}
}
