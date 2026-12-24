package main

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func (rig *copiesRig) publishOwing(t *testing.T, role, holder, key string) contracts.Envelope {
	t.Helper()
	item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
	if _, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: contracts.LegacyAgentSubject(holder), Data: marshalListenerEnvelope(t, item), Header: header}); err != nil {
		t.Fatalf("store the daemon's frame of %s on %s's agent subject: %v", item.EventID, holder, err)
	}
	return item
}

func (rig *copiesRig) receiptsOf(t *testing.T, eventID string) []contracts.Envelope {
	t.Helper()
	var found []contracts.Envelope
	for _, item := range reportsOn(t, rig.harness.client, receiptReports) {
		if item.Source == "envoy" && strings.HasPrefix(item.DedupeKey, listenerwire.RoleReceiptKeyPrefix) && item.SourceEventID == eventID {
			found = append(found, item)
		}
	}
	return found
}

func TestARoleMessageWhoseHolderLostTheRoleBeforeAnsweringItSendsTheNextHoldersReceipt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		key   string
		crash bool
	}{
		{"the holder's process crashed", "legion-outbox:31", true},
		{"the holder's process stays live", "legion-outbox:32", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCopiesRig(t)
			holder := rig.startHolder(t, copiesHolder)
			rig.claim(t, copiesHolder, copiesRole, false)
			item := rig.publishOwing(t, copiesRole, copiesHolder, row.key)
			copiesSeqs(t, receiveFrames(t, holder, 1), item.EventID)
			if row.crash {
				rig.crash(t, copiesHolder, holder)
			}
			taker := rig.startTaker(t, copiesTaker)
			rig.claim(t, copiesTaker, copiesRole, false)
			if !row.crash {
				rig.register(t, copiesHolder, map[string]any{"delivery": map[string]any{"consumer": true, "epoch": "epoch-2"}})
			}
			received := rig.watch(t, taker, copiesTaker, copiesRole, item.EventID)
			testwait.Until(t, "the daemon to hold a receipt of "+item.EventID, func() (string, bool) {
				receipts := rig.receiptsOf(t, item.EventID)
				return "", len(receipts) > 0
			})
			rig.throughHandover(t, taker, copiesTaker, copiesRole, received)
			receipts := rig.receiptsOf(t, item.EventID)
			if len(receipts) != 1 {
				t.Fatalf("the daemon holds %d receipts of %s, want exactly one: %+v", len(receipts), item.EventID, receipts)
			}
			receipt := receipts[0]
			if !strings.Contains(receipt.Payload, "Session "+copiesTaker+", which holds role "+copiesRole) || strings.Contains(receipt.Payload, copiesHolder) {
				t.Fatalf("the receipt says %q, want it to name %s, which took the copy, and not %s, which never answered the frame", receipt.Payload, copiesTaker, copiesHolder)
			}
			if receipt.SourceDedupeKey != row.key {
				t.Fatalf("the receipt's source_dedupe_key is %q, want the daemon's key %q", receipt.SourceDedupeKey, row.key)
			}
		})
	}
}
