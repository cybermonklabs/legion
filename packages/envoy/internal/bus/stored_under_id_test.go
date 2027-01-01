package bus

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// StoredUnderID asks the stream for a message id with a publish whose rollup no server takes, so
// it relies on the server checking the id before the rollup and recording no id for a message it
// refuses. The row runs on a single server and on a three-server cluster, whose leader checks a
// replicated stream's publishes on a path of its own, each with a limits stream, an interest
// stream and a stream that allows rollups, and on two subjects of the stream, a session's agent
// subject and a role's kept lane, which share the stream's one record of ids. An id nothing was
// stored under is not found, the stream stays as it was, and a publish under that id afterwards is
// stored rather than answered as a duplicate of the lookup. An id a message was stored under is
// found at that message's sequence from either subject, and the stream again stays as it was,
// with no message rolled up. A server that checked the rollup first would answer a stored id not
// found. Interest retention keeps a message only while a consumer covers it, so that stream gets
// one over the whole stream. A client with a message id key finds what it stored too: the stream
// holds the key's digest of the id, and the lookup asks for the same digest.
func TestStoredUnderIDStoresNothingAndFindsOnlyAStoredID(t *testing.T) {
	t.Parallel()
	keyed := WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex)))
	for _, server := range []struct {
		name    string
		servers int
	}{
		{"a single server", 1},
		{"a three-server cluster", 3},
	} {
		t.Run(server.name, func(t *testing.T) {
			t.Parallel()
			for _, kind := range []struct {
				name        string
				retention   nats.RetentionPolicy
				allowRollup bool
				options     []ConnectOption
			}{
				{"limits retention", nats.LimitsPolicy, false, nil},
				{"interest retention", nats.InterestPolicy, false, nil},
				{"rollups allowed", nats.LimitsPolicy, true, nil},
				{"a message id key", nats.LimitsPolicy, false, []ConnectOption{keyed}},
			} {
				t.Run(kind.name, func(t *testing.T) {
					t.Parallel()
					urls := []string{testnats.URL(t)}
					if server.servers > 1 {
						urls = testnats.StartCluster(t, server.servers).URLs()
					}
					client, err := Connect(urls, answered(t, kind.options...)...)
					if err != nil {
						t.Fatalf("connect: %v", err)
					}
					t.Cleanup(client.Close)
					ctx := testwait.Context(t)
					config := *streamCfg
					config.Replicas = server.servers
					config.Retention = kind.retention
					config.AllowRollup = kind.allowRollup
					if _, err := client.JS().AddStream(&config, nats.Context(ctx)); err != nil {
						t.Fatalf("create the stream: %v", err)
					}
					if kind.retention == nats.InterestPolicy {
						if _, err := client.JS().AddConsumer(Stream, &nats.ConsumerConfig{Durable: "covers_all", AckPolicy: nats.AckExplicitPolicy}, nats.Context(ctx)); err != nil {
							t.Fatalf("create a consumer over the stream: %v", err)
						}
					}
					state := func() nats.StreamState {
						t.Helper()
						info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
						if err != nil {
							t.Fatalf("read the stream: %v", err)
						}
						return info.State
					}

					for _, row := range []struct {
						subject, storedOn, msgID string
					}{
						{"notifications.agent.ses_lookup", "notifications.agent.ses_lookup", ForwardMsgID("agent.ses_lookup.key", "notifications.agent.ses_lookup")},
						{"notifications.agent.ses_lookup", KeptRoleSubject("reviewer"), KeptMsgID("agent.ses_lookup.kept", "reviewer")},
					} {
						before := state()
						if seq, found, err := client.StoredUnderID(ctx, row.subject, row.msgID); err != nil || found {
							t.Fatalf("StoredUnderID(%q) before anything was stored under it = %d, %t, %v; want not found and no error", row.msgID, seq, found, err)
						}
						if after := state(); after.Msgs != before.Msgs || after.LastSeq != before.LastSeq {
							t.Fatalf("the lookup of %q, which nothing was stored under, moved the stream from %d messages at %d to %d at %d; want nothing stored", row.msgID, before.Msgs, before.LastSeq, after.Msgs, after.LastSeq)
						}

						stored, err := client.PublishRetained(ctx, row.storedOn, []byte(`{"stored":true}`), row.msgID)
						if err != nil || stored.Duplicate {
							t.Fatalf("store a message under %q on %s after its lookup found nothing: %+v, %v; want it stored, the lookup leaving no id behind", row.msgID, row.storedOn, stored, err)
						}
						before = state()
						seq, found, err := client.StoredUnderID(ctx, row.subject, row.msgID)
						if err != nil || !found || seq != stored.Sequence {
							t.Fatalf("StoredUnderID(%q) once stored at %d on %s = %d, %t, %v; want found at %d", row.msgID, stored.Sequence, row.storedOn, seq, found, err, stored.Sequence)
						}
						if after := state(); after.Msgs != before.Msgs || after.LastSeq != before.LastSeq {
							t.Fatalf("the lookup of %q moved the stream from %d messages at %d to %d at %d; want nothing stored or rolled up", row.msgID, before.Msgs, before.LastSeq, after.Msgs, after.LastSeq)
						}
					}
				})
			}
		})
	}
}

