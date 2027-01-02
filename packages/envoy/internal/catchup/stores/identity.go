package stores

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Identity is the name of a store as the calls carry it, and what stood in the store when it was read.
type Identity struct {
	Name string
	Info bus.StreamInfo
	Loss native.FanoutLoss
	// Drawn is when fan-out's store took Loss, and zero where its answer names no time.
	Drawn time.Time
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

// LostNothingSince says that the store has lost nothing since its name was name: that is the one just before the
// present one, the store has kept its own id, and a last number is right in both. Under the log's own id fan-out writes
// such a number only once it has seen that the newest message of its places still stands. An older name proves nothing,
// since a loss can lie between the two.
func (i Identity) LostNothingSince(name string) bool {
	before, through, known := i.Previous()
	return known && through > 0 && name == before && name == i.Info.ID+"."+i.Loss.Before
}

// NamesLoss says that something names a loss of the store: its own metadata a recovery, or fan-out's value another one
// before it. Where nothing does, what the store holds counts, also for a reader that knows no earlier name of it.
func (i Identity) NamesLoss() bool {
	metadata := i.Info.Config.Metadata
	return metadata["envoy_recovery.before"] != "" || metadata["envoy_recovery.through"] != "" || i.Loss.Before != ""
}

const clocksDifferBy = time.Minute

// NameAt is the name that the store had at a time when its own id was id. A loss under that id counts as one since then
// unless fan-out's store took it a minute or more earlier, since the two times come from two clocks. The loss's own time
// says nothing here: it is that of the last entry that surely stands. Under the store's present id that holds after a
// recovery too, since the value that fan-out draws for the recovery cannot be told from one that it draws for a later
// loss. A value of fan-out that names none before it was drawn first or after a rebuild of its key, and nothing tells
// which. A time before such a draw gets a name that no store has. A store from before Previous has the present value of
// fan-out in its name, since only its id is known.
func (i Identity) NameAt(id string, at time.Time) string {
	if id != i.Info.ID {
		if before, _, known := i.Previous(); known && before == id+"."+i.Loss.Before {
			return before
		}
		return id + "." + i.Loss.Value
	}
	drawnByThen := !i.Drawn.IsZero() && !i.Drawn.After(at.Add(-clocksDifferBy))
	if drawnByThen {
		return id + "." + i.Loss.Value
	}
	return id + "." + i.Loss.Before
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
	drawn, loss, err := s.ReadFanoutLoss(ctx, recoveryStore(stream))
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
	return Identity{Name: info.ID + "." + loss.Value, Info: info, Loss: loss, Drawn: drawn.Value.StoredAt}, nil
}
