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
// role stores a marker on HolderFenceSubject before it changes the holder, so a copy published under
// the fence of the subject's last sequence is refused once the holder has moved.
const HolderFenceSubjectPrefix = NotificationTopicPrefix + "envoy.holder."

// HolderFenceSubject is the marker subject of role.
func HolderFenceSubject(role string) string {
	return HolderFenceSubjectPrefix + role
}

// HolderMove is the body of a holder marker: the role, the session that held it, the session that
// takes it, empty for a release, and the time of the write in Unix milliseconds.
type HolderMove struct {
	Role     string `json:"role"`
	Previous string `json:"previous,omitempty"`
	Next     string `json:"next,omitempty"`
	MovedAt  int64  `json:"moved_at"`
}

// ErrHolderMoved is the refusal of a publish whose fence names a marker sequence that is no longer
// the last one of the role: the role's holder changed after the publisher read the fence.
var ErrHolderMoved = errors.New("bus: the role's holder moved after the fence was read")

// HolderFence is the marker subject of a role and the sequence of its last marker, 0 for none.
type HolderFence struct {
	Subject  string
	Sequence uint64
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

// WriteHolderMarker stores move on the marker subject of its role. It answers an error while the
// stream has not acknowledged the marker, and the caller then leaves the holder as it is.
func (c *Client) WriteHolderMarker(ctx context.Context, move HolderMove) error {
	data, err := json.Marshal(move)
	if err != nil {
		return err
	}
	if _, err := c.publishStoredRaw(ctx, HolderFenceSubject(move.Role), data, nil); err != nil {
		return fmt.Errorf("bus: write the holder marker of role %s: %w", move.Role, err)
	}
	return nil
}

// ReadHolderFence reads the last marker sequence of role from the stream's leader, 0 where the
// role has no marker.
func (c *Client) ReadHolderFence(ctx context.Context, role string) (HolderFence, error) {
	subject := HolderFenceSubject(role)
	stored, err := c.LastStoredMessage(ctx, subject)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return HolderFence{Subject: subject}, nil
	case err != nil:
		return HolderFence{}, fmt.Errorf("bus: read the holder marker of role %s: %w", role, err)
	}
	return HolderFence{Subject: subject, Sequence: stored.Sequence}, nil
}
