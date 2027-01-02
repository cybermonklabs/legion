package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// HolderFenceSubjectPrefix precedes the role of each holder marker. A writer that changes who holds a
// role stores a marker on HolderFenceSubject before it changes the holder, each marker under the
// sequence of the one before it, so a copy published under the fence of the subject's last sequence
// is refused once the holder has moved.
const HolderFenceSubjectPrefix = NotificationTopicPrefix + "envoy.holder."

// HolderFenceSubject is the marker subject of role.
func HolderFenceSubject(role string) string {
	return HolderFenceSubjectPrefix + role
}

// HolderMove is the body of a holder marker: the role, the session that held it, the session that
// takes it, empty for a release, the time of the write, and the time after which the writer sends no
// write of the holder any more, each in Unix milliseconds. A reader that finds another holder than
// Next once GiveUpAt has passed may settle the role with a marker of its own.
type HolderMove struct {
	Role     string `json:"role"`
	Previous string `json:"previous,omitempty"`
	Next     string `json:"next,omitempty"`
	MovedAt  int64  `json:"moved_at"`
	GiveUpAt int64  `json:"give_up_at"`
}

// ErrHolderMoved is the refusal of a publish whose fence names a marker sequence that is no longer
// the last one of the role: the role's holder changed after the publisher read the fence.
var ErrHolderMoved = errors.New("bus: the role's holder moved after the fence was read")

// HolderFence is the marker subject of a role, the sequence of its last marker, 0 for none, and the
// session that marker names as the next holder, empty for none or for a release, with the marker's
// GiveUpAt.
type HolderFence struct {
	Subject  string
	Sequence uint64
	Next     string
	GiveUpAt int64
}

func (f HolderFence) set(header nats.Header) nats.Header {
	if f.Subject == "" {
		return header
	}
	if header == nil {
		header = nats.Header{}
	}
	header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(f.Sequence, 10))
	header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, f.Subject)
	return header
}

func holderMoved(err error) error {
	if preconditionLost(err) {
		return fmt.Errorf("%w: %w", ErrHolderMoved, err)
	}
	return err
}

// WriteHolderMarker stores move on the marker subject of its role while after is the subject's last
// sequence, 0 for a subject with no marker, and answers the marker's sequence. Where another marker
// came after after, it answers an error wrapping ErrHolderMoved and stores nothing. Any error leaves
// the caller to keep the holder as it is.
func (c *Client) WriteHolderMarker(ctx context.Context, move HolderMove, after uint64) (uint64, error) {
	data, err := json.Marshal(move)
	if err != nil {
		return 0, err
	}
	subject := HolderFenceSubject(move.Role)
	ack, err := c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(after))
	if err != nil {
		if after == 0 {
			err = ExpectedEmptyRefusal(Stream, subject, err)
		}
		return 0, fmt.Errorf("bus: write the holder marker of role %s after sequence %d: %w", move.Role, after, holderMoved(err))
	}
	return ack.Sequence, nil
}

// ReadHolderFence reads the last marker of role from the stream's leader: its sequence, the next
// holder it names and its GiveUpAt, a fence of sequence 0 where the role has no marker. A marker
// whose body is no HolderMove answers an error.
func (c *Client) ReadHolderFence(ctx context.Context, role string) (HolderFence, error) {
	subject := HolderFenceSubject(role)
	stored, err := c.LastStoredMessage(ctx, subject)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return HolderFence{Subject: subject}, nil
	case err != nil:
		return HolderFence{}, fmt.Errorf("bus: read the holder marker of role %s: %w", role, err)
	}
	var move HolderMove
	if err := json.Unmarshal(stored.Data, &move); err != nil {
		return HolderFence{}, fmt.Errorf("bus: read the holder marker of role %s at sequence %d: %w", role, stored.Sequence, err)
	}
	return HolderFence{Subject: subject, Sequence: stored.Sequence, Next: move.Next, GiveUpAt: move.GiveUpAt}, nil
}
