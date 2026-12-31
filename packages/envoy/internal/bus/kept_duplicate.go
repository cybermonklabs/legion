package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
)

// ReadKeptCopy reads the copy stored on role's kept lane. reaches is false where the lane's drain ends
// the copy and hands it to nobody: its frame is refused, with the refusal's name, or cannot be
// decoded, or its identity coordinates are invalid.
func ReadKeptCopy(stored StoredMessage, role string) (item contracts.Envelope, refusal string, reaches bool) {
	checked, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
	if refusal != "" {
		return contracts.Envelope{}, refusal, false
	}
	frame, err := checked.RoleFrame()
	if err != nil {
		return contracts.Envelope{}, "", false
	}
	item = frame.Envelope()
	return item, "", !InvalidKeptIdentity(stored, item, role)
}

// StoreKeptCopy stores one kept copy under identity. A duplicate names the copy that the stream
// already holds at that identity, and stands answers whether that copy serves for this one. Where it
// does not, the copy is stored again under the identity that follows it. The acknowledgement is that of
// the last store, beside the error of the store or of stands that ended it.
func StoreKeptCopy(identity KeptCopyIdentity, store func(KeptCopyIdentity) (StoredAck, error), stands func(seq uint64) (bool, error)) (StoredAck, error) {
	for {
		ack, err := store(identity)
		if err != nil || !ack.Duplicate {
			return ack, err
		}
		held, err := stands(ack.Sequence)
		if err != nil || held {
			return ack, err
		}
		identity.After = ack.Sequence
	}
}

// KeptCopyStands reports whether the copy a duplicate named on role's kept lane serves for another
// store of it. One that the stream no longer holds served already.
func (c *Client) KeptCopyStands(ctx context.Context, role string, seq uint64) (bool, error) {
	stored, err := c.StoredMessageAt(WithStoredReadOwner(ctx, KeptRoleReadOwner, role), KeptFilter(), seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read role %s's kept copy at %d: %w", role, seq, err)
	}
	_, _, reaches := ReadKeptCopy(stored, role)
	return reaches, nil
}
