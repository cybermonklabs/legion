package lists

import (
	"context"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const listOldAfter = 48 * time.Hour

// Attendance is when a session was last heard, and whether it counts as present. Replaced says that a key with the names
// of the sessions that it replaced can stand. Where it is false, nobody reads that key.
type Attendance struct {
	Present  bool
	Last     time.Time
	Replaced bool
}

// Renew writes the session's list once more if it is due, and its record with it. It reports whether the log has taken
// an entry of the session meanwhile, also where an error follows. Where the log itself refused or did not answer, the
// error is an ErrLogTakesNothing. An end is not renewed, and neither is a handover.
//
// The age of a list is that of its entry in the log, since a try that fails writes the copy too. An entry that is being
// written is finished whatever that age, once its writer has had WriterHas. Until then the answer is ErrBeingWritten.
// Where the list is no longer due after that, it is not written again.
//
// The names of the sessions that it replaced are written again once they are 6 hours old and older than the list, also
// where the list is not due: one that changes often is never due, and would outlive them.
//
// Names that somebody else has just written live long enough already.
//
// A list that is due and could not be written is ListOld once the log took it more than 48 hours ago. One that somebody
// else has just written or is writing is not, and neither is one whose renewal was cut because ctx was canceled.
func (k *Keeper) Renew(ctx context.Context, store *stores.Store, session string, seen Attendance) (bool, error) {
	at, held, err := store.ReadListCopy(ctx, session)
	if err != nil {
		return false, k.failed(session, "the copy of the list was not read", err)
	}
	if held.Newest == nil {
		return false, nil
	}
	list, err := forms.Finished(held.Newest, held.LogID)
	if err != nil {
		return false, k.failed(session, "the copy of the list is not readable", err)
	}
	if list.Kind != "list" {
		return false, nil
	}
	facts := mailrules.RenewalFacts{
		Now: k.settings.Clock.Now().UnixMilli(), LastWritten: held.Newest.LoggedAt, Present: seen.Present,
		WholeWanted: forms.Mark(held.WholeWanted, held.LogID),
	}
	if !seen.Last.IsZero() {
		facts.LastPresent = seen.Last.UnixMilli()
	}
	c := &call{store: store}
	due, written := mailrules.RenewList(facts), at.Value.StoredAt
	if due || held.Writing != nil {
		state, err := k.settle(ctx, session, c)
		if err != nil {
			k.countOld(ctx, c, session, facts, err)
			return c.took, err
		}
		if state.Newest == nil || state.Newest.Kind != "list" {
			return c.took, nil
		}
		if state.Copy.Writing != nil {
			return c.took, ErrBeingWritten
		}
		facts.LastWritten, facts.WholeWanted = state.Copy.Newest.LoggedAt, state.Mark
		if mailrules.RenewList(facts) {
			if _, err := k.write(ctx, c, state, Next{List: state.NewestList, Kind: "list", Why: Renewal}); err != nil {
				if !errors.Is(err, ErrChanged) {
					k.countOld(ctx, c, session, facts, err)
				}
				return c.took, &TryAgain{Why: "the list was not renewed", Err: err}
			}
			k.settings.Done(Renewed)
		}
		written = k.settings.Clock.Now()
	}
	if !seen.Replaced {
		return c.took, nil
	}
	return c.took, k.keepReplaced(ctx, store, session, written)
}

func (k *Keeper) countOld(ctx context.Context, c *call, session string, facts mailrules.RenewalFacts, err error) {
	old := mailrules.RenewList(facts) && facts.Now-facts.LastWritten > listOldAfter.Milliseconds()
	if old && !c.took && !errors.Is(err, ErrBeingWritten) && !errors.Is(ctx.Err(), context.Canceled) {
		k.settings.Found(ListOld, session)
	}
}

func (k *Keeper) keepReplaced(ctx context.Context, store *stores.Store, session string, list time.Time) error {
	at, _, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return k.failed(session, "the names of the replaced sessions were not read", err)
	}
	age := mailrules.RenewalFacts{Now: k.settings.Clock.Now().UnixMilli(), LastWritten: at.Value.StoredAt.UnixMilli(), Present: true}
	if !stands(at) || !at.Value.StoredAt.Before(list) || !mailrules.RenewList(age) {
		return nil
	}
	if _, err := k.put(ctx, &call{store: store}, session, at, at.Value.Data); err != nil && !errors.Is(err, ErrChanged) {
		return err
	}
	return nil
}
