//go:build testhooks

package apitest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// StoredSendEnd is the reason of ExpireStoredSend's notice.
const StoredSendEnd = "expired"

// ExpireStoredSend stores on client the role service's notice that no session took the one message for a role
// that stand was sent, and answers that message.
func ExpireStoredSend(t *testing.T, client *envoybustest.Client, stand *envoytest.Envoy) envoytest.Send {
	t.Helper()
	calls := stand.Each(envoytest.AskRoleSend)
	if len(calls) != 1 {
		t.Fatalf("Envoy took %d messages for a role, want one: %v", len(calls), calls)
	}
	sent, now := *calls[0].Send, time.Now().UnixMilli()
	if err := client.PublishKeptCopyExpiry(testwait.Context(t), envoybustest.KeptCopyExpiry{
		EventID: sent.EventID, SourceEventID: sent.Post, Role: sent.Role, Attempt: 1,
		DedupeKey: envoybus.PublishDedupePrefix + sent.Key, Sequence: 1, KeptAt: now, DroppedAt: now, FinalReason: StoredSendEnd,
	}); err != nil {
		t.Fatalf("store the notice of the message for role %s: %v", sent.Role, err)
	}
	return sent
}
