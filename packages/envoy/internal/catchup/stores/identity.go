package stores

import (
	"context"
	"errors"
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
		if through <= recovered {
			id = before
		}
	}
	return id + "." + i.Loss.Before, through, true
}

// ErrLossUnread says that fan-out's store did not give the part of an identity that fan-out draws. The store that the
// identity names was not asked.
var ErrLossUnread = errors.New("stores: read fan-out's loss value")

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
	_, loss, err := s.ReadFanoutLoss(ctx, recoveryStore(stream))
	if err != nil {
		return Identity{}, fmt.Errorf("%w for %s: %w", ErrLossUnread, stream, err)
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
