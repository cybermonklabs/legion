package lists

import (
	"context"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Reading is a session as its last finished entry has it. Behind is fan-out's mark for the session, nil without one.
type Reading struct {
	State
	Behind *native.FanoutBehind
}

// Finished reads the record before the copy, and fan-out's place, mark and row after both. It puts nothing right. It
// takes the identities of beside, a settled state of this call, or reads them after all others where beside is nil. It
// gives ErrChanged where the identity of the mailboxes in the record shows that beside is too old. Else it fails only
// where a fact cannot be read or the copy is from a backup.
func (k *Keeper) Finished(ctx context.Context, store *stores.Store, session string, beside *State) (Reading, error) {
	panic("signature only")
}

// Cut is Note for a record that may still name an older identity of the mailboxes. Between first and then it cuts the
// numbers of the old identity and notes that loss. A record of the present identity it leaves as first and then make it.
func (k *Keeper) Cut(ctx context.Context, store *stores.Store, at State, first, then func(*stores.Session) error) (State, error) {
	panic("signature only")
}
