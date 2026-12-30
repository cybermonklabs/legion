package bus

import (
"testing"
"github.com/sjawhar/envoy/internal/contracts"
"github.com/sjawhar/envoy/internal/testnats"
"github.com/sjawhar/envoy/internal/testwait"
)

func TestCanonicalSessionAliasesShareOneStoredSequenceInBothModes(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		name := "clear"
		if keyed {
			name = "keyed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := lookupOf(nil)
			if keyed {
				env = messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
			}
			client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(env))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			ctx := testwait.Context(t)
			const old = "notifications.agent.ses_alias"
			const current = "notifications.agent.INFRA.ses_alias"
			item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "same session copy"}, old, "dispatch-alias")
			logical := StoredMsgID(item)
			first, err := client.PublishStoredAck(ctx, old, item, logical)
			if err != nil {
				t.Fatal(err)
			}
			item.Topic = current
			again, err := client.PublishStoredAck(ctx, current, item, logical)
			if err != nil || !again.Duplicate || again.Sequence != first.Sequence {
				t.Fatalf("aliases split one logical publication: first %+v, again %+v, %v", first, again, err)
			}
			stored, err := client.NextStoredMessage(ctx, old, first.Sequence)
			if err != nil || (!keyed && stored.MsgID != logical) || canonicalStorageID(stored.MsgID) != keyed {
				t.Fatalf("stored identity changed mode: %q, %v", stored.MsgID, err)
			}
		})
	}
}
