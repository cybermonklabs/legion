package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
)

func TestKeptRoleForwardsExposeOnlyTheReadersMentionKey(t *testing.T) {
	t.Parallel()
	for _, immediate := range []bool{false, true} {
		t.Run(fmt.Sprintf("immediate=%t", immediate), func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			enableRoleFixtureAtomicPublishing(t, harness.client)
			harness.config.controllerDeliveryGate = true
			const role, reader, other = "recipient-metadata", "ses_recipient_metadata_reader", "ses_recipient_metadata_other"
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			frames := takenForwards(t, harness, reader)
			keptRoleAdmission(t, harness.client, reader)
			kept := dispatchKeptCopiesOf(t, 1)
			copied, wantKey := kept.Copies[0], kept.Keys["reader"]
			if immediate {
				if err := harness.client.Conn.Publish(contracts.LegacyAgentSubject(reader), marshalListenerEnvelope(t, copied)); err != nil {
					t.Fatalf("hand %s the copy as the outbox does: %v", reader, err)
				}
			} else {
				keepAsTheOutbox(t, harness.client, role, copied)
				waitForKeptRoleMessage(t, harness.client, role, copied.EventID)
				lane.register(t, reader)
				lane.claim(t, reader, role)
			}
			forwarded := testwait.Receive(t, "the producer's kept role copy to reach its holder", frames)
			if forwarded.DedupeKey != wantKey || len(forwarded.MentionDedupeKeys) != 2 {
				t.Fatalf("the actual forward did not select the holder's key from both mentions: %+v", forwarded)
			}
			taken := buildTakenRoleCopy(role, forwarded, 41, bus.Keep{}).item
			if next := (roleForward{item: taken, sessionID: "ses_recipient_metadata_next"}).forwarded(); strings.Contains(next.DedupeKey, reader) {
				t.Errorf("the session that takes the role over gets the key %s, which names the earlier holder", next.DedupeKey)
			}
			for _, payloadUnchanged := range []bool{false, true} {
				item := forwarded
				if payloadUnchanged {
					item.Payload = `{"id":41,"issue_key":"TT-1","project":"TT","seq":1,"type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"title":"unchanged"}}`
				}
				original := marshalListenerEnvelope(t, item)
				shown := original
				for range 2 {
					var err error
					shown, err = frameprojects.Read(shown).Cut(frameprojects.Reader{Session: reader, Sees: func(project string) bool { return project == "TT" }})
					if err != nil {
						t.Fatal(err)
					}
				}
				var received contracts.Envelope
				if err := json.Unmarshal(shown, &received); err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(shown, []byte(other)) || received.DedupeKey != wantKey || len(received.MentionDedupeKeys) != 1 || received.MentionDedupeKeys[reader] != wantKey {
					t.Fatalf("forwarder's chosen key or recipient privacy lost: %s", shown)
				}
				public := privateFrameVerdict(mailAccess{known: true, receives: []string{"TT"}}, visible.PrivateList{State: visible.ListWhole}, storedScope(reader, contracts.LegacyAgentSubject(reader), original))
				if public.action != framePass || !bytes.Equal(public.data(original), original) {
					t.Fatalf("the all-public producer frame changed: %s", public.data(original))
				}
			}
		})
	}
}
