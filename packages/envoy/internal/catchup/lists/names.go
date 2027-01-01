package lists

import (
	"context"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// Names are the sessions that one session has replaced, as one reading or write has them.
type Names struct {
	stores.Replaced
	at stores.Record
}

// Names reads the sessions that session has replaced.
func (k *Keeper) Names(ctx context.Context, store *stores.Store, session string) (Names, error) {
	at, held, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return Names{}, k.failed(session, "the names of the replaced sessions were not read", err)
	}
	return Names{Replaced: held, at: at}, nil
}

// Replaces puts names, the newest first, among the sessions that session has replaced, and returns these as they stand
// then. A name that stands there already keeps its time. One of unfinished that is missing there comes back as the
// oldest. Names that a handover has closed stay as they are.
func (k *Keeper) Replaces(ctx context.Context, store *stores.Store, session string, names, unfinished []string) (stores.Replaced, error) {
	held, err := k.Names(ctx, store, session)
	if err != nil {
		return held.Replaced, err
	}
	next, changed := addNames(session, held.Replaced, names, unfinished, k.settings.Clock.Now().UnixMilli())
	if !changed {
		return held.Replaced, nil
	}
	held, err = k.putNames(ctx, store, session, held, next)
	return held.Replaced, err
}

// NoteLed notes by mailrules.NoteLed in held, the names of session, that the handovers of led lead to it. It returns the
// names as they stand then, and the sessions of led that have to stay in unfinished.
func (k *Keeper) NoteLed(ctx context.Context, store *stores.Store, session string, held Names, led []string) (next Names, waits []string, err error) {
	after, waits, changed := mailrules.NoteLed(session, namesOf(held.Replaced), led, k.settings.Clock.Now().UnixMilli())
	if !changed {
		return held, waits, nil
	}
	next, err = k.putNames(ctx, store, session, held, withNames(held.Replaced, after))
	return next, waits, err
}

func (k *Keeper) putNames(ctx context.Context, store *stores.Store, session string, held Names, next stores.Replaced) (Names, error) {
	body, err := stores.EncodeReplaced(next)
	if err != nil {
		return held, k.failed(session, "the names of the replaced sessions were not written", err)
	}
	at, err := k.put(ctx, &call{store: store}, session, held.at, body)
	if err != nil {
		return held, err
	}
	return Names{Replaced: next, at: at}, nil
}

func addNames(own string, held stores.Replaced, names, unfinished []string, now int64) (next stores.Replaced, changed bool) {
	stood := make(map[string]int64, len(held.Sessions))
	for _, name := range held.Sessions {
		stood[name.Session] = name.Since
	}
	taken := make([]mailrules.Name, len(names))
	for i, session := range names {
		taken[i] = mailrules.Name{Session: session, Since: now}
		if since, stands := stood[session]; stands {
			taken[i].Since = since
		}
	}
	after, changed := mailrules.TakeNames(own, namesOf(held), taken, unfinished)
	if !changed {
		return held, false
	}
	return withNames(held, after), true
}

func namesOf(held stores.Replaced) mailrules.Names {
	out := mailrules.Names{LeftOut: held.LeftOut, LeftOutSince: orZero(held.LeftOutSince), ClosedAt: orZero(held.ClosedAt)}
	for _, name := range held.Sessions {
		out.Sessions = append(out.Sessions, mailrules.Name{Session: name.Session, Since: name.Since, BackBy: name.BackBy, Led: name.Led})
	}
	return out
}

func withNames(held stores.Replaced, after mailrules.Names) stores.Replaced {
	stored := make(map[string]stores.ReplacedName, len(held.Sessions))
	for _, name := range held.Sessions {
		stored[name.Session] = name
	}
	next := held
	next.Sessions = make([]stores.ReplacedName, len(after.Sessions))
	if after.LeftOut != 0 {
		next.LeftOut, next.LeftOutSince = after.LeftOut, &after.LeftOutSince
	}
	for i, name := range after.Sessions {
		each := stored[name.Session]
		each.Session, each.Since, each.BackBy, each.Led = name.Session, name.Since, name.BackBy, name.Led
		next.Sessions[i] = each
	}
	return next
}

func orZero[N int64 | uint64](n *N) N {
	if n == nil {
		return 0
	}
	return *n
}
