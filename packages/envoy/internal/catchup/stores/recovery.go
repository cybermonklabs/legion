package stores

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrRecoveryNotSettled means fan-out has not confirmed the recovered stream's current identity.
// The caller must retry without treating the stream as new or cutting any stored positions.
var ErrRecoveryNotSettled = errors.New("stores: recovery identity is not settled yet")

func recoverySettled(recovering bool, streamID string, loss native.FanoutLoss) error {
	if recovering && (loss.Value == "" || loss.StreamID != streamID) {
		return ErrRecoveryNotSettled
	}
	return nil
}

func (s *Store) confirmRecovery(ctx context.Context, streamID, lossStore string) error {
	_, loss, err := s.ReadFanoutLoss(ctx, lossStore)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrRecoveryNotSettled, err)
	}
	return recoverySettled(true, streamID, loss)
}

func recoveryStore(stream string) string {
	switch stream {
	case bus.Stream:
		return "log"
	case native.MailboxStream:
		return "mailboxes"
	default:
		return ""
	}
}

func (s *Store) settleRecovery(ctx context.Context, stream string, info bus.StreamInfo) error {
	store := recoveryStore(stream)
	if store == "" {
		return nil
	}
	_, before := info.Config.Metadata["envoy_recovery.before"]
	_, through := info.Config.Metadata["envoy_recovery.through"]
	if !before && !through {
		return nil
	}
	return s.confirmRecovery(ctx, info.ID, store)
}

func (s *Store) settledInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	connection := s.connection()
	info, err := s.afterInfo(ctx, stream)
	if err != nil {
		return bus.StreamInfo{}, err
	}
	if err := s.settleRecovery(ctx, stream, info); err != nil {
		return bus.StreamInfo{}, err
	}
	if err := s.sameConnection(connection); err != nil {
		return bus.StreamInfo{}, err
	}
	return info, nil
}
