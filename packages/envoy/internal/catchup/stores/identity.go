package stores

import (
	"context"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Identity is the name of a store as the calls carry it, and what stood in the store when it was read.
type Identity struct {
	Name string
	Info bus.StreamInfo
	Loss native.FanoutLoss
}

// Previous is the identity just before this one and the last number that is right in both. known is false where
// the two parts do not name one.
func (i Identity) Previous() (name string, through uint64, known bool) {
	if i.Loss.Before == "" {
		return "", 0, false
	}
	id, through := i.Info.ID, i.Loss.Through
	before, named := i.Info.Config.Metadata["envoy_recovery.before"]
	end, ended := i.Info.Config.Metadata["envoy_recovery.through"]
	if named || ended {
		recovered, err := strconv.ParseUint(end, 10, 64)
		if before == "" || err != nil {
			return "", 0, false
		}
		// The metadata of a recovery stays in the store. Fan-out draws no value above the end of the
		// recovery that it is for, so a higher one tells of a later loss in this same store.
		if through <= recovered {
			id = before
		}
	}
	return id + "." + i.Loss.Before, through, true
}

// ReadLogIdentity reads the log's identity. It returns ErrRecoveryNotSettled while fan-out has drawn no value for
// the store.
func (s *Store) ReadLogIdentity(ctx context.Context) (Identity, error) {
	return s.readIdentity(ctx, bus.Stream)
}

// ReadMailboxIdentity reads the mailboxes' identity. It returns ErrRecoveryNotSettled while fan-out has drawn no
// value for the store.
func (s *Store) ReadMailboxIdentity(ctx context.Context) (Identity, error) {
	return s.readIdentity(ctx, native.MailboxStream)
}

func (s *Store) readIdentity(ctx context.Context, stream string) (Identity, error) {
	connection := s.connection()
	// The value is read before the store. In the other order a new value could stand beside the end from
	// before the loss, and a place set to that end would pass the messages that take those numbers next.
	_, loss, err := s.ReadFanoutLoss(ctx, recoveryStore(stream))
	if err != nil {
		return Identity{}, fmt.Errorf("stores: read fan-out's loss value for %s: %w", stream, err)
	}
	info, err := s.afterInfo(ctx, stream)
	if err != nil {
		return Identity{}, err
	}
	if err := recoverySettled(true, info.ID, loss); err != nil {
		return Identity{}, err
	}
	if err := s.sameConnection(connection); err != nil {
		return Identity{}, err
	}
	return Identity{Name: info.ID + "." + loss.Value, Info: info, Loss: loss}, nil
}
