package lists

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

// Compare settles a session for the holder of the duty, who may ask for a last entry where no number is known.
func (k *Keeper) Compare(ctx context.Context, store *stores.Store, session string) error {
	if _, err := k.settle(ctx, session, &call{store: store, ask: Ask{AllSlices: true}, holder: true}); err != nil {
		return err
	}
	k.settings.Done(Compared)
	return nil
}
