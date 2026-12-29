//go:build testhooks

package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestZZReviewAReturnOnACopyFromBeforeTheSessionFollowedATopic(t *testing.T) {
	t.Parallel()
	const topic, sessionID = "notifications.team.return", "ses_zz_copy_behind"
	fields := map[string]any{"topics": []string{topic}}
	for _, behind := range []bool{false, true} {
		t.Run(map[bool]string{false: "control: the copy is current", true: "the copy is one write behind"}[behind], func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			rig.register(t, sessionID, nil)
			stale, err := interestBucket(t, rig).Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			rig.register(t, sessionID, fields)
			removeConsumerAsTheServerDoes(t, rig, sessionID)
			post := rig.store(t, topic)
			own := rig.store(t, contracts.LegacyAgentSubject(sessionID))
			gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
				if behind && n == 1 {
					return stale, nil
				}
				return nil, nil
			})
			rig.harness.registry.ZZForget(sessionID)
			rig.register(t, sessionID, fields)
			start := rig.startSeq(t, sessionID)
			t.Logf("post at %d, own message at %d, consumer starts at %d, reads of the copy %d", post, own, start, gets.Load())
			if start > post {
				t.Fatalf("the consumer starts at %d, past the unread post at %d on a topic that the session follows", start, post)
			}
		})
	}
}

func TestZZReviewAControllerBackWithNoPlaceIsShownItsNotice(t *testing.T) {
	t.Parallel()
	const sessionID, role, lane = "ses_zz_controller", "legion-ACME-controller", "notifications.legion.ACME.controller"
	rig := newSessionConsumerRig(t)
	claimRoles(t, rig.harness.registry, sessionID, role)
	fields := map[string]any{"topics": []string{lane}}
	rig.register(t, sessionID, fields)
	removeConsumerAsTheServerDoes(t, rig, sessionID)
	notice := rig.store(t, lane)
	own := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	rig.register(t, sessionID, fields)
	start := rig.startSeq(t, sessionID)
	t.Logf("notice at %d, own message at %d, consumer starts at %d with the filter %v", notice, own, start, rig.filters(t, sessionID))
	if start > notice {
		t.Fatalf("the consumer starts at %d, past the unread notice at %d on the lane that the session holds", start, notice)
	}
}
