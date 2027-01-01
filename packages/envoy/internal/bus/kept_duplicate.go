package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/roleholder"
)

// KeptFrameRefused is the refusal of a kept copy's frame (copyrules.ReadStoredFrame).
type KeptFrameRefused string

// Error names the refusal.
func (r KeptFrameRefused) Error() string { return "the kept copy's frame is refused: " + string(r) }

var errNotOnKeptLane = errors.New("the copy is on no kept lane of the role")

// ReadKeptCopy reads a copy that the stream holds for role. Its error says why the drain of role's kept
// lanes hands the copy to nobody: its frame is refused (KeptFrameRefused) or cannot be decoded, it is on
// none of those lanes, or its identity coordinates are invalid (ErrInvalidKeptIdentity). The copy's
// source is not judged here: whether that rule applies is a setting of the listener, which judges it
// beside this read.
func ReadKeptCopy(stored StoredMessage, role string) (contracts.Envelope, error) {
	checked, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
	if refusal != "" {
		return contracts.Envelope{}, KeptFrameRefused(refusal)
	}
	if owner, _, kept := ParseKeptRoleSubject(stored.Subject); !kept || owner != role {
		return contracts.Envelope{}, errNotOnKeptLane
	}
	frame, err := checked.RoleFrame()
	if err != nil {
		return contracts.Envelope{}, err
	}
	item := frame.Envelope()
	if InvalidKeptIdentity(stored, item, role) {
		return item, ErrInvalidKeptIdentity
	}
	return item, nil
}

// StoreKeptCopy stores one kept copy under identity. A duplicate names the message that the stream
// already holds at that identity, and stands answers whether it serves for this copy. Where it does not,
// the copy is stored again under the identity that follows it. The acknowledgement is that of the last
// store, beside the error of the store or of stands that ended it.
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

// KeptCopy is the message that the stream holds at a sequence, read as a kept copy of a role. Item and
// Refused are what ReadKeptCopy answers for it.
type KeptCopy struct {
	Stored  StoredMessage
	Item    contracts.Envelope
	Refused error
}

// KeptCopyAt reads the message at seq, which a duplicate names for a kept copy of role. The stream
// compares message ids over all its subjects, so that message can be one that reaches nobody, and
// Refused then says why. The error is nats.ErrMsgNotFound only where the stream does not hold seq,
// never for a message on another subject or on another role's lane. A duplicate that names no sequence
// does not show that the stream holds the copy, so the read of it is ErrDuplicateWithoutSequence.
func (c *Client) KeptCopyAt(ctx context.Context, role string, seq uint64) (KeptCopy, error) {
	if seq == 0 {
		return KeptCopy{}, fmt.Errorf("read role %s's kept copy: %w", role, ErrDuplicateWithoutSequence)
	}
	stored, err := c.StoredMessageAt(WithStoredReadOwner(ctx, KeptRoleReadOwner, role), KeptFilter(), seq)
	if err != nil {
		return KeptCopy{}, fmt.Errorf("read role %s's kept copy at %d: %w", role, seq, err)
	}
	item, refused := ReadKeptCopy(stored, role)
	return KeptCopy{Stored: stored, Item: item, Refused: refused}, nil
}

func (c *Client) keptCopyStands(ctx context.Context, role string, seq uint64) (bool, error) {
	kept, err := c.KeptCopyAt(ctx, role, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return kept.Refused == nil && !KeptCopyExpired(c.windowClock.Now().Add(KeptCopyMargin), kept.Stored, roleholder.KeptRoleWindow), nil
}
