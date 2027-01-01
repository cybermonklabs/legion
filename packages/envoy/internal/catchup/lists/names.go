package lists

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

// Replaces puts names, the newest first, among the sessions that session has replaced, and returns these as they stand
// then. A name that stands there already keeps its time. One of unfinished that is missing there comes back as the
// oldest. Names that a handover has closed stay as they are.
func (k *Keeper) Replaces(ctx context.Context, store *stores.Store, session string, names, unfinished []string) (stores.Replaced, error) {
	at, held, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return held, k.failed(session, "the names of the replaced sessions were not read", err)
	}
	next, changed := addNames(session, held, names, unfinished, k.settings.Clock.Now().UnixMilli())
	if !changed {
		return held, nil
	}
	body, err := stores.EncodeReplaced(next)
	if err != nil {
		return held, k.failed(session, "the names of the replaced sessions were not written", err)
	}
	if _, err := k.put(ctx, &call{store: store}, session, at, body); err != nil {
		return held, err
	}
	return next, nil
}

func addNames(own string, held stores.Replaced, names, unfinished []string, now int64) (next stores.Replaced, changed bool) {
	stored := make(map[string]stores.ReplacedName, len(held.Sessions))
	before := mailrules.Names{LeftOut: held.LeftOut, LeftOutSince: orZero(held.LeftOutSince), ClosedAt: orZero(held.ClosedAt)}
	for _, name := range held.Sessions {
		stored[name.Session] = name
		before.Sessions = append(before.Sessions, mailrules.Name{Session: name.Session, Since: name.Since, BackBy: name.BackBy})
	}
	taken := make([]mailrules.Name, len(names))
	for i, session := range names {
		taken[i] = mailrules.Name{Session: session, Since: now}
		if name, stands := stored[session]; stands {
			taken[i].Since = name.Since
		}
	}
	after, changed := mailrules.TakeNames(own, before, taken, unfinished)
	if !changed {
		return held, false
	}
	next = held
	next.Sessions = make([]stores.ReplacedName, len(after.Sessions))
	if after.LeftOut != 0 {
		next.LeftOut, next.LeftOutSince = after.LeftOut, &after.LeftOutSince
	}
	for i, name := range after.Sessions {
		each := stored[name.Session]
		each.Session, each.Since, each.BackBy = name.Session, name.Since, name.BackBy
		next.Sessions[i] = each
	}
	return next, true
}

func orZero[N int64 | uint64](n *N) N {
	if n == nil {
		return 0
	}
	return *n
}
