//go:build testhooks

package main

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// A session's list of topics and rights and the record of a refused message are no session's to read. A session's record
// can still hold a follow of one that an earlier listener took in. Its session is owed none, and hears of no loss when
// one expires.
func TestWhatNoSessionReadsIsNoLossWhenItExpiresUnderAFollowOfAnEarlierListener(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, lane, of string }{
		{"its own list", native.SessionListPrefix, expirySession},
		{"another session's list", native.SessionListPrefix, "ses_expiry_list_other"},
		{"the record of a message refused to another session", native.DeadLetterPrefix, "ses_expiry_list_other.context"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			addStreamSubject(t, rig.harness.client.JS(), row.lane+">")
			topic := row.lane + row.of
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				record.Topics = append(slices.Clone(record.Topics), topic)
				return nil
			}); err != nil {
				t.Fatalf("give the record of %s a follow of %s: %v", rig.sessionID, topic, err)
			}
			stored := rig.storeRaw(t, topic, []byte(`{"topics":[]}`))
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk passed it")
			rig.ageOut(t, stored)
			rig.requireNoLoss(t, "after it expired", expiryReturn{})
		})
	}
}