// Only the server's refusal of the lookup's rollup answers that nothing is stored under an id:
// every other answer is an error, the refusal a sealed stream gives every publish among them.
func TestStoredUnderIDAnswersAnErrorForEveryOtherAnswer(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	config := *streamCfg
	if _, err := client.JS().AddStream(&config, nats.Context(ctx)); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	config.Sealed = true
	if _, err := client.JS().UpdateStream(&config, nats.Context(ctx)); err != nil {
		t.Fatalf("seal the stream: %v", err)
	}
	seq, found, err := client.StoredUnderID(ctx, "notifications.agent.ses_lookup", ForwardMsgID("agent.ses_lookup.key", "notifications.agent.ses_lookup"))
	if err == nil || found {
		t.Fatalf("StoredUnderID on a sealed stream = %d, %t, %v; want an error", seq, found, err)
	}
}

// The stream remembers a message id for its duplicate window, and StoredUnderID finds a keyed
// message for exactly that long, so the window must be the stream's retention: an id must be found
// for as long as its message can be read, and never outlive it.
func TestTheStreamRemembersAMessageIDForExactlyAsLongAsItKeepsTheMessage(t *testing.T) {
	t.Parallel()
	if streamCfg.Duplicates != streamCfg.MaxAge {
		t.Fatalf("the stream's duplicate window is %s and its retention %s; want one value, so a keyed message's id is found for as long as the message can be read", streamCfg.Duplicates, streamCfg.MaxAge)
	}
}

// The listener reads back what a keyed message id names at its sequence on whatever subject holds
// it (cmd/listener's lookUpKeyedRepeat), with NextStoredMessage over every subject (">"): it
// answers the message at that sequence with its own subject, a copy on a session's agent subject
// and a hand-off on its hand-off subject alike, and at a sequence the stream no longer holds the
// next message, which the caller tells apart by its sequence.
func TestNextStoredMessageOverEverySubjectReadsTheMessageAtASequence(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	publish := func(subject, body string) uint64 {
		t.Helper()
		ack, err := client.PublishRetained(ctx, subject, []byte(body), "")
		if err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	copied := publish("notifications.agent.ses_read_back", `{"copy":true}`)
	gone := publish("notifications.agent.ses_other", `{"other":true}`)
	handed := publish("notifications.legion.infra.agents.ses_read_back", `{"handoff":true}`)
	publish("notifications.agent.ses_read_back", `{"later":true}`)
	if err := client.JS().DeleteMsg(Stream, gone, nats.Context(ctx)); err != nil {
		t.Fatalf("delete sequence %d: %v", gone, err)
	}
	for _, row := range []struct {
		seq           uint64
		subject, body string
	}{
		{copied, "notifications.agent.ses_read_back", `{"copy":true}`},
		{handed, "notifications.legion.infra.agents.ses_read_back", `{"handoff":true}`},
		{gone, "notifications.legion.infra.agents.ses_read_back", `{"handoff":true}`},
	} {
		stored, err := client.NextStoredMessage(ctx, ">", row.seq)
		want := row.seq
		if row.seq == gone {
			want = handed
		}
		if err != nil || stored.Sequence != want || stored.Subject != row.subject || string(stored.Data) != row.body {
			t.Errorf("NextStoredMessage(\">\", %d) = %d on %s %s, %v; want %d on %s %s", row.seq, stored.Sequence, stored.Subject, stored.Data, err, want, row.subject, row.body)
		}
	}
}
