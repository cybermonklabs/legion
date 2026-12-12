package streams

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/streamset"
)

// mailboxProof runs before any make, raise or lower when the rows include a
// mailbox. No incomplete inventory can authorize even an unrelated earlier row.
// Census uses its existing complete listing inside MetaBarrier instead.
func mailboxProof(ctx context.Context, conn *nats.Conn, declared []streamset.Stream) Report {
	if _, ok := streamset.Find(declared, streamset.MailboxStream); !ok {
		return Report{}
	}
	inventory, _, err := ListStreams(ctx, conn, nil)
	if err != nil {
		return Report{Unknown: []string{"the mailbox republish's complete stream inventory: " + err.Error()}}
	}
	if err := streamset.MailboxDisjoint(declared, inventory, []string{"$KV.>"}); err != nil {
		return Report{Failures: []Finding{{Stream: streamset.MailboxStream, What: err.Error()}}}
	}
	return Report{}
}
