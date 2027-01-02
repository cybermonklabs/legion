package bus

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
)

// TestEachSendIsCappedByTheReplyItCarries holds, for each reply a send carries and a message of
// given sizes, the largest subject the send takes and refuses the subject one byte longer as too
// large. On the outbox's 35-byte prefix, with a header of 3 digits and a total of 4, the line's
// 4,096 bytes less three spaces, the reply and seven digits leave 4,037 bytes to a window's
// publish, which main's bound of 4,032 caps, 4,028 to a window's request, 4,019 to the request
// mux's send and 3,990 to a fast batch's message. More digits in the sizes take as many bytes
// from the subject, and a header of 99 bytes leaves one more than one of 100. On _INBOX. every
// reply but the batch's leaves main's bound, at any size within the max payload.
func TestEachSendIsCappedByTheReplyItCarries(t *testing.T) {
	t.Parallel()
	const outboxInbox = "_INBOX_envoy.dispatch.host-1.outbox"
	for _, row := range []struct {
		name    string
		prefix  string
		reply   replyShape
		header  int
		data    int
		largest int
	}{
		{"a window's publish on the outbox's prefix", outboxInbox, asyncReply, 100, 2000, 4032},
		{"a window's request on the outbox's prefix", outboxInbox, inboxReply, 100, 2000, 4028},
		{"a send through the request mux on the outbox's prefix", outboxInbox, muxReply, 100, 2000, 4019},
		{"a fast batch's message on the outbox's prefix", outboxInbox, batchReply, 100, 2000, 3990},
		{"a core publish on the outbox's prefix", outboxInbox, noReply, 0, 2000, 4032},
		{"a window's request whose sizes take two more digits", outboxInbox, inboxReply, 100, 200_000, 4026},
		{"a fast batch's message whose header is 99 bytes", outboxInbox, batchReply, 99, 2000, 3991},
		{"a window's publish on _INBOX., where main's bound refuses 4,033", "", asyncReply, 100, 2000, 4032},
		{"a window's request on _INBOX.", "", inboxReply, 100, 2000, 4032},
		{"a send through the request mux on _INBOX.", "", muxReply, 100, 2000, 4032},
		{"a send through the request mux on _INBOX. near the max payload", "", muxReply, 100, 1_000_000, 4032},
		{"a fast batch's message on _INBOX.", "", batchReply, 100, 2000, 4019},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := &Client{inboxPrefix: row.prefix}
			data := []byte(strings.Repeat("d", row.data))
			message := func(subjectBytes int) *nats.Msg {
				msg := &nats.Msg{Subject: strings.Repeat("s", subjectBytes), Data: data}
				if row.header > 0 {
					msg.Header = withMsgID(windowHeader(), physicalMessageID(strings.Repeat("i", row.header-70)))
				}
				return msg
			}
			if header := MessageBytes(message(1)) - len(data); header != row.header {
				t.Fatalf("setup: the message's header is %d bytes, want %d", header, row.header)
			}
			if err := client.lineFits(message(row.largest), row.reply); err != nil {
				t.Fatalf("a subject of %d bytes = %v, want it taken", row.largest, err)
			}
			if err := client.lineFits(message(row.largest+1), row.reply); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("a subject of %d bytes = %v, want it refused too large", row.largest+1, err)
			}
		})
	}
}
