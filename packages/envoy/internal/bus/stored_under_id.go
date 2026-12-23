package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

// storedUnderIDRollup is the Nats-Rollup value StoredUnderID asks with: neither "sub" nor "all",
// so no server stores a message that carries it.
const storedUnderIDRollup = "envoy-lookup"

// jsErrCodeStreamRollupFailed is the server's refusal of a publish's Nats-Rollup header
// (JSStreamRollupFailedF): "rollup not permitted" on a stream that allows no rollup, and "rollup
// value invalid" on one that allows them. nats.go names no constant for it.
const jsErrCodeStreamRollupFailed nats.ErrorCode = 10111

// StoredUnderID asks the stream whether it stored a message under msgID, its Nats-Msg-Id, and
// answers that message's stream sequence. It asks with a publish on subject, which the stream
// captures: msgID, no body, and a Nats-Rollup value no server takes (storedUnderIDRollup). The
// server answers a held id as a duplicate naming the sequence of the message stored under it
// (found), and refuses the rollup otherwise, storing nothing and recording no id, so a later
// publish under msgID is stored. Only that refusal answers not found; every other answer is the
// error, a lookup the server stored among them.
//
// This rests on the server's order, which a bump of the nats-server fork must recheck
// (TestStoredUnderIDStoresNothingAndFindsOnlyAStoredID): the duplicate check comes before the
// rollup check, and a refused message's id is not recorded. A single server: server/stream.go:7178
// (checkMsgId) before :7209 (the rollup refusal), and the id is recorded only once the message is
// stored (storeMsgId, :7432 and :7594). A replicated stream's leader:
// server/jetstream_batching.go:655 (checkMsgId) before :969 (the rollup refusal), and the id is
// only staged in the proposal's diff, which a refusal drops (batchStagedDiff.commit, :490).
//
// The stream remembers an id for its duplicate window, which is its retention (streamCfg's
// Duplicates and MaxAge are both streamDuplicateWindow), so an id is found for as long as its
// message can be read, and from any subject the stream captures, since the stream keeps one record
// of ids.
func (c *Client) StoredUnderID(ctx context.Context, subject, msgID string) (seq uint64, found bool, err error) {
	ack, err := c.publishStoredRaw(ctx, subject, nil, nats.Header{
		nats.MsgIdHdr:  []string{msgID},
		nats.MsgRollup: []string{storedUnderIDRollup},
	})
	var refused *nats.APIError
	switch {
	case err == nil && ack.Duplicate:
		return ack.Sequence, true, nil
	case err == nil:
		return 0, false, fmt.Errorf("bus: the stream stored the lookup of message id %q on %s at sequence %d", msgID, subject, ack.Sequence)
	case errors.As(err, &refused) && refused.ErrorCode == jsErrCodeStreamRollupFailed:
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("bus: look up message id %q: %w", msgID, err)
	}
}
